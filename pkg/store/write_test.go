package store

import (
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jflowers/get-out/pkg/models"
	"github.com/jflowers/get-out/pkg/rawrecord"
)

// openTestStore opens a fresh writable store on a temp-file database and
// closes it when the test ends. Every write-path test gets its own store
// (TC-004, TC-010): no shared state, no ordering dependence.
func openTestStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "write.db"))
	if err != nil {
		t.Fatalf("open test store: %v", err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Errorf("close test store: %v", err)
		}
	})
	return s
}

// stringPtr boxes s so test records can carry nullable fields.
func stringPtr(s string) *string { return &s }

// validMessage builds a complete, valid rawrecord.MessageRecord for
// (conversationID, ts) carrying text and collectedAt; tests override fields
// to build specific revisions.
func validMessage(conversationID, ts, text, collectedAt string) rawrecord.MessageRecord {
	return rawrecord.MessageRecord{
		SchemaVersion:  rawrecord.SchemaVersion,
		TeamID:         "T06TEAM",
		ConversationID: conversationID,
		TS:             ts,
		User:           stringPtr("U06USER"),
		Text:           stringPtr(text),
		CollectedAt:    collectedAt,
		CollectorHost:  "test-host",
		ContentSHA256:  "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
	}
}

// messageRow is the messages-row projection the write tests assert on.
type messageRow struct {
	Text        sql.NullString
	Deleted     bool
	Redacted    bool
	CollectedAt string
}

// readMessageRow reads one messages row by its (conversation_id, ts)
// identity key. Read-back goes through raw SQL because the query surface
// (View) lands in a later phase of this change.
func readMessageRow(t *testing.T, s *Store, conversationID, ts string) messageRow {
	t.Helper()
	var row messageRow
	err := s.db.QueryRow(
		`SELECT text, deleted, redacted, collected_at
		 FROM messages WHERE conversation_id = ? AND ts = ?`,
		conversationID, ts,
	).Scan(&row.Text, &row.Deleted, &row.Redacted, &row.CollectedAt)
	if err != nil {
		t.Fatalf("read message row (%s, %s): %v", conversationID, ts, err)
	}
	return row
}

// ftsMatches counts messages_fts entries matching an FTS5 query, asserting
// directly against the index because the search API lands in phase 5.
func ftsMatches(t *testing.T, s *Store, query string) int {
	t.Helper()
	var count int
	if err := s.db.QueryRow(
		`SELECT count(*) FROM messages_fts WHERE messages_fts MATCH ?`, query,
	).Scan(&count); err != nil {
		t.Fatalf("count messages_fts MATCH %q: %v", query, err)
	}
	return count
}

// messageCount counts messages rows.
func messageCount(t *testing.T, s *Store) int {
	t.Helper()
	var count int
	if err := s.db.QueryRow(`SELECT count(*) FROM messages`).Scan(&count); err != nil {
		t.Fatalf("count messages rows: %v", err)
	}
	return count
}

// readUser reads one users row back by id. Read-back goes through raw SQL
// because the query surface (View) lands in a later phase of this change.
func readUser(t *testing.T, s *Store, id string) User {
	t.Helper()
	var u User
	err := s.db.QueryRow(
		`SELECT id, display_name, real_name, deleted, is_bot FROM users WHERE id = ?`, id,
	).Scan(&u.ID, &u.DisplayName, &u.RealName, &u.Deleted, &u.IsBot)
	if err != nil {
		t.Fatalf("read user %s: %v", id, err)
	}
	return u
}

// TestPutMessages_NewerEditReplacesStoredState pins FR-004's first
// scenario: a record with a newer collected_at replaces the stored state
// for the same (conversation_id, ts).
func TestPutMessages_NewerEditReplacesStoredState(t *testing.T) {
	s := openTestStore(t)
	const (
		conversationID = "C06ABC123"
		ts             = "1775347200.000100"
	)
	if err := s.PutMessages([]rawrecord.MessageRecord{
		validMessage(conversationID, ts, "first draft", "2026-04-05T10:00:00Z"),
	}); err != nil {
		t.Fatalf("store the first revision: %v", err)
	}
	if err := s.PutMessages([]rawrecord.MessageRecord{
		validMessage(conversationID, ts, "second draft", "2026-04-06T10:00:00Z"),
	}); err != nil {
		t.Fatalf("store the newer revision: %v", err)
	}
	row := readMessageRow(t, s, conversationID, ts)
	if row.Text.String != "second draft" {
		t.Errorf("text after the newer edit = %q, want %q", row.Text.String, "second draft")
	}
	if row.CollectedAt != "2026-04-06T10:00:00Z" {
		t.Errorf("collected_at after the newer edit = %q, want %q", row.CollectedAt, "2026-04-06T10:00:00Z")
	}
}

// TestPutMessages_OlderReArrivalDoesNotRegress pins FR-004's second
// scenario: a record with an older collected_at — as a rebuild re-processing
// older day files produces — leaves the stored row unchanged.
func TestPutMessages_OlderReArrivalDoesNotRegress(t *testing.T) {
	s := openTestStore(t)
	const (
		conversationID = "C06ABC123"
		ts             = "1775347200.000100"
	)
	if err := s.PutMessages([]rawrecord.MessageRecord{
		validMessage(conversationID, ts, "second draft", "2026-04-06T10:00:00Z"),
	}); err != nil {
		t.Fatalf("store the current revision: %v", err)
	}
	if err := s.PutMessages([]rawrecord.MessageRecord{
		validMessage(conversationID, ts, "first draft", "2026-04-05T10:00:00Z"),
	}); err != nil {
		t.Fatalf("store the older re-arrival: %v", err)
	}
	row := readMessageRow(t, s, conversationID, ts)
	if row.Text.String != "second draft" {
		t.Errorf("text after the older re-arrival = %q, want %q: the stored row must not regress", row.Text.String, "second draft")
	}
	if row.CollectedAt != "2026-04-06T10:00:00Z" {
		t.Errorf("collected_at after the older re-arrival = %q, want %q", row.CollectedAt, "2026-04-06T10:00:00Z")
	}
	if got := messageCount(t, s); got != 1 {
		t.Errorf("messages rows after the older re-arrival = %d, want 1: one row per (conversation_id, ts)", got)
	}
}

// TestPutMessages_EqualCollectedAtLaterWriteWins pins FR-004's tie-break
// scenario: two records with an identical collected_at, stored in order,
// resolve to the second — the file-order tie-break the upsert's >=
// reproduces. The batch also carries a distinct neighboring message, which
// round-trips untouched.
func TestPutMessages_EqualCollectedAtLaterWriteWins(t *testing.T) {
	s := openTestStore(t)
	const (
		conversationID = "C06ABC123"
		neighborID     = "C06NEIGHB"
		ts             = "1775347200.000100"
	)
	if err := s.PutMessages([]rawrecord.MessageRecord{
		validMessage(conversationID, ts, "alpha", "2026-04-05T10:00:00Z"),
		validMessage(conversationID, ts, "beta", "2026-04-05T10:00:00Z"),
		validMessage(neighborID, "1775347200.000200", "neighbor text", "2026-04-05T10:00:00Z"),
	}); err != nil {
		t.Fatalf("store the batch: %v", err)
	}
	row := readMessageRow(t, s, conversationID, ts)
	if row.Text.String != "beta" {
		t.Errorf("text after two equal-collected_at records = %q, want %q: the later write must win", row.Text.String, "beta")
	}
	neighbor := readMessageRow(t, s, neighborID, "1775347200.000200")
	if neighbor.Text.String != "neighbor text" {
		t.Errorf("neighboring message text = %q, want %q: a distinct (conversation_id, ts) must round-trip", neighbor.Text.String, "neighbor text")
	}
	if got := messageCount(t, s); got != 2 {
		t.Errorf("messages rows = %d, want 2: one row per (conversation_id, ts)", got)
	}
}

// TestPutMessages_TombstoneStoredAsRowState pins FR-004's tombstone
// scenario: a deletion record supersedes the live row, which is marked
// deleted and retains the tombstone's collected_at — and the reindex that
// supersedes it retracts the live text from the FTS index.
func TestPutMessages_TombstoneStoredAsRowState(t *testing.T) {
	s := openTestStore(t)
	const (
		conversationID = "C06ABC123"
		ts             = "1775347200.000100"
	)
	if err := s.PutMessages([]rawrecord.MessageRecord{
		validMessage(conversationID, ts, "live text", "2026-04-05T10:00:00Z"),
	}); err != nil {
		t.Fatalf("store the live message: %v", err)
	}
	tombstone := validMessage(conversationID, ts, "", "2026-04-06T10:00:00Z")
	tombstone.Deleted = true
	tombstone.Text = nil
	if err := s.PutMessages([]rawrecord.MessageRecord{tombstone}); err != nil {
		t.Fatalf("store the tombstone: %v", err)
	}
	row := readMessageRow(t, s, conversationID, ts)
	if !row.Deleted {
		t.Errorf("deleted after the tombstone = false, want true")
	}
	if row.Text.Valid {
		t.Errorf("text after the tombstone = %q, want NULL", row.Text.String)
	}
	if row.CollectedAt != "2026-04-06T10:00:00Z" {
		t.Errorf("collected_at after the tombstone = %q, want %q: the row retains the tombstone's collected_at", row.CollectedAt, "2026-04-06T10:00:00Z")
	}
	if got := ftsMatches(t, s, "live"); got != 0 {
		t.Errorf("MATCH 'live' after the tombstone = %d, want 0: the superseded text must leave the index", got)
	}
}

// TestPutMessages_InvalidRecordAbortsTheBatch pins FR-004's atomicity
// scenario: one invalid record fails the whole batch — no record from it,
// including the valid ones, reaches the messages table or the FTS index.
func TestPutMessages_InvalidRecordAbortsTheBatch(t *testing.T) {
	s := openTestStore(t)
	invalid := validMessage("C06VALID2", "1775347200.000200", "middle record", "2026-04-05T10:00:00Z")
	invalid.ConversationID = "../raw"
	err := s.PutMessages([]rawrecord.MessageRecord{
		validMessage("C06VALID1", "1775347200.000100", "first valid", "2026-04-05T10:00:00Z"),
		invalid,
		validMessage("C06VALID3", "1775347200.000300", "last valid", "2026-04-05T10:00:00Z"),
	})
	if err == nil {
		t.Fatalf("store a batch with an invalid record: want an error, got nil")
	}
	if !strings.Contains(err.Error(), "../raw") {
		t.Errorf("batch error must name the unsafe value, got: %v", err)
	}
	if got := messageCount(t, s); got != 0 {
		t.Errorf("messages rows after the failed batch = %d, want 0: the valid records must not persist", got)
	}
	if got := ftsMatches(t, s, "valid"); got != 0 {
		t.Errorf("MATCH 'valid' after the failed batch = %d, want 0: the FTS index must stay empty", got)
	}
}

// TestPutMessages_RejectsInvalidValuesAtWrite pins the write path's
// validation envelope (FR-004's "fails validation" arm): every unsafe value
// is rejected before SQL runs, with the error naming the offending value.
func TestPutMessages_RejectsInvalidValuesAtWrite(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(record *rawrecord.MessageRecord)
	}{
		{"team_id lowercase", func(r *rawrecord.MessageRecord) { r.TeamID = "t06team" }},
		{"team_id traversal", func(r *rawrecord.MessageRecord) { r.TeamID = "../T06TEAM" }},
		{"conversation_id empty", func(r *rawrecord.MessageRecord) { r.ConversationID = "" }},
		{"user with punctuation", func(r *rawrecord.MessageRecord) { r.User = stringPtr("U06'; DROP TABLE messages;--") }},
		{"ts without fraction", func(r *rawrecord.MessageRecord) { r.TS = "1775347200" }},
		{"ts with text", func(r *rawrecord.MessageRecord) { r.TS = "not-a-ts" }},
		{"thread_ts non-canonical", func(r *rawrecord.MessageRecord) { r.ThreadTS = stringPtr("1775347200") }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := openTestStore(t)
			record := validMessage("C06ABC123", "1775347200.000100", "text", "2026-04-05T10:00:00Z")
			tc.mutate(&record)
			if err := s.PutMessages([]rawrecord.MessageRecord{record}); err == nil {
				t.Fatalf("store a record with %s: want an error, got nil", tc.name)
			}
			if got := messageCount(t, s); got != 0 {
				t.Errorf("messages rows after rejecting %s = %d, want 0", tc.name, got)
			}
		})
	}
}

// TestPutConversations_RoundTripsWithMembers pins FR-006's round-trip
// scenario: all four conversation fields — id, name, type, members — come
// back as stored, with members preserved as an array of IDs.
func TestPutConversations_RoundTripsWithMembers(t *testing.T) {
	s := openTestStore(t)
	want := Conversation{
		ID:      "C06ABC123",
		Name:    "engineering",
		Type:    models.ConversationTypeChannel,
		Members: []string{"U06U1", "U06U2"},
	}
	if err := s.PutConversations([]Conversation{want}); err != nil {
		t.Fatalf("store conversations: %v", err)
	}
	var (
		name        string
		typeStr     string
		membersJSON string
	)
	if err := s.db.QueryRow(
		`SELECT name, type, members FROM conversations WHERE id = ?`, want.ID,
	).Scan(&name, &typeStr, &membersJSON); err != nil {
		t.Fatalf("read conversation %s: %v", want.ID, err)
	}
	if name != want.Name {
		t.Errorf("conversation name = %q, want %q", name, want.Name)
	}
	if typeStr != string(want.Type) {
		t.Errorf("conversation type = %q, want %q", typeStr, string(want.Type))
	}
	var members []string
	if err := json.Unmarshal([]byte(membersJSON), &members); err != nil {
		t.Fatalf("decode members JSON %q: %v", membersJSON, err)
	}
	if len(members) != 2 || members[0] != "U06U1" || members[1] != "U06U2" {
		t.Errorf("conversation members = %v, want [U06U1 U06U2]", members)
	}
}

// TestPutConversations_UpsertReplacesStaleMetadata pins FR-006's upsert
// scenario: re-storing a conversation id replaces the stale name and member
// list wholesale, leaving exactly one row.
func TestPutConversations_UpsertReplacesStaleMetadata(t *testing.T) {
	s := openTestStore(t)
	stale := Conversation{
		ID:      "C06ABC123",
		Name:    "engineering-old",
		Type:    models.ConversationTypeChannel,
		Members: []string{"U06U1"},
	}
	if err := s.PutConversations([]Conversation{stale}); err != nil {
		t.Fatalf("store the stale conversation: %v", err)
	}
	fresh := Conversation{
		ID:      "C06ABC123",
		Name:    "engineering-new",
		Type:    models.ConversationTypePrivateChannel,
		Members: []string{"U06U1", "U06U2"},
	}
	if err := s.PutConversations([]Conversation{fresh}); err != nil {
		t.Fatalf("store the fresh conversation: %v", err)
	}
	var (
		name        string
		membersJSON string
	)
	if err := s.db.QueryRow(
		`SELECT name, members FROM conversations WHERE id = ?`, fresh.ID,
	).Scan(&name, &membersJSON); err != nil {
		t.Fatalf("read conversation %s after the upsert: %v", fresh.ID, err)
	}
	if name != "engineering-new" {
		t.Errorf("conversation name after the upsert = %q, want %q", name, "engineering-new")
	}
	var members []string
	if err := json.Unmarshal([]byte(membersJSON), &members); err != nil {
		t.Fatalf("decode members JSON %q: %v", membersJSON, err)
	}
	if len(members) != 2 || members[0] != "U06U1" || members[1] != "U06U2" {
		t.Errorf("conversation members after the upsert = %v, want [U06U1 U06U2]", members)
	}
	var count int
	if err := s.db.QueryRow(`SELECT count(*) FROM conversations`).Scan(&count); err != nil {
		t.Fatalf("count conversations rows: %v", err)
	}
	if count != 1 {
		t.Errorf("conversations rows after the upsert = %d, want 1", count)
	}
}

// TestPutUsers_FlagsRoundTrip pins FR-006's user scenario: deleted and
// is_bot flags round-trip for human, deleted, and bot users, and a re-stored
// user replaces its flags last-write-wins.
func TestPutUsers_FlagsRoundTrip(t *testing.T) {
	s := openTestStore(t)
	users := []User{
		{ID: "U06HUMAN", DisplayName: "human", RealName: "Human User"},
		{ID: "U06GONE", DisplayName: "gone", RealName: "Gone User", Deleted: true},
		{ID: "U06BOT", DisplayName: "bot", RealName: "Bot User", IsBot: true},
	}
	if err := s.PutUsers(users); err != nil {
		t.Fatalf("store users: %v", err)
	}
	human := readUser(t, s, "U06HUMAN")
	if human.Deleted || human.IsBot {
		t.Errorf("U06HUMAN flags = (deleted %t, is_bot %t), want (false, false)", human.Deleted, human.IsBot)
	}
	if human.DisplayName != "human" || human.RealName != "Human User" {
		t.Errorf("U06HUMAN names = (%q, %q), want (%q, %q)", human.DisplayName, human.RealName, "human", "Human User")
	}
	gone := readUser(t, s, "U06GONE")
	if !gone.Deleted || gone.IsBot {
		t.Errorf("U06GONE flags = (deleted %t, is_bot %t), want (true, false)", gone.Deleted, gone.IsBot)
	}
	bot := readUser(t, s, "U06BOT")
	if bot.Deleted || !bot.IsBot {
		t.Errorf("U06BOT flags = (deleted %t, is_bot %t), want (false, true)", bot.Deleted, bot.IsBot)
	}

	// Last-write-wins by id: re-storing U06GONE restored clears its flag.
	restored := users[1]
	restored.Deleted = false
	if err := s.PutUsers([]User{restored}); err != nil {
		t.Fatalf("store the restored user: %v", err)
	}
	if again := readUser(t, s, "U06GONE"); again.Deleted {
		t.Errorf("U06GONE deleted after the re-store = true, want false: last write wins")
	}
}

// TestPutMessages_FTSEditReindexesAndOlderReArrivalLeavesNoDuplicates pins
// FR-005 through the typed write path, asserted directly against
// messages_fts with MATCH (the search API lands in phase 5): the upsert's
// DO UPDATE branch reindexes — the old term stops matching, the new term
// starts — and an older re-arrival rejected by the revision-resolution
// WHERE clause fires no trigger, leaving exactly one index entry for the
// row.
func TestPutMessages_FTSEditReindexesAndOlderReArrivalLeavesNoDuplicates(t *testing.T) {
	s := openTestStore(t)
	const (
		conversationID = "C06ABC123"
		ts             = "1775347200.000100"
	)
	older := validMessage(conversationID, ts, "first draft", "2026-04-05T10:00:00Z")
	if err := s.PutMessages([]rawrecord.MessageRecord{older}); err != nil {
		t.Fatalf("store the first revision: %v", err)
	}
	if got := ftsMatches(t, s, "first"); got != 1 {
		t.Errorf("MATCH 'first' after the first write = %d, want 1", got)
	}

	edit := validMessage(conversationID, ts, "second draft", "2026-04-06T10:00:00Z")
	if err := s.PutMessages([]rawrecord.MessageRecord{edit}); err != nil {
		t.Fatalf("store the edit: %v", err)
	}
	if got := ftsMatches(t, s, "first"); got != 0 {
		t.Errorf("MATCH 'first' after the edit = %d, want 0: the old term must stop matching", got)
	}
	if got := ftsMatches(t, s, "second"); got != 1 {
		t.Errorf("MATCH 'second' after the edit = %d, want 1: the new term must start matching", got)
	}

	// The older re-arrival loses revision resolution: the DO UPDATE branch
	// never runs, no trigger fires, and the index is untouched — exactly
	// one entry for the row, not two.
	if err := s.PutMessages([]rawrecord.MessageRecord{older}); err != nil {
		t.Fatalf("store the older re-arrival: %v", err)
	}
	if got := ftsMatches(t, s, "second"); got != 1 {
		t.Errorf("MATCH 'second' after the older re-arrival = %d, want 1: no duplicate index entries", got)
	}
	if got := ftsMatches(t, s, "first"); got != 0 {
		t.Errorf("MATCH 'first' after the older re-arrival = %d, want 0: the index must stay untouched", got)
	}
	if got := messageCount(t, s); got != 1 {
		t.Errorf("messages rows after the older re-arrival = %d, want 1", got)
	}
	var entries int
	if err := s.db.QueryRow(`SELECT count(*) FROM messages_fts`).Scan(&entries); err != nil {
		t.Fatalf("count messages_fts entries: %v", err)
	}
	if entries != 1 {
		t.Errorf("messages_fts entries = %d, want 1: the index must hold exactly one entry per row", entries)
	}
}

// TestPutMessages_NullTextIndexesAsEmpty pins FR-005's NULL-text scenario:
// a textless record stores and is superseded without error — the triggers'
// COALESCE feeds the external-content 'delete' command the empty string the
// row was originally indexed with — and matches no search term.
func TestPutMessages_NullTextIndexesAsEmpty(t *testing.T) {
	s := openTestStore(t)
	const (
		conversationID = "C06NULLTX"
		ts             = "1775347200.000300"
	)
	first := validMessage(conversationID, ts, "unused", "2026-04-05T10:00:00Z")
	first.Text = nil
	second := validMessage(conversationID, ts, "unused", "2026-04-06T10:00:00Z")
	second.Text = nil
	if err := s.PutMessages([]rawrecord.MessageRecord{first, second}); err != nil {
		t.Fatalf("store and supersede a textless message: %v", err)
	}
	if got := messageCount(t, s); got != 1 {
		t.Errorf("messages rows = %d, want 1: the second record must supersede, not append", got)
	}
	for _, term := range []string{"unused", "draft", "first"} {
		if got := ftsMatches(t, s, term); got != 0 {
			t.Errorf("MATCH %q against a textless row = %d, want 0", term, got)
		}
	}
}

// TestPutMessages_RetightensSidecarsAfterBatchCommit pins the write-path
// half of store-schema FR-008 that tightenSidecars' doc claims: a database
// restored as only the .db file reopens writable with its sidecars carrying
// a permissive default mode (SQLite creates them from filesystem defaults,
// as a restore or an unclean shutdown leaves them), and the first batch
// write commits against that state — the write path re-tightens both to
// 0600 once the commit lands, so committed message content is never group-
// or world-readable.
func TestPutMessages_RetightensSidecarsAfterBatchCommit(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "store.db")

	s, err := Open(path)
	if err != nil {
		t.Fatalf("open the original store: %v", err)
	}
	if err := s.PutMessages([]rawrecord.MessageRecord{
		validMessage("C06RESTO", "1775347200.000100", "pre-restore content", "2026-04-05T10:00:00Z"),
	}); err != nil {
		t.Fatalf("seed the original store: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("close the original store: %v", err)
	}

	// The restore: only the database file survives.
	for _, suffix := range []string{"-wal", "-shm"} {
		if err := os.Remove(sidecarPath(path, suffix)); err != nil {
			t.Fatalf("remove the %s sidecar for the restore: %v", suffix, err)
		}
	}

	s, err = Open(path)
	if err != nil {
		t.Fatalf("reopen the restored store: %v", err)
	}
	defer s.Close()

	// SQLite materializes the sidecars during the reopened store's own
	// reads, so the restoration's permissive default is reproduced the way
	// TestOpen_TightensPreExistingPermissiveFiles reproduces one — an
	// explicit chmod to 0644 that holds whatever the umask is. The batch
	// write then commits against permissive sidecars, and only the write
	// path's post-commit re-tighten can restore 0600.
	for _, suffix := range []string{"-wal", "-shm"} {
		if err := os.Chmod(sidecarPath(path, suffix), 0o644); err != nil {
			t.Fatalf("loosen the %s sidecar to 0644: %v", suffix, err)
		}
	}
	if err := s.PutMessages([]rawrecord.MessageRecord{
		validMessage("C06RESTO", "1775347200.000200", "post-restore content", "2026-04-05T10:01:00Z"),
	}); err != nil {
		t.Fatalf("write the post-restore batch: %v", err)
	}

	for _, suffix := range []string{"-wal", "-shm"} {
		sidecar := sidecarPath(path, suffix)
		info, err := os.Stat(sidecar)
		if err != nil {
			t.Fatalf("stat %s after the batch commit: %v", sidecar, err)
		}
		if got := info.Mode().Perm(); got != dbPerm {
			t.Errorf("sidecar %s mode after the batch commit = %o, want %o: the write path must re-tighten what the write leaves permissive", sidecar, got, dbPerm)
		}
	}
}

// TestPutMethods_EmptyBatchesAreNoOps pins the no-op rule all three Put
// methods document (write.go), plus the fixture generator's matching rule:
// nil and empty batches store nothing and error nothing, and a non-positive
// GenerateTermMessages n likewise stores nothing — the seeded row counts
// are unchanged after all of them.
func TestPutMethods_EmptyBatchesAreNoOps(t *testing.T) {
	f := SeedFixture(t)
	s := f.Store

	calls := []struct {
		name string
		call func() error
	}{
		{"PutMessages nil", func() error { return s.PutMessages(nil) }},
		{"PutMessages empty", func() error { return s.PutMessages([]rawrecord.MessageRecord{}) }},
		{"PutConversations nil", func() error { return s.PutConversations(nil) }},
		{"PutConversations empty", func() error { return s.PutConversations([]Conversation{}) }},
		{"PutUsers nil", func() error { return s.PutUsers(nil) }},
		{"PutUsers empty", func() error { return s.PutUsers([]User{}) }},
	}
	for _, call := range calls {
		if err := call.call(); err != nil {
			t.Errorf("%s: want no error, got %v", call.name, err)
		}
	}
	f.GenerateTermMessages(t, f.ConvC, "noop", 0)

	if got := messageCount(t, s); got != 17 {
		t.Errorf("messages rows after the no-op calls = %d, want the seeded 17", got)
	}
	var conversationRows, userRows int
	if err := s.db.QueryRow(`SELECT count(*) FROM conversations`).Scan(&conversationRows); err != nil {
		t.Fatalf("count conversations rows: %v", err)
	}
	if conversationRows != len(f.Conversations) {
		t.Errorf("conversations rows after the no-op calls = %d, want the seeded %d", conversationRows, len(f.Conversations))
	}
	if err := s.db.QueryRow(`SELECT count(*) FROM users`).Scan(&userRows); err != nil {
		t.Fatalf("count users rows: %v", err)
	}
	if userRows != len(f.Users) {
		t.Errorf("users rows after the no-op calls = %d, want the seeded %d", userRows, len(f.Users))
	}
}
