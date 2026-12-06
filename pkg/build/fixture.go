package build

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/jflowers/get-out/pkg/rawrecord"
)

// The fixture's fixed names (SC-005: constants rather than literals, and
// no permission literals at all — file and directory modes come from
// rawrecord.FilePerm and rawrecord.DirPerm).
const (
	// dbFileName is the database filename every fixture's target directory
	// carries: the canonical name of the rebuildable cache this package
	// populates.
	dbFileName = "slack.db"

	// rawDirName is the raw tree's directory name under the archive root,
	// matching the first path segment every rawrecord.RecordPath derives.
	// rawrecord keeps its own copy unexported, so the fixture pins the name
	// here to join the same layout.
	rawDirName = "raw"

	// fixtureCollectorHost is the provenance host every fixture record
	// carries. A fixed value — not a per-instance one — is what makes two
	// independently seeded fixtures byte-identical, the prerequisite the
	// rebuild-determinism acceptance tests build on.
	fixtureCollectorHost = "build-fixture-host"

	// fixtureClassifier is the redaction-classifier identifier every
	// fixture record names in its redaction block. The wire contract
	// requires a non-empty classifier even on unredacted records, because
	// the redaction object is always fully populated.
	fixtureClassifier = "fixture-classifier"
)

// The seeded dataset's stable identifiers, calendar, and anchor values
// (build task 1.1). Every ID matches the rawrecord-safe charset, every
// timestamp is canonical Slack seconds.microseconds text on a fixed
// calendar — 2026-11-30 through 2026-12-02 UTC, spanning a month boundary
// so lexicographic day-file ordering is exercised — and every message
// text carries one unique token, so a search term matches exactly its own
// message across the dataset. TestSeedFixture-style contract tests in
// fixture_test.go pin the derived layout so a drifting constant fails
// inside the fixture's own test.
const (
	fixtureTeamA = "T07FIXA" // the primary team: ConvA and ConvB
	fixtureTeamB = "T07FIXB" // the second team: ConvC alone

	fixtureConvA = "C07FIXA" // the revision-and-thread conversation
	fixtureConvB = "C07FIXB" // the second conversation of team A
	fixtureConvC = "C07FIXC" // the second team's conversation

	fixtureUserAlice = "U07ALICE"
	fixtureUserBob   = "U07BOB"

	fixtureDayOne   = "2026-11-30" // ConvA: the plain and edited messages
	fixtureDayTwo   = "2026-12-01" // ConvA: the thread and tombstone; ConvB
	fixtureDayThree = "2026-12-02" // ConvC

	fixturePlainTS     = "1796032800.000100" // 2026-11-30T10:00:00Z, ConvA
	fixtureEditedTS    = "1796033400.000200" // 2026-11-30T10:10:00Z, ConvA
	fixtureParentTS    = "1796115600.000300" // 2026-12-01T09:00:00Z, ConvA
	fixtureReplyTS     = "1796117400.000400" // 2026-12-01T09:30:00Z, ConvA
	fixtureTombstoneTS = "1796119200.000500" // 2026-12-01T10:00:00Z, ConvA
	fixtureConvBTS     = "1796122800.000100" // 2026-12-01T11:00:00Z, ConvB
	fixtureConvCTS     = "1796202000.000100" // 2026-12-02T09:00:00Z, ConvC

	fixturePlainCollectedAt         = "2026-11-30T10:00:30Z"
	fixtureEditedFirstCollectedAt   = "2026-11-30T10:10:30Z"
	fixtureEditedFinalCollectedAt   = "2026-11-30T10:11:30Z"
	fixtureParentCollectedAt        = "2026-12-01T09:00:30Z"
	fixtureReplyCollectedAt         = "2026-12-01T09:30:30Z"
	fixtureTombstoneLiveCollectedAt = "2026-12-01T10:00:30Z"
	fixtureTombstoneCollectedAt     = "2026-12-01T10:01:30Z"
	fixtureConvBCollectedAt         = "2026-12-01T11:00:30Z"
	fixtureConvCCollectedAt         = "2026-12-02T09:00:30Z"

	fixturePlainText       = "alpha: the standup queue is empty"
	fixtureEditedFirstText = "bravo: first take on the rollout plan"
	fixtureEditedFinalText = "charlie: final take on the rollout plan"
	fixtureParentText      = "delta: the release thread starts here"
	fixtureReplyText       = "echo: reply on the release thread"
	fixtureTombstoneText   = "foxtrot: deleting this message soon"
	fixtureConvBText       = "golf: the ops mirror of the rollout"
	fixtureConvCText       = "hotel: the second team checks in"
)

// RecordSpec configures one fixture record: the options pattern for
// Fixture.Record. Every field is explicit — there are no derived defaults
// — because the fixture's value is that what a test seeds is exactly what
// a walker or build later reads. Field values MUST satisfy the version 1
// raw record contract (identity patterns, canonical ts, RFC 3339
// collected_at, non-empty user); Record validates the built record
// against pkg/rawrecord's embedded schema and returns the schema's error
// for a spec that violates it.
type RecordSpec struct {
	// TeamID is the Slack workspace identifier, matching ^[A-Z0-9]+$ —
	// the first path component of the record's day file.
	TeamID string

	// ConversationID is the Slack conversation identifier, matching
	// ^[A-Z0-9]+$ — the second path component of the record's day file.
	ConversationID string

	// TS is the message's own Slack timestamp, seconds.microseconds
	// since the Unix epoch, UTC. The UTC calendar day of TS selects the
	// record's day file; two records sharing TS in one conversation are
	// revisions of one message.
	TS string

	// ThreadTS is the parent message's TS for a thread reply. The empty
	// string means a top-level message; otherwise it MUST itself match
	// the canonical ts shape.
	ThreadTS string

	// User is the message author's Slack user ID, non-empty per the
	// record contract.
	User string

	// Text is the post-redaction message text. It is always set on the
	// built record, including the empty string for a tombstone; set the
	// returned record's Text field to nil after building for a tombstone
	// whose wire form carries JSON null.
	Text string

	// CollectedAt is the RFC 3339 UTC timestamp the collector observed
	// the message. The greatest CollectedAt for a (ConversationID, TS)
	// pair wins revision resolution.
	CollectedAt string

	// Deleted marks the record as a tombstone of a previously stored
	// message.
	Deleted bool
}

// Fixture is a seeded raw/ tree plus a database target directory: the
// shared test backbone of this package and of the internal/cli build
// tests (build task 1.1). A fixture owns an archive root — the directory
// whose raw/ subtree holds the day files, and where the optional
// conversations.meta.json and users.meta.json sidecars of the metadata
// tests live — and a separate target directory for the database, so path
// handling and device-boundary scenarios are exercised against two
// independent roots. Both directories are caller-supplied (t.TempDir in
// tests, TC-004), so no fixture state outlives its test.
//
// Fixture follows the exported test-double pattern pkg/collector
// established (FakeSlackClient): it lives in a regular package file so
// tests outside this package — the CLI tests — can seed identical trees
// without duplicating the layout logic. All methods return errors rather
// than taking *testing.T, so goroutine-driven tests (watch, debounce,
// lock contention) can call them off the test goroutine and report
// through the caller; same-package tests wrap them with t.Fatalf helpers.
//
// A Fixture is safe for concurrent use: Append serializes its file writes
// and ledger updates through an instance mutex, and the remaining methods
// are pure. It MUST NOT be copied after first use (the mutex moves with
// it); always share by pointer.
type Fixture struct {
	// ArchiveRoot is the absolute archive root: the directory containing
	// the raw/ tree and the optional .meta.json sidecars.
	ArchiveRoot string

	// RawRoot is the absolute raw tree root — the --raw-root value a
	// build walks. It is ArchiveRoot/raw, created empty by NewFixture.
	RawRoot string

	// TargetDir is the absolute directory the database is built into —
	// the parent of DBPath.
	TargetDir string

	// DBPath is the absolute target database path, TargetDir/slack.db —
	// the --db value a build populates.
	DBPath string

	// The anchors below are populated by NewSeededFixture and left zero
	// by NewFixture; tests seeding custom trees use Record and Append
	// directly and read the ledgers.

	// TeamA is the primary team (ConvA and ConvB); TeamB the second team
	// (ConvC alone), so the walker's team level is exercised.
	TeamA string
	TeamB string

	// ConvA is the revision-and-thread conversation; ConvB the second
	// conversation of TeamA; ConvC TeamB's conversation.
	ConvA string
	ConvB string
	ConvC string

	// UserAlice and UserBob are the seeded message authors.
	UserAlice string
	UserBob   string

	// DayOne, DayTwo, and DayThree are the seeded dataset's UTC days:
	// 2026-11-30, 2026-12-01, and 2026-12-02, spanning a month boundary.
	DayOne   string
	DayTwo   string
	DayThree string

	// PlainTS and PlainText anchor the plain ConvA message on DayOne.
	PlainTS   string
	PlainText string

	// EditedTS anchors the edited ConvA message; EditedFirstText is the
	// superseded revision's text and EditedFinalText the winning
	// revision's, so a query for the first text matches nothing after
	// revision resolution.
	EditedTS        string
	EditedFirstText string
	EditedFinalText string

	// ParentTS and ParentText anchor the thread parent on DayTwo;
	// ReplyTS and ReplyText its reply.
	ParentTS   string
	ParentText string
	ReplyTS    string
	ReplyText  string

	// TombstoneTS anchors the ConvA message that ends deleted;
	// TombstoneText is its live predecessor's text, which matches
	// nothing once the tombstone wins resolution.
	TombstoneTS   string
	TombstoneText string

	// ConvBTS and ConvBText anchor the ConvB message; ConvCTS and
	// ConvCText the ConvC message in the second team.
	ConvBTS   string
	ConvBText string
	ConvCTS   string
	ConvCText string

	// Records is the ledger of every record appended through this
	// fixture, in append order — the deterministic seed order for
	// NewSeededFixture, growing with every Append. Reading it is pure;
	// Append updates it under the fixture's mutex.
	Records []rawrecord.MessageRecord

	// DayFiles is the ledger of every day file the fixture has written,
	// as slash-separated paths relative to RawRoot — the same key form the
	// build-state sidecar uses for its files map — kept sorted and
	// duplicate-free.
	DayFiles []string

	// mu serializes Append's file writes and ledger updates. Record and
	// DayFile are pure and never take it (CS-007: instance state, not
	// package-level state).
	mu sync.Mutex
}

// NewFixture creates an empty fixture: an archive root with an empty
// raw/ directory and a separate database target directory, both created
// owner-only (rawrecord.DirPerm) when absent. Callers supply the
// directories — t.TempDir in tests — and own their lifetime. Either path
// that is empty or whose cleaned form still contains a ".." element is
// rejected before anything is created on disk (SC-003, SC-004).
func NewFixture(archiveRoot, dbTargetDir string) (*Fixture, error) {
	archive, err := cleanRootPath("new fixture: archive root", archiveRoot)
	if err != nil {
		return nil, err
	}
	target, err := cleanRootPath("new fixture: database target directory", dbTargetDir)
	if err != nil {
		return nil, err
	}
	rawRoot := filepath.Join(archive, rawDirName)
	if err := os.MkdirAll(rawRoot, rawrecord.DirPerm); err != nil {
		return nil, fmt.Errorf("build fixture: create raw root %s: %w", rawRoot, err)
	}
	if err := os.MkdirAll(target, rawrecord.DirPerm); err != nil {
		return nil, fmt.Errorf("build fixture: create database target directory %s: %w", target, err)
	}
	return &Fixture{
		ArchiveRoot: archive,
		RawRoot:     rawRoot,
		TargetDir:   target,
		DBPath:      filepath.Join(target, dbFileName),
	}, nil
}

// NewSeededFixture creates a fixture and seeds it with the package's
// default dataset: two teams, three conversations, and nine records
// across four day files on three UTC days — a plain message, an edited
// message's superseded and winning revisions, a thread parent with its
// reply, a tombstoned message's live and tombstone revisions, and one
// message in each of the second conversation and the second team. The
// anchor fields (TeamA through ConvCText) describe what was seeded, and
// the Records and DayFiles ledgers hold it. Seeding is deterministic —
// the same records, in the same order, with the same content digests, on
// every call — so two independently seeded fixtures are byte-identical,
// which is what the rebuild-determinism acceptance tests build on.
func NewSeededFixture(archiveRoot, dbTargetDir string) (*Fixture, error) {
	f, err := NewFixture(archiveRoot, dbTargetDir)
	if err != nil {
		return nil, err
	}
	f.TeamA, f.TeamB = fixtureTeamA, fixtureTeamB
	f.ConvA, f.ConvB, f.ConvC = fixtureConvA, fixtureConvB, fixtureConvC
	f.UserAlice, f.UserBob = fixtureUserAlice, fixtureUserBob
	f.DayOne, f.DayTwo, f.DayThree = fixtureDayOne, fixtureDayTwo, fixtureDayThree
	f.PlainTS, f.PlainText = fixturePlainTS, fixturePlainText
	f.EditedTS = fixtureEditedTS
	f.EditedFirstText, f.EditedFinalText = fixtureEditedFirstText, fixtureEditedFinalText
	f.ParentTS, f.ParentText = fixtureParentTS, fixtureParentText
	f.ReplyTS, f.ReplyText = fixtureReplyTS, fixtureReplyText
	f.TombstoneTS, f.TombstoneText = fixtureTombstoneTS, fixtureTombstoneText
	f.ConvBTS, f.ConvBText = fixtureConvBTS, fixtureConvBText
	f.ConvCTS, f.ConvCText = fixtureConvCTS, fixtureConvCText

	records := make([]rawrecord.MessageRecord, 0, len(fixtureSeedSpecs()))
	for i, spec := range fixtureSeedSpecs() {
		record, err := f.Record(spec)
		if err != nil {
			return nil, fmt.Errorf("build fixture: seed record %d: %w", i, err)
		}
		records = append(records, record)
	}
	if err := f.Append(records...); err != nil {
		return nil, fmt.Errorf("build fixture: seed default dataset: %w", err)
	}
	return f, nil
}

// fixtureSeedSpecs returns the default dataset's record specs as a fresh
// slice per call: a declarative calendar whose value is reading as one
// table. A fresh literal per call keeps the specs deterministic while
// never sharing mutable state between fixtures (CS-007).
func fixtureSeedSpecs() []RecordSpec {
	return []RecordSpec{
		// DayOne, ConvA: the plain message and the edited message's two
		// revisions — the superseded text arrives first, the winning
		// revision carries the greater collected_at.
		{TeamID: fixtureTeamA, ConversationID: fixtureConvA, TS: fixturePlainTS, User: fixtureUserAlice, Text: fixturePlainText, CollectedAt: fixturePlainCollectedAt},
		{TeamID: fixtureTeamA, ConversationID: fixtureConvA, TS: fixtureEditedTS, User: fixtureUserBob, Text: fixtureEditedFirstText, CollectedAt: fixtureEditedFirstCollectedAt},
		{TeamID: fixtureTeamA, ConversationID: fixtureConvA, TS: fixtureEditedTS, User: fixtureUserBob, Text: fixtureEditedFinalText, CollectedAt: fixtureEditedFinalCollectedAt},

		// DayTwo, ConvA: the thread parent and its reply — the reply files
		// under its own day and ts, never the parent's — and the
		// tombstoned message's live and tombstone revisions.
		{TeamID: fixtureTeamA, ConversationID: fixtureConvA, TS: fixtureParentTS, User: fixtureUserAlice, Text: fixtureParentText, CollectedAt: fixtureParentCollectedAt},
		{TeamID: fixtureTeamA, ConversationID: fixtureConvA, TS: fixtureReplyTS, ThreadTS: fixtureParentTS, User: fixtureUserBob, Text: fixtureReplyText, CollectedAt: fixtureReplyCollectedAt},
		{TeamID: fixtureTeamA, ConversationID: fixtureConvA, TS: fixtureTombstoneTS, User: fixtureUserAlice, Text: fixtureTombstoneText, CollectedAt: fixtureTombstoneLiveCollectedAt},
		{TeamID: fixtureTeamA, ConversationID: fixtureConvA, TS: fixtureTombstoneTS, User: fixtureUserAlice, Deleted: true, CollectedAt: fixtureTombstoneCollectedAt},

		// DayTwo, ConvB: the second conversation of the first team.
		{TeamID: fixtureTeamA, ConversationID: fixtureConvB, TS: fixtureConvBTS, User: fixtureUserBob, Text: fixtureConvBText, CollectedAt: fixtureConvBCollectedAt},

		// DayThree, ConvC: the second team's conversation.
		{TeamID: fixtureTeamB, ConversationID: fixtureConvC, TS: fixtureConvCTS, User: fixtureUserAlice, Text: fixtureConvCText, CollectedAt: fixtureConvCCollectedAt},
	}
}

// Record builds the complete, valid rawrecord.MessageRecord described by
// spec: schema version 1, deterministic provenance (a fixed collector
// host and a content digest derived from the record's identity and
// text), a fully populated unredacted redaction block (the wire contract
// requires the classifier and classified_at even when nothing was
// redacted), and a minimal raw Slack-message object. The built record
// passes rawrecord.Validate; a spec that violates the record contract
// returns that validation error. Record is pure — it reads no fixture
// state and is safe for concurrent use — and deterministic: the same
// spec always builds the same record, while a spec with different text
// builds a different content digest. Tests override fields on the result
// (for example setting Text to nil for a null-text tombstone) before
// appending it.
func (f *Fixture) Record(spec RecordSpec) (rawrecord.MessageRecord, error) {
	raw, err := fixtureRawObject(spec)
	if err != nil {
		return rawrecord.MessageRecord{}, err
	}
	record := rawrecord.MessageRecord{
		SchemaVersion:  rawrecord.SchemaVersion,
		TeamID:         spec.TeamID,
		ConversationID: spec.ConversationID,
		TS:             spec.TS,
		ThreadTS:       nil,
		User:           &spec.User,
		Text:           &spec.Text,
		Deleted:        spec.Deleted,
		Redaction: rawrecord.RedactionInfo{
			Redacted:     false,
			Categories:   []string{},
			Classifier:   fixtureClassifier,
			ClassifiedAt: spec.CollectedAt,
		},
		CollectedAt:   spec.CollectedAt,
		CollectorHost: fixtureCollectorHost,
		ContentSHA256: fixtureContentDigest(spec),
		Raw:           raw,
	}
	if spec.ThreadTS != "" {
		record.ThreadTS = &spec.ThreadTS
	}
	if err := rawrecord.Validate(&record); err != nil {
		return rawrecord.MessageRecord{}, fmt.Errorf("build fixture: record %s/%s: %w", spec.TeamID, spec.ConversationID, err)
	}
	return record, nil
}

// Append appends records to their day files under the fixture's raw
// tree, in argument order: each record's path derives from
// rawrecord.RecordPath (so team, conversation, and the UTC day of the
// record's own ts select the file), each line is the record's marshaled
// wire form validated with rawrecord.ValidateBytes — the same gate the
// walker applies when reading — and writing mirrors ingest's discipline
// (directories rawrecord.DirPerm, files rawrecord.FilePerm, one
// newline-terminated line per single append write). Appending to a day
// file that does not exist yet creates it; appending to an existing file
// grows it append-only, never rewriting prior lines.
//
// Append also extends the fixture's ledgers: Records gains every
// appended record in order, and DayFiles gains each day file's
// raw-root-relative path, kept sorted and duplicate-free. A record that
// fails validation or I/O aborts the append with an error naming the
// record index and path; records before it in the same call are already
// durable (the fixture is a seeding helper, not a transaction). Append
// is safe for concurrent use; it serializes through the fixture's mutex
// so concurrent appends never interleave inside one line.
func (f *Fixture) Append(records ...rawrecord.MessageRecord) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, record := range records {
		rel, err := rawrecord.RecordPath(&record)
		if err != nil {
			return fmt.Errorf("build fixture: append record %d: %w", i, err)
		}
		line, err := json.Marshal(record)
		if err != nil {
			return fmt.Errorf("build fixture: marshal record %d: %w", i, err)
		}
		if err := rawrecord.ValidateBytes(line); err != nil {
			return fmt.Errorf("build fixture: append record %d: %w", i, err)
		}
		abs := filepath.Join(f.ArchiveRoot, filepath.FromSlash(rel))
		if err := appendDayFileLine(abs, line); err != nil {
			return fmt.Errorf("build fixture: append to %s: %w", rel, err)
		}
		f.Records = append(f.Records, record)
		f.recordDayFile(rel)
	}
	return nil
}

// DayFile returns the absolute path of the day file a record with the
// given team, conversation, and ts is filed under — the same path
// rawrecord.RecordPath derives, joined onto the fixture's archive root.
// It performs no I/O and creates nothing; the identifiers and ts are
// validated exactly as RecordPath validates them, so an invalid value
// errors rather than deriving a path outside the raw tree. Tests use it
// to locate a seeded day file for appending malformed lines, touching
// mtimes, or asserting fingerprint state.
func (f *Fixture) DayFile(teamID, conversationID, ts string) (string, error) {
	probe := rawrecord.MessageRecord{TeamID: teamID, ConversationID: conversationID, TS: ts}
	rel, err := rawrecord.RecordPath(&probe)
	if err != nil {
		return "", fmt.Errorf("build fixture: day file for %s/%s: %w", teamID, conversationID, err)
	}
	return filepath.Join(f.ArchiveRoot, filepath.FromSlash(rel)), nil
}

// recordDayFile adds rel — an archive-relative day-file path — to the
// DayFiles ledger in its raw-root-relative form, keeping the ledger
// sorted and duplicate-free. The caller holds the fixture's mutex.
func (f *Fixture) recordDayFile(rel string) {
	key := strings.TrimPrefix(rel, rawDirName+"/")
	pos, found := slices.BinarySearch(f.DayFiles, key)
	if found {
		return
	}
	f.DayFiles = slices.Insert(f.DayFiles, pos, key)
}

// appendDayFileLine appends one newline-terminated JSONL line to the day
// file at abs, creating the file and its directory tree when absent
// with the raw layout's permissions. It mirrors ingest's write sequence
// — MkdirAll, O_APPEND|O_CREATE open, a single write of the full line —
// minus ingest's fsync and dedup scan: the fixture seeds test trees, and
// no test observes power loss (durability is ingest's contract, FR-008
// of the ingest change) or re-appends unchanged records (dedup is
// ingest's, FR-010).
func appendDayFileLine(abs string, line []byte) error {
	if err := os.MkdirAll(filepath.Dir(abs), rawrecord.DirPerm); err != nil {
		return fmt.Errorf("create day directory: %w", err)
	}
	file, err := os.OpenFile(abs, os.O_APPEND|os.O_CREATE|os.O_WRONLY, rawrecord.FilePerm)
	if err != nil {
		return fmt.Errorf("open day file: %w", err)
	}
	payload := make([]byte, 0, len(line)+1)
	payload = append(payload, line...)
	payload = append(payload, '\n')
	if _, err := file.Write(payload); err != nil {
		_ = file.Close()
		return fmt.Errorf("append record line: %w", err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("close day file: %w", err)
	}
	return nil
}

// cleanRootPath validates a caller-supplied root and returns its
// absolute, filepath.Clean form (SC-003). An empty path, or one whose
// cleaned form still contains a ".." element — one that therefore still
// escapes its base directory — is rejected before the caller touches the
// filesystem, so a rejected fixture creates no directories (SC-004). The
// same discipline store.cleanStorePath applies to database paths.
func cleanRootPath(op, path string) (string, error) {
	if path == "" {
		return "", fmt.Errorf("build fixture: %s: path is empty", op)
	}
	clean := filepath.Clean(path)
	for _, element := range strings.Split(clean, string(filepath.Separator)) {
		if element == ".." {
			return "", fmt.Errorf("build fixture: %s: path %q escapes its base directory", op, path)
		}
	}
	abs, err := filepath.Abs(clean)
	if err != nil {
		return "", fmt.Errorf("build fixture: %s: resolve %q: %w", op, path, err)
	}
	return abs, nil
}

// fixtureContentDigest derives a record's content_sha256 from its
// identity and text: a deterministic synthetic digest — the schema pins
// the field's shape (64 lowercase hex), not its provenance — so the same
// spec always builds the same record while a spec with different text
// builds a different digest, giving revisions of one message distinct
// dedup keys exactly as real edits do.
func fixtureContentDigest(spec RecordSpec) string {
	sum := sha256.Sum256([]byte(spec.TeamID + "\x00" + spec.ConversationID + "\x00" + spec.TS + "\x00" + spec.User + "\x00" + spec.Text))
	return hex.EncodeToString(sum[:])
}

// fixtureRawObject builds the record's raw Slack-message object: a
// minimal, deterministic message shape (encoding/json sorts map keys, so
// the bytes never depend on map iteration order). The schema requires
// raw to be a JSON object; its properties are deliberately unconstrained
// because the Slack message shape is external and evolving.
func fixtureRawObject(spec RecordSpec) (json.RawMessage, error) {
	raw, err := json.Marshal(map[string]string{
		"text": spec.Text,
		"ts":   spec.TS,
		"type": "message",
		"user": spec.User,
	})
	if err != nil {
		return nil, fmt.Errorf("build fixture: marshal raw message object: %w", err)
	}
	return raw, nil
}
