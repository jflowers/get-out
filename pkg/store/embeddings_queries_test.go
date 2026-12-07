package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// The build-wiring query tests of task T040 (009 FR-005): the five pkg/store
// methods the embedding pipeline's full and incremental paths drive —
// MessagesInDay, UnembeddedMessages, DeleteEmbeddingsInDay,
// DeleteOrphanEmbeddings, and GetMessagesByIDs — were exercised only
// through pkg/build's integration tests, which do not count toward this
// package's coverage profile. Each test here pins one method's contract
// against the shared SeedFixture dataset through the helpers the embeddings
// tests already use, so plan.md's per-file coverage floor is met in-package.

// expectedStoredRow is one row of an expected StoredMessage list: the
// natural key plus the post-redaction text and tombstone flag the row must
// carry. Tables of these pin a query's exact result — the same rows, in the
// same order, with the same fields — rather than spot-checking counts.
type expectedStoredRow struct {
	conversationID string
	ts             string
	text           string
	deleted        bool
}

// fixtureLiveRows returns the fixture's live message rows — every seeded
// message except the two tombstones (TombstoneTS and ThreadDeletedReplyTS)
// — in messages.id ascending order, which the fixed seed order makes the
// rowid assignment order. UnembeddedMessages contracts to exactly this set
// before any vector is stored.
func fixtureLiveRows(f *Fixture) []expectedStoredRow {
	return []expectedStoredRow{
		{f.ConvA, f.PlainTS, "shipping the alpha checklist today", false},
		{f.ConvA, fixtureSlackishTS, fixtureSlackishText(), false},
		{f.ConvA, fixtureCaseTS, "flag says: whiskey Whiskey WHISKEY", false},
		{f.ConvA, f.EditedTS, "final take: the echo approach", false},
		{f.ConvA, f.DayFirstTS, "november notes: quiet day ahead", false},
		{f.ConvA, f.DaySecondTS, "oscar status: all green", false},
		{f.ConvA, f.ThreadParentTS, "[redacted]", false},
		{f.ConvA, f.ThreadReplyNextDayTS, "quebec reply from the next day", false},
		{f.ConvA, f.ThreadReplyDaysLaterTS, "romeo reply from days later", false},
		{f.ConvA, f.PlainFollowUpTS, "alpha follow-up: archive updated", false},
		{f.ConvB, f.PlainConvBTS, "alpha mirrored to the ops channel", false},
		{f.ConvB, f.BoundaryLateTS, "kilo at the day boundary", false},
		{f.ConvB, f.BoundaryEarlyTS, "lima just past midnight", false},
		{f.ConvA, f.MetadataTS, "sierra summary: the standup digest", false},
		{f.ConvA, f.BotTS, fixtureBotText, false},
	}
}

// assertStoredRows pins got against want row by row and in order, and
// cross-checks each row's numeric ID against the messages table itself
// through messageRowID, so the ID field's rowid semantics are validated by
// the schema rather than assumed.
func assertStoredRows(t *testing.T, s *Store, got []StoredMessage, want []expectedStoredRow) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("stored rows = %d, want %d: %+v", len(got), len(want), got)
	}
	for i, w := range want {
		row := got[i]
		if row.ConversationID != w.conversationID || row.TS != w.ts || row.Text != w.text || row.Deleted != w.deleted {
			t.Errorf("stored row %d = {ID %d, Conv %q, TS %q, Text %q, Deleted %v}, want {Conv %q, TS %q, Text %q, Deleted %v}",
				i, row.ID, row.ConversationID, row.TS, row.Text, row.Deleted,
				w.conversationID, w.ts, w.text, w.deleted)
			continue
		}
		if wantID := messageRowID(t, s, w.conversationID, w.ts); strconv.FormatInt(row.ID, 10) != wantID {
			t.Errorf("stored row %d (%s %s) ID = %d, want the messages rowid %s", i, w.conversationID, w.ts, row.ID, wantID)
		}
	}
}

// TestMessagesInDay_ReturnsTheDayBucketsRows pins the day-bucket read the
// changed-file embedding path diffs file membership against (009 FR-005):
// every row of one conversation and UTC calendar day — top-level and thread
// replies alike, tombstones included, their text the post-redaction stored
// text — in ts ascending order, carrying the numeric rowid the embeddings
// store keys vectors by. The half-open day bounds ride the ConvB boundary
// pair: 23:59:59Z belongs to the day it closes, 00:00:01Z to the next.
func TestMessagesInDay_ReturnsTheDayBucketsRows(t *testing.T) {
	f, _ := openEmbeddingsStore(t)

	tests := []struct {
		name         string
		conversation string
		day          string
		want         []expectedStoredRow
	}{
		{
			name:         "day one of ConvA: plain, edited, tombstoned, Slack-ish, and case rows in ts order",
			conversation: f.ConvA,
			day:          "2026-04-05",
			want: []expectedStoredRow{
				{f.ConvA, f.PlainTS, "shipping the alpha checklist today", false},
				{f.ConvA, f.EditedTS, "final take: the echo approach", false},
				{f.ConvA, f.TombstoneTS, "", true},
				{f.ConvA, fixtureSlackishTS, fixtureSlackishText(), false},
				{f.ConvA, fixtureCaseTS, "flag says: whiskey Whiskey WHISKEY", false},
			},
		},
		{
			name:         "the day-context day of ConvA: top-level trio plus the tombstoned thread reply",
			conversation: f.ConvA,
			day:          f.DayContextDay,
			want: []expectedStoredRow{
				{f.ConvA, f.DayFirstTS, "november notes: quiet day ahead", false},
				{f.ConvA, f.DaySecondTS, "oscar status: all green", false},
				{f.ConvA, f.ThreadParentTS, "[redacted]", false},
				{f.ConvA, f.ThreadDeletedReplyTS, "", true},
			},
		},
		{
			name:         "ConvB's 23:59:59Z message belongs to the day it closes",
			conversation: f.ConvB,
			day:          f.BoundaryLateDay,
			want:         []expectedStoredRow{{f.ConvB, f.BoundaryLateTS, "kilo at the day boundary", false}},
		},
		{
			name:         "ConvB's 00:00:01Z message belongs to the next day",
			conversation: f.ConvB,
			day:          f.BoundaryEarlyDay,
			want:         []expectedStoredRow{{f.ConvB, f.BoundaryEarlyTS, "lima just past midnight", false}},
		},
		{
			name:         "a seeded conversation with no messages returns no rows",
			conversation: f.ConvC,
			day:          f.DayContextDay,
		},
		{
			name:         "a day no seeded message touches returns no rows",
			conversation: f.ConvA,
			day:          "2026-04-20",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := f.Store.MessagesInDay(tt.conversation, tt.day)
			if err != nil {
				t.Fatalf("MessagesInDay(%s, %s): %v", tt.conversation, tt.day, err)
			}
			assertStoredRows(t, f.Store, got, tt.want)
		})
	}
}

// TestMessagesInDay_RejectsMalformedConversationAndDay pins the fail-early
// validation the day-bucket reads apply before any SQL runs: a conversation
// ID outside the rawrecord-safe charset and a day outside the DateOnly
// shape each fail the read with an error naming the offending value.
func TestMessagesInDay_RejectsMalformedConversationAndDay(t *testing.T) {
	f, _ := openEmbeddingsStore(t)

	tests := []struct {
		name            string
		conversationID  string
		day             string
		wantErrFragment string
	}{
		{"lowercase conversation ID", "c06fixa", "2026-04-06", "does not match"},
		{"conversation ID with a space", "C06 FIXA", "2026-04-06", "does not match"},
		{"non-zero-padded day", f.ConvA, "2026-4-6", "parse day"},
		{"calendar-overflow day", f.ConvA, "2026-04-31", "parse day"},
		{"slash-shaped day", f.ConvA, "2026/04/06", "parse day"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := f.Store.MessagesInDay(tt.conversationID, tt.day)
			if err == nil {
				t.Fatalf("MessagesInDay(%q, %q) = %+v, want an error", tt.conversationID, tt.day, got)
			}
			if !strings.Contains(err.Error(), tt.wantErrFragment) {
				t.Errorf("MessagesInDay(%q, %q) error = %q, want it to mention %q", tt.conversationID, tt.day, err, tt.wantErrFragment)
			}
		})
	}
}

// TestMessagesInDay_FailsLoudlyOnAClosedStore pins the closed-store rule
// the method carries — the same rule View.readDB and runWriteTx enforce:
// a store held across Close fails the day-bucket read with an error rather
// than dereferencing a retired handle. Close is idempotent, so the
// fixture's cleanup close is unaffected.
func TestMessagesInDay_FailsLoudlyOnAClosedStore(t *testing.T) {
	f, _ := openEmbeddingsStore(t)
	if err := f.Store.Close(); err != nil {
		t.Fatalf("close the fixture store: %v", err)
	}
	if _, err := f.Store.MessagesInDay(f.ConvA, f.DayContextDay); err == nil || !strings.Contains(err.Error(), "store is closed") {
		t.Errorf("MessagesInDay on a closed store = %v, want an error reporting the store is closed", err)
	}
}

// TestUnembeddedMessages_ReturnsLiveRowsWithoutVectorsInIDOrder pins the
// backfill scan of 009 FR-005: with no vectors stored it is exactly the
// fixture's live message rows in messages.id ascending order — the two
// tombstoned rows never appear, because a deleted row is never embedding
// work — and storing vectors for the three TermPlain messages removes
// exactly those three, across both conversations they span. The exhaustive
// tables also pin the row shape: the numeric rowid whose decimal text form
// keys vectors, the natural key, and the post-redaction text.
func TestUnembeddedMessages_ReturnsLiveRowsWithoutVectorsInIDOrder(t *testing.T) {
	f, embeddings := openEmbeddingsStore(t)
	ctx := context.Background()

	// Before any vector exists, every live row is backfill work.
	got, err := embeddings.UnembeddedMessages(ctx)
	if err != nil {
		t.Fatalf("unembedded messages before any vector is stored: %v", err)
	}
	assertStoredRows(t, f.Store, got, fixtureLiveRows(f))

	// Embed the three TermPlain messages — two in ConvA, one in ConvB —
	// and require the scan to drop exactly those three rows.
	embeddedTS := map[string]bool{f.PlainTS: true, f.PlainFollowUpTS: true, f.PlainConvBTS: true}
	ids := make([]string, 0, len(embeddedTS))
	for _, row := range fixtureLiveRows(f) {
		if embeddedTS[row.ts] {
			ids = append(ids, messageRowID(t, f.Store, row.conversationID, row.ts))
		}
	}
	vecs := make([][]float32, len(ids))
	for i := range vecs {
		vecs[i] = []float32{1, 0}
	}
	putVectors(t, embeddings, ids, vecs)

	want := make([]expectedStoredRow, 0, len(fixtureLiveRows(f))-len(ids))
	for _, row := range fixtureLiveRows(f) {
		if !embeddedTS[row.ts] {
			want = append(want, row)
		}
	}
	got, err = embeddings.UnembeddedMessages(ctx)
	if err != nil {
		t.Fatalf("unembedded messages after embedding the TermPlain trio: %v", err)
	}
	assertStoredRows(t, f.Store, got, want)
}

// TestUnembeddedMessages_EmptyWhenEveryLiveMessageIsEmbedded pins the
// scan's terminal state: once every live row carries a vector, the
// backfill set is empty — the condition the build-state sidecar records a
// pass complete on.
func TestUnembeddedMessages_EmptyWhenEveryLiveMessageIsEmbedded(t *testing.T) {
	f, embeddings := openEmbeddingsStore(t)

	live := fixtureLiveRows(f)
	ids := make([]string, len(live))
	vecs := make([][]float32, len(live))
	for i, row := range live {
		ids[i] = messageRowID(t, f.Store, row.conversationID, row.ts)
		vecs[i] = []float32{1, 0}
	}
	putVectors(t, embeddings, ids, vecs)

	got, err := embeddings.UnembeddedMessages(context.Background())
	if err != nil {
		t.Fatalf("unembedded messages after embedding every live row: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("unembedded messages after embedding every live row = %d rows, want none: %+v", len(got), got)
	}
}

// TestUnembeddedMessages_AbsentTableWrapsErrNoSuchTable pins the backfill
// scan's degradation on a version-1 database (FR-011): table absence is a
// query-time error wrapping ErrNoSuchTable — a wiring bug on the writable
// path, never an open failure — mirroring the degradation the other
// embeddings queries already pin. The v1 database's one seeded message
// means the scan would have work were the table present, so absence must
// outrank emptiness.
func TestUnembeddedMessages_AbsentTableWrapsErrNoSuchTable(t *testing.T) {
	ro, err := OpenReadOnly(buildVersionOneDatabase(t))
	if err != nil {
		t.Fatalf("read-only open of a version-1 database: %v", err)
	}
	defer ro.Close()

	embeddings, err := NewBLOBEmbeddingsStore(ro, embeddingsTestDims)
	if err != nil {
		t.Fatalf("construct embeddings store over the version-1 store: %v", err)
	}
	if _, err := embeddings.UnembeddedMessages(context.Background()); !errors.Is(err, ErrNoSuchTable) {
		t.Errorf("unembedded messages without message_embeddings = %v, want an error wrapping ErrNoSuchTable", err)
	}
}

// TestUnembeddedMessages_FailsLoudlyOnAClosedStore pins the closed-store
// rule the backfill scan resolves through dbHandle: an embeddings store
// held across its Store's Close fails the scan with an error rather than
// dereferencing a retired handle.
func TestUnembeddedMessages_FailsLoudlyOnAClosedStore(t *testing.T) {
	f, embeddings := openEmbeddingsStore(t)
	if err := f.Store.Close(); err != nil {
		t.Fatalf("close the fixture store: %v", err)
	}
	if _, err := embeddings.UnembeddedMessages(context.Background()); err == nil || !strings.Contains(err.Error(), "store is closed") {
		t.Errorf("unembedded messages on a closed store = %v, want an error reporting the store is closed", err)
	}
}

// TestDeleteEmbeddingsInDay_WipesExactlyTheConversationDayBucket pins the
// whole-bucket wipe the changed-day-file maintenance runs (009 FR-005,
// task T030): every vector whose message row belongs to the (conversation,
// day) bucket is removed — the tombstoned reply's vector too, because
// bucket membership is a messages-table fact — while vectors of other days
// in the same conversation, of the same day in another conversation, and
// of the next day's first second all survive. A second wipe of an emptied
// bucket removes nothing.
func TestDeleteEmbeddingsInDay_WipesExactlyTheConversationDayBucket(t *testing.T) {
	f, embeddings := openEmbeddingsStore(t)
	ctx := context.Background()

	// Vectors across buckets: the four rows of ConvA's day-context day
	// (including the tombstoned reply), ConvA messages on other days, and
	// the ConvB boundary pair that pins the half-open day bounds.
	idDayFirst := messageRowID(t, f.Store, f.ConvA, f.DayFirstTS)
	idDaySecond := messageRowID(t, f.Store, f.ConvA, f.DaySecondTS)
	idParent := messageRowID(t, f.Store, f.ConvA, f.ThreadParentTS)
	idDeletedReply := messageRowID(t, f.Store, f.ConvA, f.ThreadDeletedReplyTS)
	idPlain := messageRowID(t, f.Store, f.ConvA, f.PlainTS)
	idMetadata := messageRowID(t, f.Store, f.ConvA, f.MetadataTS)
	idLate := messageRowID(t, f.Store, f.ConvB, f.BoundaryLateTS)
	idEarly := messageRowID(t, f.Store, f.ConvB, f.BoundaryEarlyTS)
	wipedIDs := []string{idDayFirst, idDaySecond, idParent, idDeletedReply, idPlain, idMetadata, idLate, idEarly}
	wipedVecs := make([][]float32, len(wipedIDs))
	for i := range wipedVecs {
		wipedVecs[i] = []float32{1, 0}
	}
	putVectors(t, embeddings, wipedIDs, wipedVecs)

	// Wiping ConvA's day-context day removes exactly its four vectors.
	wiped, err := f.Store.DeleteEmbeddingsInDay(ctx, f.ConvA, f.DayContextDay)
	if err != nil {
		t.Fatalf("delete embeddings in day %s %s: %v", f.ConvA, f.DayContextDay, err)
	}
	if wiped != 4 {
		t.Errorf("first wipe removed %d vectors, want 4 (the day-context day's rows)", wiped)
	}
	for _, id := range []string{idDayFirst, idDaySecond, idParent, idDeletedReply} {
		assertNoVector(t, embeddings, id)
	}
	for _, id := range []string{idPlain, idMetadata, idLate, idEarly} {
		getVector(t, embeddings, id)
	}
	if count := embeddingsCount(t, embeddings); count != 4 {
		t.Errorf("embeddings after the first wipe = %d, want 4", count)
	}

	// Wiping ConvB on the same day removes only the 23:59:59Z vector; the
	// 00:00:01Z vector belongs to the next day's bucket and survives.
	wiped, err = f.Store.DeleteEmbeddingsInDay(ctx, f.ConvB, f.BoundaryLateDay)
	if err != nil {
		t.Fatalf("delete embeddings in day %s %s: %v", f.ConvB, f.BoundaryLateDay, err)
	}
	if wiped != 1 {
		t.Errorf("ConvB same-day wipe removed %d vectors, want 1 (the boundary-late row only)", wiped)
	}
	assertNoVector(t, embeddings, idLate)
	for _, id := range []string{idPlain, idMetadata, idEarly} {
		getVector(t, embeddings, id)
	}

	// A second wipe of the emptied bucket is a no-op.
	wiped, err = f.Store.DeleteEmbeddingsInDay(ctx, f.ConvA, f.DayContextDay)
	if err != nil {
		t.Fatalf("re-wipe the emptied bucket %s %s: %v", f.ConvA, f.DayContextDay, err)
	}
	if wiped != 0 {
		t.Errorf("re-wipe of the emptied bucket removed %d vectors, want 0", wiped)
	}
	if count := embeddingsCount(t, embeddings); count != 3 {
		t.Errorf("embeddings after both wipes = %d, want 3", count)
	}
}

// TestDeleteEmbeddingsInDay_RejectsMalformedConversationAndDay pins the
// wipe's fail-early validation — the same envelope MessagesInDay applies —
// before any write transaction opens, and that a rejected wipe removes
// nothing.
func TestDeleteEmbeddingsInDay_RejectsMalformedConversationAndDay(t *testing.T) {
	f, embeddings := openEmbeddingsStore(t)

	idPlain := messageRowID(t, f.Store, f.ConvA, f.PlainTS)
	putVector(t, embeddings, idPlain, []float32{1, 0})

	tests := []struct {
		name            string
		conversationID  string
		day             string
		wantErrFragment string
	}{
		{"lowercase conversation ID", "c06fixa", "2026-04-06", "does not match"},
		{"non-zero-padded day", f.ConvA, "2026-4-6", "parse day"},
		{"calendar-overflow day", f.ConvA, "2026-04-31", "parse day"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			wiped, err := f.Store.DeleteEmbeddingsInDay(context.Background(), tt.conversationID, tt.day)
			if err == nil {
				t.Fatalf("DeleteEmbeddingsInDay(%q, %q) = %d, want an error", tt.conversationID, tt.day, wiped)
			}
			if wiped != 0 {
				t.Errorf("DeleteEmbeddingsInDay(%q, %q) wiped %d vectors alongside its error, want 0", tt.conversationID, tt.day, wiped)
			}
			if !strings.Contains(err.Error(), tt.wantErrFragment) {
				t.Errorf("DeleteEmbeddingsInDay(%q, %q) error = %q, want it to mention %q", tt.conversationID, tt.day, err, tt.wantErrFragment)
			}
		})
	}

	// The stored vector survived every rejected wipe untouched.
	getVector(t, embeddings, idPlain)
	if count := embeddingsCount(t, embeddings); count != 1 {
		t.Errorf("embeddings after the rejected wipes = %d, want 1", count)
	}
}

// TestDeleteOrphanEmbeddings_SweepsVectorsWhoseMessageRowsAreGone pins the
// presence-based sweep (009 FR-005, task T030): vectors whose message row
// no longer exists are removed, vectors with live rows survive, and a
// second sweep over a consistent database removes nothing. Orphans are
// injected by deleting message rows directly through the fixture store's
// handle — the schema's foreign key is declared-but-unenforced (0002's
// header: nothing sets PRAGMA foreign_keys = ON), so the rows' vectors
// survive their messages, which is exactly the restored-or-hand-mended
// state the sweep exists to repair.
func TestDeleteOrphanEmbeddings_SweepsVectorsWhoseMessageRowsAreGone(t *testing.T) {
	f, embeddings := openEmbeddingsStore(t)
	ctx := context.Background()

	idPlain := messageRowID(t, f.Store, f.ConvA, f.PlainTS)
	idPlainConvB := messageRowID(t, f.Store, f.ConvB, f.PlainConvBTS)
	idMetadata := messageRowID(t, f.Store, f.ConvA, f.MetadataTS)
	putVectors(t, embeddings,
		[]string{idPlain, idPlainConvB, idMetadata},
		[][]float32{{1, 0}, {1, 0}, {1, 0}},
	)

	// Remove two of the three message rows behind the vectors; the
	// unenforced foreign key leaves their vectors behind — orphaned.
	for _, row := range [][2]string{
		{f.ConvA, f.PlainTS},
		{f.ConvB, f.PlainConvBTS},
	} {
		if _, err := f.Store.db.Exec(`DELETE FROM messages WHERE conversation_id = ? AND ts = ?`, row[0], row[1]); err != nil {
			t.Fatalf("delete the message row (%s, %s) to orphan its vector: %v", row[0], row[1], err)
		}
	}
	if count := embeddingsCount(t, embeddings); count != 3 {
		t.Fatalf("embeddings after the message-row deletes = %d, want 3 (the unenforced foreign key orphans rather than cascades)", count)
	}

	swept, err := f.Store.DeleteOrphanEmbeddings(ctx)
	if err != nil {
		t.Fatalf("delete orphaned embeddings: %v", err)
	}
	if swept != 2 {
		t.Errorf("sweep removed %d vectors, want 2 (the orphaned pair)", swept)
	}
	assertNoVector(t, embeddings, idPlain)
	assertNoVector(t, embeddings, idPlainConvB)
	getVector(t, embeddings, idMetadata)
	if count := embeddingsCount(t, embeddings); count != 1 {
		t.Errorf("embeddings after the sweep = %d, want 1 (the live row's vector)", count)
	}

	swept, err = f.Store.DeleteOrphanEmbeddings(ctx)
	if err != nil {
		t.Fatalf("re-sweep a consistent database: %v", err)
	}
	if swept != 0 {
		t.Errorf("re-sweep of a consistent database removed %d vectors, want 0", swept)
	}
}

// TestGetMessagesByIDs_HydratesAuthorizedLiveRowsAndOmitsTheRest pins the
// scan-hydration contract (FR-008): the allowlist gate, the deleted
// exclusion, and row absence are all re-asserted at hydration, never
// trusted from the scan — an id whose conversation the view never
// authorized, whose row was tombstoned, or that matches no row is simply
// absent from the map. Hydrated rows carry the full Message shape through
// the shared messageRowScan promotion: nullable columns, redaction state,
// and the bot_id-only row's nil user.
func TestGetMessagesByIDs_HydratesAuthorizedLiveRowsAndOmitsTheRest(t *testing.T) {
	f, _ := openEmbeddingsStore(t)
	v, err := f.Store.View([]string{f.ConvA})
	if err != nil {
		t.Fatalf("construct the ConvA view: %v", err)
	}

	idPlain := messageRowID(t, f.Store, f.ConvA, f.PlainTS)
	idParent := messageRowID(t, f.Store, f.ConvA, f.ThreadParentTS)
	idBot := messageRowID(t, f.Store, f.ConvA, f.BotTS)
	idTombstone := messageRowID(t, f.Store, f.ConvA, f.TombstoneTS)
	idDeletedReply := messageRowID(t, f.Store, f.ConvA, f.ThreadDeletedReplyTS)
	idUnauthorized := messageRowID(t, f.Store, f.ConvB, f.PlainConvBTS)

	got, err := v.GetMessagesByIDs([]string{idPlain, idParent, idBot, idTombstone, idDeletedReply, idUnauthorized, "999999"})
	if err != nil {
		t.Fatalf("get messages by ids: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("hydrated %d messages, want 3 (the authorized live rows): %v", len(got), got)
	}
	for _, id := range []string{idTombstone, idDeletedReply, idUnauthorized, "999999"} {
		if _, ok := got[id]; ok {
			t.Errorf("id %s hydrated, want it omitted (tombstoned, unauthorized, or matching no row)", id)
		}
	}

	plain := got[idPlain]
	if plain.ConversationID != f.ConvA || plain.TS != f.PlainTS {
		t.Errorf("plain row = {Conv %q, TS %q}, want {Conv %q, TS %q}", plain.ConversationID, plain.TS, f.ConvA, f.PlainTS)
	}
	if plain.ThreadTS != nil {
		t.Errorf("plain row ThreadTS = %q, want nil (a top-level message)", *plain.ThreadTS)
	}
	if plain.UserID == nil || *plain.UserID != f.UserAlice {
		t.Errorf("plain row UserID = %v, want %q", plain.UserID, f.UserAlice)
	}
	if plain.Text == nil || *plain.Text != "shipping the alpha checklist today" {
		t.Errorf("plain row Text = %v, want the seeded body", plain.Text)
	}
	if plain.Redacted || len(plain.RedactionCategories) != 0 || plain.Edited != nil ||
		len(plain.Reactions) != 0 || len(plain.Files) != 0 || len(plain.Attachments) != 0 {
		t.Errorf("plain row carries unexpected metadata: %+v", plain)
	}

	parent := got[idParent]
	if parent.Text == nil || *parent.Text != "[redacted]" {
		t.Errorf("redacted parent Text = %v, want the placeholder", parent.Text)
	}
	if !parent.Redacted {
		t.Error("redacted parent Redacted = false, want true")
	}
	if !slices.Equal(parent.RedactionCategories, f.RedactionCategories) {
		t.Errorf("redacted parent categories = %v, want %v", parent.RedactionCategories, f.RedactionCategories)
	}

	bot := got[idBot]
	if bot.UserID != nil {
		t.Errorf("bot row UserID = %q, want nil (a bot_id-only message)", *bot.UserID)
	}
	if bot.ThreadTS == nil || *bot.ThreadTS != f.MetadataTS {
		t.Errorf("bot row ThreadTS = %v, want %q (the metadata thread's parent)", bot.ThreadTS, f.MetadataTS)
	}
	if bot.Text == nil || *bot.Text != fixtureBotText {
		t.Errorf("bot row Text = %v, want %q", bot.Text, fixtureBotText)
	}
}

// TestGetMessagesByIDs_EmptyRequestAndEmptyAllowlistReturnNoRows pins the
// two degenerate hydration shapes: an empty id list short-circuits to an
// empty map without a query, and a view authorized to read nothing fails
// closed — zero rows, no error (store-access FR-002).
func TestGetMessagesByIDs_EmptyRequestAndEmptyAllowlistReturnNoRows(t *testing.T) {
	f, _ := openEmbeddingsStore(t)

	authorized, err := f.Store.View([]string{f.ConvA})
	if err != nil {
		t.Fatalf("construct the ConvA view: %v", err)
	}
	got, err := authorized.GetMessagesByIDs(nil)
	if err != nil {
		t.Fatalf("get messages by no ids: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("get messages by no ids = %v, want an empty map", got)
	}

	none, err := f.Store.View(nil)
	if err != nil {
		t.Fatalf("construct the empty-allowlist view: %v", err)
	}
	idPlain := messageRowID(t, f.Store, f.ConvA, f.PlainTS)
	got, err = none.GetMessagesByIDs([]string{idPlain})
	if err != nil {
		t.Fatalf("get messages by ids through an empty allowlist: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("get messages by ids through an empty allowlist = %v, want an empty map", got)
	}
}

// TestGetMessagesByIDs_FailsLoudlyOnAClosedStore pins the closed-store rule
// hydration resolves through readDB: a view held across its Store's Close
// fails the batch fetch with an error rather than dereferencing a retired
// handle.
func TestGetMessagesByIDs_FailsLoudlyOnAClosedStore(t *testing.T) {
	f, _ := openEmbeddingsStore(t)
	v, err := f.Store.View([]string{f.ConvA})
	if err != nil {
		t.Fatalf("construct the ConvA view: %v", err)
	}
	if err := f.Store.Close(); err != nil {
		t.Fatalf("close the fixture store: %v", err)
	}
	if _, err := v.GetMessagesByIDs([]string{"1"}); err == nil || !strings.Contains(err.Error(), "store is closed") {
		t.Errorf("get messages by ids on a closed store = %v, want an error reporting the store is closed", err)
	}
}

// TestGetMessagesByIDs_HydratesEveryIDAcrossChunkBoundaries pins the
// chunked IN clause (FR-008): an id list longer than scanAllowlistChunk
// executes as multiple statements whose result maps merge, so a hit in the
// second chunk is neither lost nor segregated — the same merge the scan's
// own chunked allowlist takes. 600 generated ids plus one seeded id cross
// the 500-id boundary as one full chunk and one partial second.
func TestGetMessagesByIDs_HydratesEveryIDAcrossChunkBoundaries(t *testing.T) {
	f, _ := openEmbeddingsStore(t)

	const generated = 600
	f.GenerateTermMessages(t, f.ConvC, "chunky", generated)

	v, err := f.Store.View([]string{f.ConvA, f.ConvC})
	if err != nil {
		t.Fatalf("construct the ConvA and ConvC view: %v", err)
	}

	type generatedRow struct{ ts, id string }
	rows := make([]generatedRow, 0, generated)
	for i := 1; i <= generated; i++ {
		ts := fmt.Sprintf("%d.%06d", fixtureGenerateBaseTS, i)
		rows = append(rows, generatedRow{ts, messageRowID(t, f.Store, f.ConvC, ts)})
	}
	ids := make([]string, 0, generated+1)
	for _, row := range rows {
		ids = append(ids, row.id)
	}
	idPlain := messageRowID(t, f.Store, f.ConvA, f.PlainTS)
	ids = append(ids, idPlain)

	got, err := v.GetMessagesByIDs(ids)
	if err != nil {
		t.Fatalf("get messages by %d ids: %v", len(ids), err)
	}
	if len(got) != generated+1 {
		t.Fatalf("hydrated %d messages, want %d (every requested id, both chunks)", len(got), generated+1)
	}
	for i, row := range rows {
		msg, ok := got[row.id]
		if !ok {
			t.Errorf("generated message %d missing from the hydration map (second-chunk ids included)", i+1)
			continue
		}
		if msg.ConversationID != f.ConvC || msg.TS != row.ts {
			t.Errorf("generated message %d = {Conv %q, TS %q}, want {Conv %q, TS %q}", i+1, msg.ConversationID, msg.TS, f.ConvC, row.ts)
		}
		if msg.Text == nil || *msg.Text != fmt.Sprintf("chunky hit %d", i+1) {
			t.Errorf("generated message %d Text = %v, want %q", i+1, msg.Text, fmt.Sprintf("chunky hit %d", i+1))
		}
	}
	if _, ok := got[idPlain]; !ok {
		t.Error("the seeded ConvA id missing from the hydration map")
	}
}
