package store

import (
	"slices"
	"testing"
)

// TestMessageMetadata_RoundTripsThroughTheReadSurface pins the JSON-column
// decode the fixture's metadata thread carries: real reaction, file, and
// attachment payloads — not the nil arrays jsonArrayValue normalizes to []
// — and full edit metadata, returned by every message query (search, thread
// retrieval, day context) as the exact values the write path stored
// (TC-009), so a column-order swap in messageColumnsSQL or JSON-tag drift
// between the write and read shapes decodes loudly instead of silently.
// The bot reply round-trips the schema's bot_id-only shape: a NULL user_id
// row decoding to a nil Message.UserID — bot_id itself never enters the
// store (design decision 4 keeps it in the raw JSONL).
func TestMessageMetadata_RoundTripsThroughTheReadSurface(t *testing.T) {
	f := SeedFixture(t)
	v := mustSearchView(t, f, f.ConvA)

	// Search: the metadata message's term returns it with its payloads.
	results := mustSearch(t, v, f.TermMetadata, SearchOptions{})
	if len(results) != 1 {
		t.Fatalf("search %q returned %d results, want the metadata message only", f.TermMetadata, len(results))
	}
	assertMetadataPayload(t, "search result", results[0], f)

	// Thread retrieval: the same payloads on the thread's parent, and the
	// bot reply decodes with a nil UserID.
	thread := mustGetThread(t, v, f.ConvA, f.MetadataTS)
	assertMetadataPayload(t, "thread parent", thread.Parent, f)
	if got := threadReplyTSs(thread); !slices.Equal(got, []string{f.BotTS}) {
		t.Fatalf("metadata thread replies = %v, want only the bot reply at %s", got, f.BotTS)
	}
	assertBotReply(t, "thread reply", thread.Replies[0], f)

	// Day context: the metadata message is its day's only top-level item,
	// carrying the same payloads, and the bot reply counts as its reply.
	items := mustGetDayContext(t, v, f.ConvA, f.MetadataDay, DayContextOptions{})
	if len(items) != 1 || items[0].TS != f.MetadataTS {
		t.Fatalf("day context on %s = %v, want only the metadata message at %s", f.MetadataDay, dayContextTSs(items), f.MetadataTS)
	}
	assertMetadataPayload(t, "day-context item", items[0].Message, f)
	if got := items[0].ReplyCount; got != 1 {
		t.Errorf("metadata message reply count = %d, want 1: the bot reply must count", got)
	}

	// The bot message through search as well: its term returns it with a
	// nil UserID — the bot_id-only round trip on the read surface.
	botResults := mustSearch(t, v, f.TermBot, SearchOptions{})
	if len(botResults) != 1 {
		t.Fatalf("search %q returned %d results, want the bot message only", f.TermBot, len(botResults))
	}
	assertBotReply(t, "search result", botResults[0], f)
}

// assertMetadataPayload asserts message carries the fixture's metadata
// payloads exactly: the reaction, file, and attachment values and the edit
// metadata — user and timestamp both — that SeedFixture stored. where names
// the query the message arrived through in failure messages.
func assertMetadataPayload(t *testing.T, where string, message Message, f *Fixture) {
	t.Helper()
	reactionsEqual := func(a, b Reaction) bool {
		return a.Name == b.Name && a.Count == b.Count && slices.Equal(a.Users, b.Users)
	}
	if !slices.EqualFunc(message.Reactions, f.MetadataReactions, reactionsEqual) {
		t.Errorf("%s reactions = %+v, want %+v", where, message.Reactions, f.MetadataReactions)
	}
	if !slices.Equal(message.Files, f.MetadataFiles) {
		t.Errorf("%s files = %+v, want %+v", where, message.Files, f.MetadataFiles)
	}
	if !slices.Equal(message.Attachments, f.MetadataAttachments) {
		t.Errorf("%s attachments = %+v, want %+v", where, message.Attachments, f.MetadataAttachments)
	}
	if message.Edited == nil || *message.Edited != *f.MetadataEdited {
		t.Errorf("%s edited = %+v, want %+v: the edit metadata's user and ts must round-trip", where, message.Edited, f.MetadataEdited)
	}
}

// assertBotReply asserts message is the fixture's bot-posted reply in the
// bot_id-only shape: a nil UserID — the read surface's decode of the row's
// NULL user_id — with its own text intact. where names the query the
// message arrived through in failure messages.
func assertBotReply(t *testing.T, where string, message Message, f *Fixture) {
	t.Helper()
	if message.UserID != nil {
		t.Errorf("%s at %s user = %q, want nil: a bot_id-only message carries no user", where, message.TS, *message.UserID)
	}
	if message.TS != f.BotTS {
		t.Errorf("%s ts = %s, want %s", where, message.TS, f.BotTS)
	}
	if message.Text == nil || *message.Text != fixtureBotText {
		t.Errorf("%s text = %v, want %q", where, message.Text, fixtureBotText)
	}
}
