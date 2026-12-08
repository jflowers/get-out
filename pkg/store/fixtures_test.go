package store

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jflowers/get-out/pkg/models"
	"github.com/jflowers/get-out/pkg/rawrecord"
)

// The fixture's stable identifiers and search terms (sqlite-fts5-schema-and-
// queries task 5.1). Every ID matches the rawrecord-safe charset, and every
// term is chosen so it matches exactly its documented number of messages
// across the whole dataset — TestSeedFixture_SeedsTheQuerySurface pins those
// counts so a term collision fails here, not in a phase-5 query test.
const (
	fixtureTeamID = "T06FIXED"

	fixtureConvA = "C06FIXA" // "eng": the search-surface conversation
	fixtureConvB = "C06FIXB" // "ops": the scoping conversation
	fixtureConvC = "C06FIXC" // "eng-bulk": the generator's empty target

	fixtureUserAlice = "U06ALICE"
	fixtureUserBob   = "U06BOB"
	fixtureUserGone  = "U06GONE"
	fixtureUserBot   = "U06BOT"

	fixtureTermPlain      = "alpha"      // three messages: ConvA day one, ConvA day four, ConvB day one
	fixtureTermEdited     = "echo"       // the edited message's winning revision only
	fixtureTermSuperseded = "delta"      // the superseded revision only — never matches
	fixtureTermTombstoned = "foxtrot"    // the tombstoned message's live text — never matches
	fixtureTermRedacted   = "redacted"   // the redacted thread parent's placeholder
	fixtureTermLinkLabel  = "monitoring" // the labeled link's label token
	fixtureTermLinkURL    = "queue"      // the labeled link's URL token (queue-depth)
	fixtureTermCode       = "deploy"     // the fenced code block's identifier
	fixtureTermCase       = "whiskey"    // its own lower-, title-, and uppercase variants
	fixtureTermMetadata   = "sierra"     // the metadata message, the only one carrying real JSON payloads
	fixtureTermBot        = "tango"      // the bot-posted reply, the only message carrying no user
)

// The fixture's message timestamps and UTC days. Timestamps are canonical
// Slack seconds.microseconds text on a fixed calendar — 2026-04-05 through
// 2026-04-09 UTC — so day boundaries and cross-day threads are exact, and
// each conversation's microsecond suffixes are unique so no two records
// collide on the (conversation_id, ts) identity key.
const (
	fixturePlainTS                = "1775383200.000100" // 2026-04-05 10:00:00Z, ConvA
	fixtureEditedTS               = "1775383500.000200" // 2026-04-05 10:05:00Z, ConvA
	fixtureTombstoneTS            = "1775383800.000300" // 2026-04-05 10:10:00Z, ConvA
	fixtureSlackishTS             = "1775390400.000400" // 2026-04-05 12:00:00Z, ConvA
	fixtureCaseTS                 = "1775390700.000500" // 2026-04-05 12:05:00Z, ConvA
	fixtureDayFirstTS             = "1775466000.000600" // 2026-04-06 09:00:00Z, ConvA
	fixtureDaySecondTS            = "1775467800.000700" // 2026-04-06 09:30:00Z, ConvA
	fixtureThreadParentTS         = "1775469600.000800" // 2026-04-06 10:00:00Z, ConvA
	fixtureThreadDeletedReplyTS   = "1775473200.000900" // 2026-04-06 11:00:00Z, ConvA
	fixtureThreadReplyNextDayTS   = "1775552400.001000" // 2026-04-07 09:00:00Z, ConvA
	fixturePlainFollowUpTS        = "1775638800.001100" // 2026-04-08 09:00:00Z, ConvA
	fixtureThreadReplyDaysLaterTS = "1775725200.001200" // 2026-04-09 09:00:00Z, ConvA
	fixtureMetadataTS             = "1775811600.001300" // 2026-04-10 09:00:00Z, ConvA
	fixtureBotTS                  = "1775815200.001400" // 2026-04-10 10:00:00Z, ConvA
	fixtureMetadataEditedTS       = "1775811605.000000" // the metadata message's edit, five seconds later

	fixturePlainConvBTS    = "1775383200.000100" // 2026-04-05 10:00:00Z, ConvB
	fixtureBoundaryLateTS  = "1775519999.000200" // 2026-04-06 23:59:59Z, ConvB
	fixtureBoundaryEarlyTS = "1775520001.000300" // 2026-04-07 00:00:01Z, ConvB

	fixtureDayContextDay    = "2026-04-06" // ConvA's trio day; ConvB's boundary-late day
	fixtureBoundaryEarlyDay = "2026-04-07"
	fixtureMetadataDay      = "2026-04-10" // the metadata thread's day; no other seeded message shares it

	// fixtureBotSubtype is the Slack subtype a bot post carries. The row
	// keeps it as the bot-post marker: bot_id itself never enters the
	// store (design decision 4 keeps it in the raw JSONL), so the schema's
	// bot_id-only shape is a NULL user_id plus this subtype, and the read
	// surface's contract for it is Message.UserID nil.
	fixtureBotSubtype = "bot_message"

	// fixtureBotText is the bot reply's body; its search token is
	// fixtureTermBot.
	fixtureBotText = "tango: the rotation schedule is posted"

	// fixtureGenerateBaseTS predates every seeded timestamp, so generated
	// messages never collide with seeded ones even if a test points the
	// generator at ConvA or ConvB instead of ConvC.
	fixtureGenerateBaseTS = 1775000000 // 2026-03-31T18:13:20Z

	fixtureGenerateCollectedAt = "2026-03-31T18:13:30Z"
)

// Fixture is the shared query-surface dataset of the phase-5 store tests:
// a Store seeded through the write API with three conversations, four
// users, and the messages every query scenario needs — plain text, an
// edited message's superseded and winning revisions, a tombstoned message,
// a redacted thread parent, a thread whose replies span UTC days, a deleted
// reply, Slack-ish text, case variants of a search term, a metadata thread
// whose parent carries real reaction, file, and attachment payloads plus
// full edit metadata with a bot_id-only reply, and the identifiers and
// anchor values those tests reference. SeedFixture builds
// one on a t.TempDir database per test (TC-004, TC-010), so tests share no
// rows and no ordering.
type Fixture struct {
	// Store is the seeded, writable store. It closes with the test.
	Store *Store

	// Conversations holds the seeded conversations in seed order; listing
	// tests derive their expected order (name, then id) from it.
	Conversations []Conversation

	// Users holds the seeded users in seed order: a human, a second human,
	// a deleted user, and a bot.
	Users []User

	// ConvA is "eng", the search-surface conversation: the plain, edited,
	// tombstoned, redacted, thread, and Slack-ish messages live here.
	ConvA string

	// ConvB is "ops", the scoping conversation: it shares TermPlain with
	// ConvA and carries the day-boundary pair.
	ConvB string

	// ConvC is "eng-bulk", seeded with no messages; GenerateTermMessages
	// writes into it so paging and clamp counts stay clean.
	ConvC string

	// UserAlice is a human user. She authors most ConvA messages, and the
	// Slack-ish ConvA message mentions her ID, so searching her ID finds
	// that mention.
	UserAlice string

	// UserBob is a human user. He authors the ConvB messages, the Slack-ish
	// ConvA message, and the thread's days-later reply.
	UserBob string

	// UserGone is a deleted user and a ConvB member.
	UserGone string

	// UserBot is a bot user and a ConvC member.
	UserBot string

	// TermPlain matches three messages: ConvA on 2026-04-05, ConvA on
	// 2026-04-08, and ConvB on 2026-04-05.
	TermPlain string

	// TermEdited matches only the edited message's winning revision.
	TermEdited string

	// TermSuperseded matches nothing: the superseded revision lost
	// revision resolution.
	TermSuperseded string

	// TermTombstoned matches nothing: its message's live text was
	// tombstoned.
	TermTombstoned string

	// TermRedacted matches the redacted thread parent's placeholder text.
	TermRedacted string

	// TermLinkLabel matches the Slack-ish message's labeled link by its
	// label token.
	TermLinkLabel string

	// TermLinkURL matches the same link by a token of its URL.
	TermLinkURL string

	// TermCode matches the Slack-ish message's fenced code block by its
	// identifier.
	TermCode string

	// TermCase matches its own lower-, title-, and uppercase variants in
	// one message.
	TermCase string

	// RedactionCategories are the sensitivity categories the redacted
	// thread parent carries.
	RedactionCategories []string

	// PlainTS, PlainFollowUpTS, and PlainConvBTS are the timestamps of the
	// three TermPlain messages — the bounds and exclusivity checks of
	// time-filter tests use them.
	PlainTS         string
	PlainFollowUpTS string
	PlainConvBTS    string

	// EditedTS is the edited message's timestamp; both revisions share it.
	EditedTS string

	// TombstoneTS is the tombstoned message's timestamp.
	TombstoneTS string

	// ThreadParentTS is the thread parent's timestamp — the redacted
	// message, and the third top-level message of DayContextDay.
	ThreadParentTS string

	// ThreadReplyNextDayTS is a non-deleted reply posted the UTC day after
	// the parent.
	ThreadReplyNextDayTS string

	// ThreadReplyDaysLaterTS is a non-deleted reply posted days after the
	// parent.
	ThreadReplyDaysLaterTS string

	// ThreadDeletedReplyTS is the tombstoned reply: excluded from threads
	// and from reply counts.
	ThreadDeletedReplyTS string

	// DayContextDay is the UTC day whose ConvA top-level messages are
	// exactly three: DayFirstTS and DaySecondTS with no replies, and
	// ThreadParentTS with two.
	DayContextDay string

	// DayFirstTS and DaySecondTS are the reply-less top-level ConvA
	// messages on DayContextDay.
	DayFirstTS  string
	DaySecondTS string

	// BoundaryLateDay is the UTC day BoundaryLateTS — ConvB at 23:59:59Z —
	// closes; BoundaryEarlyDay is the day BoundaryEarlyTS — ConvB at
	// 00:00:01Z — opens. The pair lands in different days.
	BoundaryLateDay  string
	BoundaryLateTS   string
	BoundaryEarlyDay string
	BoundaryEarlyTS  string

	// TermMetadata matches only the metadata message.
	TermMetadata string

	// TermBot matches only the bot-posted reply.
	TermBot string

	// MetadataTS is the metadata thread's parent: the message carrying
	// real reaction, file, and attachment payloads and full edit metadata,
	// so the JSON columns' decode is exercised beyond the empty array.
	MetadataTS string

	// BotTS is the bot-posted reply's timestamp — a bot_id-only message
	// with no user.
	BotTS string

	// MetadataDay is the UTC day the metadata thread lives on, alone.
	MetadataDay string

	// MetadataReactions, MetadataFiles, and MetadataAttachments are the
	// exact payloads the metadata message carries; every read that
	// returns the message must decode them back to these values (TC-009).
	MetadataReactions   []Reaction
	MetadataFiles       []File
	MetadataAttachments []Attachment

	// MetadataEdited is the metadata message's edit metadata, carrying
	// both the editing user and the edit timestamp.
	MetadataEdited *Edited
}

// SeedFixture opens a fresh writable store on a t.TempDir database, seeds it
// through the write API with the shared query-surface dataset, and returns
// the fixture anchors describing what was seeded. The store closes with the
// test. Seeding is deterministic — the same records in the same order on
// every call — so the determinism test (task 6.1) can populate two stores
// and compare every query against both.
func SeedFixture(t *testing.T) *Fixture {
	t.Helper()
	s := openTestStore(t)
	f := &Fixture{
		Store: s,
		Conversations: []Conversation{
			{ID: fixtureConvA, Name: "eng", Type: models.ConversationTypeChannel, Members: []string{fixtureUserAlice, fixtureUserBob}},
			{ID: fixtureConvB, Name: "ops", Type: models.ConversationTypePrivateChannel, Members: []string{fixtureUserBob, fixtureUserGone}},
			{ID: fixtureConvC, Name: "eng-bulk", Type: models.ConversationTypeChannel, Members: []string{fixtureUserAlice, fixtureUserBot}},
		},
		Users: []User{
			{ID: fixtureUserAlice, DisplayName: "alice", RealName: "Alice Ames"},
			{ID: fixtureUserBob, DisplayName: "bob", RealName: "Bob Bly"},
			{ID: fixtureUserGone, DisplayName: "former", RealName: "Former Member", Deleted: true},
			{ID: fixtureUserBot, DisplayName: "helpbot", RealName: "HelpBot", IsBot: true},
		},
		ConvA: fixtureConvA, ConvB: fixtureConvB, ConvC: fixtureConvC,
		UserAlice: fixtureUserAlice, UserBob: fixtureUserBob,
		UserGone: fixtureUserGone, UserBot: fixtureUserBot,
		TermPlain: fixtureTermPlain, TermEdited: fixtureTermEdited,
		TermSuperseded: fixtureTermSuperseded, TermTombstoned: fixtureTermTombstoned,
		TermRedacted: fixtureTermRedacted, TermLinkLabel: fixtureTermLinkLabel,
		TermLinkURL: fixtureTermLinkURL, TermCode: fixtureTermCode, TermCase: fixtureTermCase,
		RedactionCategories: []string{"hr", "legal"},
		PlainTS:             fixturePlainTS, PlainFollowUpTS: fixturePlainFollowUpTS, PlainConvBTS: fixturePlainConvBTS,
		EditedTS: fixtureEditedTS, TombstoneTS: fixtureTombstoneTS,
		ThreadParentTS: fixtureThreadParentTS, ThreadReplyNextDayTS: fixtureThreadReplyNextDayTS,
		ThreadReplyDaysLaterTS: fixtureThreadReplyDaysLaterTS, ThreadDeletedReplyTS: fixtureThreadDeletedReplyTS,
		DayContextDay: fixtureDayContextDay, DayFirstTS: fixtureDayFirstTS, DaySecondTS: fixtureDaySecondTS,
		BoundaryLateDay: fixtureDayContextDay, BoundaryLateTS: fixtureBoundaryLateTS,
		BoundaryEarlyDay: fixtureBoundaryEarlyDay, BoundaryEarlyTS: fixtureBoundaryEarlyTS,
		TermMetadata: fixtureTermMetadata, TermBot: fixtureTermBot,
		MetadataTS: fixtureMetadataTS, BotTS: fixtureBotTS, MetadataDay: fixtureMetadataDay,
		MetadataReactions:   fixtureMetadataReactions(),
		MetadataFiles:       fixtureMetadataFiles(),
		MetadataAttachments: fixtureMetadataAttachments(),
		MetadataEdited:      &rawrecord.Edited{User: fixtureUserBob, TS: fixtureMetadataEditedTS},
	}

	// Conversations and users first; the messages reference their IDs.
	if err := s.PutConversations(f.Conversations); err != nil {
		t.Fatalf("seed fixture: store conversations: %v", err)
	}
	if err := s.PutUsers(f.Users); err != nil {
		t.Fatalf("seed fixture: store users: %v", err)
	}
	seedFixtureMessages(t, s)
	return f
}

// seedFixtureMessages seeds the fixture's messages through the write API as
// a sequence of collection passes: day-one top-level messages, the edited
// message's two revisions, the tombstone pair, the day-context trio with its
// thread, the deleted reply's tombstone, ConvB's messages, and the metadata
// thread with its bot reply. The body is
// a declarative calendar rather than extracted helpers (CS-010's ~50-line
// guidance yields to a dataset whose value is reading as one table); the
// order is fixed so row content and rowids stay deterministic.
func seedFixtureMessages(t *testing.T, s *Store) {
	t.Helper()
	put := func(what string, records ...rawrecord.MessageRecord) {
		t.Helper()
		if err := s.PutMessages(records); err != nil {
			t.Fatalf("seed fixture: store %s: %v", what, err)
		}
	}

	// Day one of ConvA: the plain message, the Slack-ish message, and the
	// case-variant message.
	put("day-one messages",
		fixtureRecord(fixtureConvA, fixturePlainTS, fixtureUserAlice, "shipping the alpha checklist today", "2026-04-05T10:00:30Z"),
		fixtureRecord(fixtureConvA, fixtureSlackishTS, fixtureUserBob, fixtureSlackishText(), "2026-04-05T12:00:30Z"),
		fixtureRecord(fixtureConvA, fixtureCaseTS, fixtureUserAlice, "flag says: whiskey Whiskey WHISKEY", "2026-04-05T12:05:30Z"),
	)

	// The edited message: the superseded revision arrives first; the
	// winning revision, carrying the edit metadata, supersedes it.
	put("the superseded revision",
		fixtureRecord(fixtureConvA, fixtureEditedTS, fixtureUserAlice, "first take: the delta approach", "2026-04-05T10:05:30Z"))
	winning := fixtureRecord(fixtureConvA, fixtureEditedTS, fixtureUserAlice, "final take: the echo approach", "2026-04-05T10:06:30Z")
	winning.Edited = &rawrecord.Edited{User: fixtureUserAlice, TS: "1775383506.000000"}
	put("the winning revision", winning)

	// The tombstoned message: the live revision arrives, then the tombstone.
	put("the live tombstone predecessor",
		fixtureRecord(fixtureConvA, fixtureTombstoneTS, fixtureUserAlice, "reminder: foxtrot review at noon", "2026-04-05T10:10:30Z"))
	tombstone := fixtureRecord(fixtureConvA, fixtureTombstoneTS, fixtureUserAlice, "", "2026-04-05T10:11:30Z")
	tombstone.Deleted = true
	tombstone.Text = nil
	put("the tombstone", tombstone)

	// The day-context trio and its thread: two reply-less top-level
	// messages, the redacted parent, the deleted reply's live revision, the
	// cross-day replies, and the day-four TermPlain follow-up.
	parent := fixtureRecord(fixtureConvA, fixtureThreadParentTS, fixtureUserAlice, "[redacted]", "2026-04-06T10:00:30Z")
	parent.Redaction = rawrecord.RedactionInfo{
		Redacted:     true,
		Categories:   []string{"hr", "legal"},
		Classifier:   "granite3-guardian:8b",
		ClassifiedAt: "2026-04-06T10:00:31Z",
	}
	parentTS := fixtureThreadParentTS
	threadReply := func(ts, userID, text, collectedAt string) rawrecord.MessageRecord {
		record := fixtureRecord(fixtureConvA, ts, userID, text, collectedAt)
		record.ThreadTS = &parentTS
		return record
	}
	put("the day-context trio and thread",
		fixtureRecord(fixtureConvA, fixtureDayFirstTS, fixtureUserAlice, "november notes: quiet day ahead", "2026-04-06T09:00:30Z"),
		fixtureRecord(fixtureConvA, fixtureDaySecondTS, fixtureUserAlice, "oscar status: all green", "2026-04-06T09:30:30Z"),
		parent,
		threadReply(fixtureThreadDeletedReplyTS, fixtureUserBob, "papa reply: see you tuesday", "2026-04-06T11:00:30Z"),
		threadReply(fixtureThreadReplyNextDayTS, fixtureUserAlice, "quebec reply from the next day", "2026-04-07T09:00:30Z"),
		threadReply(fixtureThreadReplyDaysLaterTS, fixtureUserBob, "romeo reply from days later", "2026-04-09T09:00:30Z"),
		fixtureRecord(fixtureConvA, fixturePlainFollowUpTS, fixtureUserAlice, "alpha follow-up: archive updated", "2026-04-08T09:00:30Z"),
	)

	// The deleted reply: its live revision arrived in the batch above; the
	// tombstone supersedes it.
	replyTombstone := threadReply(fixtureThreadDeletedReplyTS, fixtureUserBob, "", "2026-04-06T11:01:30Z")
	replyTombstone.Deleted = true
	replyTombstone.Text = nil
	put("the deleted reply's tombstone", replyTombstone)

	// ConvB: the shared-term message and the day-boundary pair.
	put("ConvB messages",
		fixtureRecord(fixtureConvB, fixturePlainConvBTS, fixtureUserBob, "alpha mirrored to the ops channel", "2026-04-05T10:00:30Z"),
		fixtureRecord(fixtureConvB, fixtureBoundaryLateTS, fixtureUserBob, "kilo at the day boundary", "2026-04-06T23:59:59Z"),
		fixtureRecord(fixtureConvB, fixtureBoundaryEarlyTS, fixtureUserBob, "lima just past midnight", "2026-04-07T00:00:02Z"),
	)

	// The metadata thread, on a day no other seeded message touches: a
	// parent carrying real reaction, file, and attachment payloads plus
	// full edit metadata — the JSON columns' non-empty round trip — and a
	// bot_id-only reply with no user. The parent is top-level so every
	// message query (search, thread, day context) can return it with its
	// payloads decoded.
	metadata := fixtureRecord(fixtureConvA, fixtureMetadataTS, fixtureUserBob, "sierra summary: the standup digest", "2026-04-10T09:00:30Z")
	metadata.Edited = &rawrecord.Edited{User: fixtureUserBob, TS: fixtureMetadataEditedTS}
	metadata.Reactions = fixtureMetadataReactions()
	metadata.Files = fixtureMetadataFiles()
	metadata.Attachments = fixtureMetadataAttachments()
	metadataTS := fixtureMetadataTS
	botReply := fixtureRecord(fixtureConvA, fixtureBotTS, fixtureUserAlice, fixtureBotText, "2026-04-10T10:00:30Z")
	botReply.User = nil // bot_id-only: the row stores a NULL user_id
	botReply.Subtype = stringPtr(fixtureBotSubtype)
	botReply.ThreadTS = &metadataTS
	put("the metadata thread", metadata, botReply)
}

// GenerateTermMessages stores n generated messages into conversationID —
// ConvC, which seeds empty, keeps paging counts clean — each matching term,
// on unique canonical timestamps at a fixed base that predates every seeded
// message. Generation is deterministic: the same (conversationID, term, n)
// produces the same records in the same order on every call, so
// determinism tests can populate two stores identically. It is the dataset
// for the paging (disjoint pages) and clamp (limit 200) scenarios of task
// 5.2. A non-positive n stores nothing.
func (f *Fixture) GenerateTermMessages(t *testing.T, conversationID, term string, n int) {
	t.Helper()
	records := make([]rawrecord.MessageRecord, 0, n)
	for i := 1; i <= n; i++ {
		records = append(records, fixtureRecord(
			conversationID,
			fmt.Sprintf("%d.%06d", fixtureGenerateBaseTS, i),
			fixtureUserAlice,
			fmt.Sprintf("%s hit %d", term, i),
			fixtureGenerateCollectedAt,
		))
	}
	if err := f.Store.PutMessages(records); err != nil {
		t.Fatalf("generate %d messages matching %q into %s: %v", n, term, conversationID, err)
	}
}

// fixtureRecord builds a complete, valid rawrecord.MessageRecord for
// (conversationID, ts) authored by userID with text and collectedAt,
// carrying deterministic provenance — the fixture host and a content digest
// derived from the record's identity — so two seeded stores hold identical
// rows. Tests override fields on the result to build specific revisions.
func fixtureRecord(conversationID, ts, userID, text, collectedAt string) rawrecord.MessageRecord {
	digest := sha256.Sum256([]byte(conversationID + "\x00" + ts + "\x00" + text))
	return rawrecord.MessageRecord{
		SchemaVersion:  rawrecord.SchemaVersion,
		TeamID:         fixtureTeamID,
		ConversationID: conversationID,
		TS:             ts,
		User:           &userID,
		Text:           &text,
		CollectedAt:    collectedAt,
		CollectorHost:  "fixture-host",
		ContentSHA256:  hex.EncodeToString(digest[:]),
	}
}

// fixtureSlackishText renders the Slack-ish message body: a mention of
// Alice, a labeled link whose label and URL carry distinct search tokens,
// and a fenced code block whose function name is a search token. The
// fmt.Sprintf composition ties the tokens to the constants the Fixture
// exposes, so a term and its message cannot drift apart.
func fixtureSlackishText() string {
	return fmt.Sprintf(
		"<@%s> check the <https://example.com/%s-depth|%s dashboard> before standup:\n"+
			"```go\nfunc %s() error {\n\treturn nil\n}\n```",
		fixtureUserAlice, fixtureTermLinkURL, fixtureTermLinkLabel, fixtureTermCode,
	)
}

// fixtureMetadataReactions builds the metadata message's reaction payload:
// one emoji with two reacting users, exercising the nested Users array a
// nil slice never reaches through jsonArrayValue. A fresh literal per call
// keeps the value deterministic while never sharing mutable state between
// seeds (CS-007).
func fixtureMetadataReactions() []Reaction {
	return []Reaction{{
		Name:  "eyes",
		Users: []string{fixtureUserAlice, fixtureUserBob},
		Count: 2,
	}}
}

// fixtureMetadataFiles builds the metadata message's file payload: one
// uploaded file's metadata, with string, integer, and boolean fields set so
// JSON-tag drift on any of the three kinds decodes to a value this fixture
// can see. File bodies are never part of the contract, only metadata.
func fixtureMetadataFiles() []File {
	return []File{{
		ID:                 "F06DIGEST",
		Created:            1775811000,
		Name:               "standup-digest.txt",
		Title:              "Standup digest",
		Mimetype:           "text/plain",
		Filetype:           "text",
		PrettyType:         "Plain Text",
		User:               fixtureUserBob,
		Size:               2048,
		Mode:               "hosted",
		IsExternal:         false,
		IsPublic:           true,
		URLPrivate:         "https://example.com/files/F06DIGEST/download",
		URLPrivateDownload: "https://example.com/files/F06DIGEST/download",
		Permalink:          "https://example.com/archives/D06META/standup-digest",
	}}
}

// fixtureMetadataAttachments builds the metadata message's attachment
// payload: one rich attachment, again mixing string, integer, and boolean
// fields so drift on any field kind surfaces in the decoded value.
func fixtureMetadataAttachments() []Attachment {
	return []Attachment{{
		ID:          1,
		Fallback:    "sierra digest: three items shipped",
		Color:       "36a64f",
		Title:       "Standup digest",
		TitleLink:   "https://example.com/digest/2026-04-10",
		Text:        "sierra digest: three items shipped, one open question",
		ServiceName: "get-out",
		MsgUnfurl:   true,
	}}
}

// countTopLevelOnDay counts the non-deleted top-level messages of
// conversationID whose ts falls in the UTC day — the row-level shape
// View.GetDayContext will list once task 5.4 lands. It pins the fixture's
// calendar: a seeded timestamp that misses its intended day moves this
// count.
func countTopLevelOnDay(t *testing.T, s *Store, conversationID, day string) int {
	t.Helper()
	start, err := time.Parse(time.DateOnly, day)
	if err != nil {
		t.Fatalf("parse fixture day %q: %v", day, err)
	}
	end := start.AddDate(0, 0, 1)
	var count int
	if err := s.db.QueryRow(
		`SELECT count(*) FROM messages
		 WHERE conversation_id = ? AND thread_ts IS NULL AND deleted = 0
		   AND ts >= ? AND ts < ?`,
		conversationID,
		fmt.Sprintf("%d.000000", start.Unix()),
		fmt.Sprintf("%d.000000", end.Unix()),
	).Scan(&count); err != nil {
		t.Fatalf("count top-level %s messages on %s: %v", conversationID, day, err)
	}
	return count
}

// TestSeedFixture_SeedsTheQuerySurface pins the fixture contract itself:
// the row counts, revision resolutions, redaction state, FTS reachability
// of every exposed term, the day-context trio, the day-boundary pair, the
// metadata thread's stored JSON payloads, and the bot reply's bot_id-only
// row shape — the phase-5 query tests build on all of it. A failure here
// means the shared dataset is wrong, not a query.
func TestSeedFixture_SeedsTheQuerySurface(t *testing.T) {
	f := SeedFixture(t)
	s := f.Store

	if got := messageCount(t, s); got != 17 {
		t.Errorf("seeded messages rows = %d, want 17: fourteen ConvA rows plus three ConvB rows, with revisions collapsed", got)
	}
	var conversationRows, userRows int
	if err := s.db.QueryRow(`SELECT count(*) FROM conversations`).Scan(&conversationRows); err != nil {
		t.Fatalf("count conversations rows: %v", err)
	}
	if conversationRows != len(f.Conversations) {
		t.Errorf("conversations rows = %d, want %d", conversationRows, len(f.Conversations))
	}
	if err := s.db.QueryRow(`SELECT count(*) FROM users`).Scan(&userRows); err != nil {
		t.Fatalf("count users rows: %v", err)
	}
	if userRows != len(f.Users) {
		t.Errorf("users rows = %d, want %d", userRows, len(f.Users))
	}

	// Every exposed term reaches exactly its expected number of FTS
	// entries, asserted directly against the index because the search API
	// lands with task 5.2.
	termHits := []struct {
		term string
		want int
	}{
		{f.TermPlain, 3},
		{f.TermEdited, 1},
		{f.TermSuperseded, 0},
		{f.TermTombstoned, 0},
		{f.TermRedacted, 1},
		{f.TermLinkLabel, 1},
		{f.TermLinkURL, 1},
		{f.TermCode, 1},
		{f.TermCase, 1},
		{f.TermMetadata, 1},
		{f.TermBot, 1},
		{f.UserAlice, 1},
	}
	for _, tc := range termHits {
		if got := ftsMatches(t, s, tc.term); got != tc.want {
			t.Errorf("MATCH %q over the fixture = %d, want %d", tc.term, got, tc.want)
		}
	}

	// Revision resolution: the winning edit replaced the superseded text,
	// and both tombstones landed as deleted row state.
	edited := readMessageRow(t, s, f.ConvA, f.EditedTS)
	if edited.Text.String != "final take: the echo approach" {
		t.Errorf("edited message text = %q, want %q: the winning revision must resolve", edited.Text.String, "final take: the echo approach")
	}
	for _, ts := range []string{f.TombstoneTS, f.ThreadDeletedReplyTS} {
		if row := readMessageRow(t, s, f.ConvA, ts); !row.Deleted {
			t.Errorf("message at %s deleted = false, want true: the tombstone must resolve", ts)
		}
	}

	// Redaction state: the thread parent carries the flag and categories.
	parent := readMessageRow(t, s, f.ConvA, f.ThreadParentTS)
	if !parent.Redacted {
		t.Errorf("thread parent redacted = false, want true")
	}
	var categoriesJSON string
	if err := s.db.QueryRow(
		`SELECT redaction_categories FROM messages WHERE conversation_id = ? AND ts = ?`,
		f.ConvA, f.ThreadParentTS,
	).Scan(&categoriesJSON); err != nil {
		t.Fatalf("read the thread parent's redaction_categories: %v", err)
	}
	var categories []string
	if err := json.Unmarshal([]byte(categoriesJSON), &categories); err != nil {
		t.Fatalf("decode redaction_categories %q: %v", categoriesJSON, err)
	}
	if !slices.Equal(categories, f.RedactionCategories) {
		t.Errorf("thread parent redaction_categories = %v, want %v", categories, f.RedactionCategories)
	}

	// The metadata message's JSON columns hold their real payloads — not
	// the [] every nil slice normalizes to — pinned byte-exactly against
	// the expected values, so the write encoding cannot drift from the
	// fixture's declared contract.
	pinJSONColumn := func(column string, want any) {
		t.Helper()
		// column is a fixed literal at every call site below, never test
		// data, so the formatted statement carries no untrusted text.
		var got string
		if err := s.db.QueryRow(
			fmt.Sprintf(`SELECT %s FROM messages WHERE conversation_id = ? AND ts = ?`, column),
			f.ConvA, f.MetadataTS,
		).Scan(&got); err != nil {
			t.Fatalf("read the metadata message's %s: %v", column, err)
		}
		wantJSON, err := json.Marshal(want)
		if err != nil {
			t.Fatalf("marshal the expected %s value: %v", column, err)
		}
		if got != string(wantJSON) {
			t.Errorf("metadata message %s = %s, want %s", column, got, wantJSON)
		}
	}
	pinJSONColumn("reactions", f.MetadataReactions)
	pinJSONColumn("files", f.MetadataFiles)
	pinJSONColumn("attachments", f.MetadataAttachments)
	pinJSONColumn("edited", f.MetadataEdited)

	// The bot reply's row: user_id is NULL — the schema's documented
	// shape for bot_id-only messages — with the bot_message subtype
	// marking the post. bot_id itself stays in the raw JSONL (design
	// decision 4), so this row shape plus a nil Message.UserID is the
	// store's whole contract for a bot post.
	var botUser, botSubtype sql.NullString
	if err := s.db.QueryRow(
		`SELECT user_id, subtype FROM messages WHERE conversation_id = ? AND ts = ?`,
		f.ConvA, f.BotTS,
	).Scan(&botUser, &botSubtype); err != nil {
		t.Fatalf("read the bot reply's user_id and subtype: %v", err)
	}
	if botUser.Valid {
		t.Errorf("bot reply user_id = %q, want NULL: a bot_id-only message carries no user", botUser.String)
	}
	if !botSubtype.Valid || botSubtype.String != fixtureBotSubtype {
		t.Errorf("bot reply subtype = %v, want %q", botSubtype, fixtureBotSubtype)
	}

	// The day-context trio: exactly three top-level ConvA messages on
	// DayContextDay, and the parent's non-deleted replies number exactly
	// two, spanning days.
	if got := countTopLevelOnDay(t, s, f.ConvA, f.DayContextDay); got != 3 {
		t.Errorf("top-level ConvA messages on %s = %d, want 3", f.DayContextDay, got)
	}
	var replies int
	if err := s.db.QueryRow(
		`SELECT count(*) FROM messages WHERE conversation_id = ? AND thread_ts = ? AND deleted = 0`,
		f.ConvA, f.ThreadParentTS,
	).Scan(&replies); err != nil {
		t.Fatalf("count the thread's non-deleted replies: %v", err)
	}
	if replies != 2 {
		t.Errorf("non-deleted replies on the thread = %d, want 2", replies)
	}

	// The day-boundary pair: 23:59:59Z closes one day, 00:00:01Z opens the
	// next, and neither leaks into the other's day.
	if got := countTopLevelOnDay(t, s, f.ConvB, f.BoundaryLateDay); got != 1 {
		t.Errorf("top-level ConvB messages on %s = %d, want 1", f.BoundaryLateDay, got)
	}
	if got := countTopLevelOnDay(t, s, f.ConvB, f.BoundaryEarlyDay); got != 1 {
		t.Errorf("top-level ConvB messages on %s = %d, want 1", f.BoundaryEarlyDay, got)
	}
}

// TestFixtureGenerateTermMessages_ProducesMatchingRows pins the generator's
// contract: n stored rows, every one matching the term, and none disturbing
// the seeded dataset.
func TestFixtureGenerateTermMessages_ProducesMatchingRows(t *testing.T) {
	f := SeedFixture(t)
	const (
		term = "pager"
		n    = 7
	)
	f.GenerateTermMessages(t, f.ConvC, term, n)
	if got := messageCount(t, f.Store); got != 17+n {
		t.Errorf("messages rows after generating %d = %d, want %d", n, got, 17+n)
	}
	if got := ftsMatches(t, f.Store, term); got != n {
		t.Errorf("MATCH %q after generating %d = %d, want %d", term, n, got, n)
	}
}
