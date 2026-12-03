package rawrecord

import (
	"errors"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// FilePerm is the permission day files MUST be created with: 0600, owner
// read and write only. The source is the constitution's approved pattern
// for plain-text data on user-owned local storage — Security First,
// principle VI, method (b): "plain-text files written with mode 0600
// (owner read/write only) on user-owned local storage" (get-out
// Constitution v1.2.0, .specify/memory/constitution.md). Raw records
// persist message content in plain text, so the owner-only mode is the
// layout contract's floor; the raw-record-layout spec (Requirement:
// Filesystem Permissions) fixes it as this constant so the ingest
// receiver (issue #24) applies it without redefining it.
//
// The type is fs.FileMode, which os.FileMode aliases, so the constant
// passes directly to os.OpenFile and os.WriteFile while this package
// itself stays free of file I/O.
const FilePerm fs.FileMode = 0o600

// DirPerm is the permission directories in the raw tree MUST be created
// with: 0700, owner-only access — the directory-level companion to
// FilePerm that keeps the team, conversation, and day directories as
// private as the day files they hold, per the same constitution VI
// method (b) pattern and the raw-record-layout Requirement: Filesystem
// Permissions. Exported so the ingest receiver (issue #24) creates the
// tree with the contract's permissions without redefining them. Like
// FilePerm it is an fs.FileMode, which os.FileMode aliases, so it passes
// directly to os.MkdirAll and os.Mkdir.
const DirPerm fs.FileMode = 0o700

// ErrInvalidID is the sentinel wrapped by RecordPath's errors when
// team_id or conversation_id fails the ^[A-Z0-9]+$ identity rule. That
// rule is what bars path traversal, so ingest-path callers can
// distinguish a rejected identifier from any other derivation failure
// with errors.Is(err, ErrInvalidID).
var ErrInvalidID = errors.New("invalid identifier")

// idPattern is the identity rule both the embedded schema and RecordPath
// enforce on team_id and conversation_id: one or more ASCII uppercase
// letters or digits and nothing else — no separators, no "..", no empty
// string — which is what makes path derivation unable to escape the
// raw/ tree. It is compiled once at initialization; regexp.Regexp is
// safe for concurrent use and this value is read-only after
// initialization.
var idPattern = regexp.MustCompile(`^[A-Z0-9]+$`)

const (
	// rawRootDir is the root directory of the raw record tree; every path
	// RecordPath derives MUST start with it.
	rawRootDir = "raw"

	// dayFileExt is the filename extension of a day file.
	dayFileExt = ".jsonl"

	// dayBucketLayout renders a UTC time as the zero-padded day bucket —
	// 4-digit year, 2-digit month, 2-digit day, joined by "/" so the
	// bucket drops straight into the path layout.
	dayBucketLayout = "2006/01/02"
)

// DayBucket returns the UTC day bucket of ts: yyyy/mm/dd, the
// zero-padded (4, 2, and 2 digit) date component of a record's on-disk
// path. The bucket derives from the message's own ts — never from
// collected_at, and never from a thread parent's ts: a reply's record
// passed here buckets by the reply's day (spec requirement Day
// Bucketing, raw-jsonl-record-schema design decision 8).
//
// ts is a Slack timestamp — seconds.microseconds since the Unix epoch,
// matching ^[0-9]+\.[0-9]+$, the pattern the embedded schema pins for
// the ts field. Only the integer seconds component is converted, via
// time.Unix(sec, 0).UTC(): a day boundary falls on a whole second, so
// the fractional part cannot move a record across days, and the
// conversion is anchored to UTC so the bucket never depends on the
// local timezone of the machine computing it.
//
// A ts that does not match the pattern, or whose seconds component does
// not fit in an int64 — far beyond any real timestamp — returns an
// error carrying the "rawrecord: day bucket:" context prefix. DayBucket
// is pure: no I/O, no global state, and safe for concurrent use.
func DayBucket(ts string) (string, error) {
	sec, err := tsUnixSeconds(ts)
	if err != nil {
		return "", fmt.Errorf("rawrecord: day bucket: %w", err)
	}
	return time.Unix(sec, 0).UTC().Format(dayBucketLayout), nil
}

// tsUnixSeconds validates ts against ^[0-9]+\.[0-9]+$ — the pattern the
// embedded schema pins for the ts field — and returns its integer
// seconds component. The fractional component is validated but not
// parsed: a day boundary falls on a whole second, so only the seconds
// decide the bucket. A seconds component too large for an int64 fails
// with strconv's range error rather than wrapping around silently.
func tsUnixSeconds(ts string) (int64, error) {
	seconds, micros, found := strings.Cut(ts, ".")
	// allDigits rejects the empty half of a missing or trailing dot, and
	// its digit walk rejects a second dot, signs, whitespace, and any
	// multibyte character — everything ^[0-9]+\.[0-9]+$ bars.
	if !found || !allDigits(seconds) || !allDigits(micros) {
		return 0, fmt.Errorf(`ts %q must match ^[0-9]+\.[0-9]+$`, ts)
	}
	sec, err := strconv.ParseInt(seconds, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("parse seconds component of ts %q: %w", ts, err)
	}
	return sec, nil
}

// allDigits reports whether s is non-empty and consists solely of ASCII
// digits; it shares isDigit with the content-hash grammar in hash.go.
func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if !isDigit(s[i]) {
			return false
		}
	}
	return true
}

// RecordPath derives the on-disk path of record's day file, relative to
// the archive root:
//
//	raw/{team_id}/{conversation_id}/{yyyy}/{mm}/{dd}.jsonl
//
// The date components are the UTC day of the record's own TS: an edit
// of an old message files under the original day, and a thread reply
// files under the day of the reply's own ts, never the parent's (spec
// requirement On-Disk Path Layout, raw-jsonl-record-schema design
// decision 8).
//
// TeamID and ConversationID are validated against ^[A-Z0-9]+$ — the
// same rule the embedded schema pins — before any component is joined,
// so no record can produce a path outside the raw/ tree: separators,
// "..", and empty components all fail the identity rule. An invalid
// identifier returns an error wrapping ErrInvalidID and naming the
// offending value; a nil record returns an error; an invalid TS returns
// DayBucket's error.
//
// RecordPath performs no I/O and returns a slash-separated,
// archive-root-relative path: the layout is a cross-component contract
// read by the ingest receiver and the rebuild tooling, not a
// host-filesystem path. It is pure and safe for concurrent use.
func RecordPath(record *MessageRecord) (string, error) {
	if record == nil {
		return "", errors.New("rawrecord: record path: record is nil")
	}
	if !idPattern.MatchString(record.TeamID) {
		return "", fmt.Errorf("rawrecord: record path: team_id %q must match ^[A-Z0-9]+$: %w", record.TeamID, ErrInvalidID)
	}
	if !idPattern.MatchString(record.ConversationID) {
		return "", fmt.Errorf("rawrecord: record path: conversation_id %q must match ^[A-Z0-9]+$: %w", record.ConversationID, ErrInvalidID)
	}
	bucket, err := DayBucket(record.TS)
	if err != nil {
		// DayBucket's error already carries the "rawrecord: day bucket:"
		// context and names the offending ts; re-wrapping would only
		// duplicate the package prefix. Validate delegates to
		// ValidateBytes the same way.
		return "", err
	}
	// path.Join, not filepath.Join: the layout contract fixes "/" as the
	// separator — the archive tree is read by the ingest receiver and
	// rebuild tooling on the archive host, so a derived path must not
	// vary with the deriving machine's OS — and Join cleans the result,
	// honoring the convention pack's no-concatenation rule (SC-003) in
	// intent. The day bucket's embedded "/" separators make it several
	// path elements; Join treats them as such.
	rel := path.Join(rawRootDir, record.TeamID, record.ConversationID, bucket+dayFileExt)
	// Defense in depth (SC-004): the identity validation above already
	// bars every component that could escape, and path.Join cleans the
	// join, so this branch is unreachable for validated input. It stays
	// because "no record can produce a path outside the raw/ tree" is a
	// security property of the contract, and asserting it costs one
	// HasPrefix.
	if !strings.HasPrefix(rel, rawRootDir+"/") {
		return "", fmt.Errorf("rawrecord: record path: derived path %q escapes the %s/ tree", rel, rawRootDir)
	}
	return rel, nil
}

// DedupKey returns the deterministic deduplication key of record:
// conversation_id + "/" + ts + "/" + content_sha256 (design decision 9
// of the raw-jsonl-record-schema change). A re-observed, unchanged
// message yields the same key as its stored record — same conversation,
// same ts, same content digest — so a re-push of unchanged content
// writes nothing; an edit changes the content digest and therefore the
// key, appending a new revision.
//
// The key is a composite string, not a filesystem path: it is built for
// uniqueness, and every component of a valid record is already
// constrained (conversation_id by the identity rule, ts by the timestamp
// pattern, content_sha256 to 64 lowercase hex by the schema). DedupKey
// validates nothing and never fails; it returns the empty string for a
// nil record, which no valid record can produce because a valid
// record's conversation_id is never empty. It is pure and safe for
// concurrent use.
func DedupKey(record *MessageRecord) string {
	if record == nil {
		return ""
	}
	return record.ConversationID + "/" + record.TS + "/" + record.ContentSHA256
}
