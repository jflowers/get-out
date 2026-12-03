package rawrecord

import (
	"errors"
	"io/fs"
	"strings"
	"testing"
)

// TestDayBucket_ReturnsUTCDayBucket pins the UTC day bucket for known
// epoch seconds. The late-evening and early-morning cases anchor the UTC
// rule from both directions: 23:30Z is already the next day in every zone
// east of UTC, and 00:30Z is still the previous day in every zone west of
// UTC, so an implementation that bucketed by local time fails at least one
// of them on any machine with a nonzero timezone offset (spec requirement:
// Day Bucketing MUST NOT depend on the local timezone).
func TestDayBucket_ReturnsUTCDayBucket(t *testing.T) {
	tests := []struct {
		name string
		ts   string
		want string
	}{
		// 0.000000 is the Unix epoch: 1970-01-01T00:00:00Z.
		{"UnixEpoch", "0.000000", "1970/01/01"},
		// 1775431800 is 2026-04-05T23:30:00Z — April 6 anywhere east of UTC.
		{"LateEveningUTC", "1775431800.000000", "2026/04/05"},
		// 1775349000 is 2026-04-05T00:30:00Z — April 4 anywhere west of UTC.
		{"EarlyMorningUTC", "1775349000.000000", "2026/04/05"},
		// 1709164800 is 2024-02-29T00:00:00Z: a leap day.
		{"LeapDay", "1709164800.000000", "2024/02/29"},
		// The second before the leap day, fractional part included.
		{"SecondBeforeLeapDay", "1709164799.999999", "2024/02/28"},
		// A day boundary falls on a whole second, so the fractional part
		// cannot move a record across days.
		{"FractionNeverCrossesDayBoundary", "1709164800.999999", "2024/02/29"},
		// 1775347200 is 2026-04-05T00:00:00Z — the day of the message in the
		// spec's edit scenario; an edit collected on 2026-12-03 still files
		// here, because bucketing uses ts, never collected_at.
		{"OriginalMessageDayOfEditScenario", "1775347200.000100", "2026/04/05"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := DayBucket(tt.ts)
			if err != nil {
				t.Fatalf("DayBucket(%q): %v", tt.ts, err)
			}
			if got != tt.want {
				t.Errorf("DayBucket(%q) = %q, want %q", tt.ts, got, tt.want)
			}
		})
	}
}

// TestDayBucket_RejectsInvalidTimestamps pins the ts grammar
// ^[0-9]+\.[0-9]+$: a ts that is not seconds.microseconds — including one
// whose seconds component overflows int64 — must fail rather than bucket to
// a plausible-looking day, and every error carries the "rawrecord: day
// bucket:" context prefix.
func TestDayBucket_RejectsInvalidTimestamps(t *testing.T) {
	tests := []struct {
		name string
		ts   string
	}{
		{"EmptyTS", ""},
		{"MissingFraction", "1712345678"},
		{"MissingSeconds", ".000100"},
		{"TrailingDot", "1712345678."},
		{"SecondDot", "1712345678.000100.5"},
		{"NegativeSeconds", "-1712345678.000100"},
		{"NonNumeric", "not-a-timestamp"},
		{"LeadingWhitespace", " 1712345678.000100"},
		{"NonASCIIDigits", "1712a45678.000100"},
		{"SecondsOverflow", "99999999999999999999.000001"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := DayBucket(tt.ts)
			if err == nil {
				t.Fatalf("DayBucket(%q) = %q, want an error", tt.ts, got)
			}
			if got != "" {
				t.Errorf("DayBucket(%q) returned %q alongside its error, want no bucket", tt.ts, got)
			}
			if !strings.Contains(err.Error(), "rawrecord: day bucket:") {
				t.Errorf("error %q is missing the rawrecord day bucket context prefix", err)
			}
		})
	}
}

// pathFixture returns the minimal record RecordPath needs: the identity
// fields it validates and the ts it buckets. RecordPath derives from these
// alone, so the rest of the record is deliberately absent.
func pathFixture(teamID, conversationID, ts string) *MessageRecord {
	return &MessageRecord{TeamID: teamID, ConversationID: conversationID, TS: ts}
}

// TestRecordPath_DerivesDayFilePath pins the layout
// raw/{team_id}/{conversation_id}/{yyyy}/{mm}/{dd}.jsonl. The edit case is
// the spec's edit scenario: a message posted on 2026-04-05 and edited on
// 2026-12-03 still files under the original day, because the path derives
// from ts, never collected_at. The thread-reply case pins that a reply
// files under its own day, never the parent's. The fixture-timestamp case
// uses the package-wide fixture ts (1712345678.000100), whose UTC day is
// 2024-04-05 — the spec scenario's "2026-04-05" parenthetical mis-dates
// that epoch, so the 2026 expectations ride on the 1775347200 cases.
func TestRecordPath_DerivesDayFilePath(t *testing.T) {
	tests := []struct {
		name string
		team string
		conv string
		ts   string
		want string
	}{
		{"SpecScenario", "T06DDJ2UH2M", "C06ABC123", "1775347200.000100",
			"raw/T06DDJ2UH2M/C06ABC123/2026/04/05.jsonl"},
		{"FixtureTimestamp", fixtureTeamID, fixtureConversationID, fixtureParentTS,
			"raw/T06DDJ2UH2M/C06DDJ2UH2M/2024/04/05.jsonl"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := RecordPath(pathFixture(tt.team, tt.conv, tt.ts))
			if err != nil {
				t.Fatalf("RecordPath: %v", err)
			}
			if got != tt.want {
				t.Errorf("RecordPath = %q, want %q", got, tt.want)
			}
		})
	}

	t.Run("EditFilesUnderOriginalDay", func(t *testing.T) {
		record := pathFixture(fixtureTeamID, fixtureConversationID, "1775347200.000100")
		// Collected the day of the edit — December — yet the path must stay
		// on the message's own April day.
		record.CollectedAt = "2026-12-03T11:00:00Z"
		got, err := RecordPath(record)
		if err != nil {
			t.Fatalf("RecordPath: %v", err)
		}
		want := "raw/T06DDJ2UH2M/C06DDJ2UH2M/2026/04/05.jsonl"
		if got != want {
			t.Errorf("edit path = %q, want %q (bucketing must use ts, not collected_at)", got, want)
		}
	})

	t.Run("ThreadReplyFilesUnderOwnDay", func(t *testing.T) {
		parent := pathFixture(fixtureTeamID, fixtureConversationID, "1775347200.000100")
		reply := pathFixture(fixtureTeamID, fixtureConversationID, "1775520000.000100")
		reply.ThreadTS = ptr("1775347200.000100")

		parentPath, err := RecordPath(parent)
		if err != nil {
			t.Fatalf("RecordPath(parent): %v", err)
		}
		replyPath, err := RecordPath(reply)
		if err != nil {
			t.Fatalf("RecordPath(reply): %v", err)
		}
		// 1775347200 is 2026-04-05; 1775520000 is 2026-04-07.
		if want := "raw/T06DDJ2UH2M/C06DDJ2UH2M/2026/04/05.jsonl"; parentPath != want {
			t.Errorf("parent path = %q, want %q", parentPath, want)
		}
		if want := "raw/T06DDJ2UH2M/C06DDJ2UH2M/2026/04/07.jsonl"; replyPath != want {
			t.Errorf("reply path = %q, want %q (a reply files under its own day, not the parent's)", replyPath, want)
		}
	})
}

// TestRecordPath_RejectsUnsafeIdentifiers pins the identity rule
// ^[A-Z0-9]+$ as the path-traversal bar: every team_id and conversation_id
// a hostile record could carry — lowercase, separators, "..", unicode,
// emptiness — must be rejected with an error wrapping ErrInvalidID and no
// path at all, so ingest callers can distinguish a rejected identifier with
// errors.Is and never learn what path it would have produced.
func TestRecordPath_RejectsUnsafeIdentifiers(t *testing.T) {
	tests := []struct {
		name string
		team string
		conv string
	}{
		{"LowercaseTeamID", "t06ddj2uh2m", fixtureConversationID},
		{"LowercaseConversationID", fixtureTeamID, "c06ddj2uh2m"},
		{"EmptyTeamID", "", fixtureConversationID},
		{"EmptyConversationID", fixtureTeamID, ""},
		{"TraversalTeamID", "../../etc", fixtureConversationID},
		{"TraversalConversationID", fixtureTeamID, ".."},
		{"SlashInConversationID", fixtureTeamID, "C06/DDJ2"},
		{"DotInTeamID", "T.06", fixtureConversationID},
		{"HyphenInConversationID", fixtureTeamID, "C06-123"},
		{"SpaceInTeamID", "T 06", fixtureConversationID},
		{"BackslashInConversationID", fixtureTeamID, `C06\DDJ2`},
		{"UnicodeInConversationID", fixtureTeamID, "C06日本"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := RecordPath(pathFixture(tt.team, tt.conv, fixtureParentTS))
			if err == nil {
				t.Fatalf("RecordPath accepted unsafe identifiers (team %q, conversation %q): %q", tt.team, tt.conv, got)
			}
			if !errors.Is(err, ErrInvalidID) {
				t.Errorf("error %v does not wrap ErrInvalidID", err)
			}
			if got != "" {
				t.Errorf("RecordPath returned %q alongside its error, want no path", got)
			}
		})
	}
}

// TestRecordPath_NilRecordRejected pins the nil guard, which is a plain
// error rather than ErrInvalidID: there is no identifier to blame.
func TestRecordPath_NilRecordRejected(t *testing.T) {
	got, err := RecordPath(nil)
	if err == nil {
		t.Fatalf("RecordPath(nil) = %q, want an error", got)
	}
	if errors.Is(err, ErrInvalidID) {
		t.Errorf("error %v wraps ErrInvalidID, but no identifier was involved", err)
	}
	if !strings.Contains(err.Error(), "record is nil") {
		t.Errorf("error %q does not name the nil record", err)
	}
}

// TestRecordPath_InvalidTSReturnsDayBucketError pins that an invalid ts is
// reported with DayBucket's own error — not misattributed to the
// identifiers, which are valid here.
func TestRecordPath_InvalidTSReturnsDayBucketError(t *testing.T) {
	got, err := RecordPath(pathFixture(fixtureTeamID, fixtureConversationID, "not-a-timestamp"))
	if err == nil {
		t.Fatalf("RecordPath accepted an invalid ts: %q", got)
	}
	if errors.Is(err, ErrInvalidID) {
		t.Errorf("error %v wraps ErrInvalidID, but the identifiers are valid", err)
	}
	if !strings.Contains(err.Error(), "rawrecord: day bucket:") {
		t.Errorf("error %q does not carry the day bucket context", err)
	}
}

// TestRecordPath_PathsStayInsideRawRoot pins the security property behind
// the identity rule: every successfully derived path sits inside the raw/
// tree. The escape vectors themselves are rejected outright by
// TestRecordPath_RejectsUnsafeIdentifiers; this test holds the other half —
// that no valid derivation can start anywhere but raw/.
func TestRecordPath_PathsStayInsideRawRoot(t *testing.T) {
	tests := []struct {
		name string
		team string
		conv string
		ts   string
	}{
		{"SpecScenario", "T06DDJ2UH2M", "C06ABC123", "1775347200.000100"},
		{"SingleCharacterIDs", "T", "C", "0.000000"},
		{"FixtureTimestamp", fixtureTeamID, fixtureConversationID, fixtureParentTS},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := RecordPath(pathFixture(tt.team, tt.conv, tt.ts))
			if err != nil {
				t.Fatalf("RecordPath: %v", err)
			}
			if !strings.HasPrefix(got, "raw/") {
				t.Errorf("path %q escapes the raw/ tree", got)
			}
		})
	}
}

// TestLayout_PermissionConstants pins the layout contract's permission
// floor: day files 0600 (owner read/write only) and directories 0700, per
// constitution VI method (b) — the same values the ingest receiver applies
// without redefining them.
func TestLayout_PermissionConstants(t *testing.T) {
	if FilePerm != fs.FileMode(0o600) {
		t.Errorf("FilePerm = %#o, want 0600", FilePerm)
	}
	if DirPerm != fs.FileMode(0o700) {
		t.Errorf("DirPerm = %#o, want 0700", DirPerm)
	}
}
