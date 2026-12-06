package mcpserver

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/jflowers/get-out/pkg/store"
)

// This file is the untrusted-content sanitization test surface of
// openspec/changes/treat-slack-content-as-untrusted-in-mcp tasks 1.1
// through 1.3: every blocked codepoint class, invalid-UTF-8 replacement,
// CR/CRLF normalization, international-text preservation, rune-boundary
// truncation, delimiter-substring escaping, and the wiring of the whole
// pipeline through Presenter.PresentMessage.

// untrustedBody returns the content between the untrusted-content
// delimiters, failing the test when the framing is not the exact shape
// wrapDelimited produces — opening marker, body on its own lines, closing
// marker.
func untrustedBody(t *testing.T, s string) string {
	t.Helper()
	const prefix = "<<< untrusted Slack content >>>\n"
	const suffix = "\n<<< end untrusted Slack content >>>"
	if !strings.HasPrefix(s, prefix) {
		t.Fatalf("text %q does not open with the untrusted delimiter", s)
	}
	if !strings.HasSuffix(s, suffix) {
		t.Fatalf("text %q does not close with the untrusted delimiter", s)
	}
	return s[len(prefix) : len(s)-len(suffix)]
}

// untrustedFramed renders the exact presented form of body — the opening
// delimiter, the body on its own line, the closing delimiter — pinned
// literally so a drifted delimiter fails the contract tests that assert
// exact text values rather than silently passing.
func untrustedFramed(body string) string {
	return "<<< untrusted Slack content >>>\n" + body + "\n<<< end untrusted Slack content >>>"
}

// untrustedFramedJSON renders the JSON string literal — quotes included —
// of untrustedFramed(body), for the stable-JSON shape tests that assert
// the exact wire form of the text field: encoding/json HTML-escapes the
// delimiter angle brackets as \u003c/\u003e and escapes the framing
// newlines, so the delimiters travel escaped inside the text field.
func untrustedFramedJSON(t *testing.T, body string) string {
	t.Helper()
	blob, err := json.Marshal(untrustedFramed(body))
	if err != nil {
		t.Fatalf("marshal framed body: %v", err)
	}
	return string(blob)
}

// TestSanitizeUntrustedString_BlockedCodepointsRemoved covers
// mcp-untrusted-content FR-002 and FR-003: every codepoint in the
// blocklists — the ASCII control ranges, DEL, the bidi overrides and
// isolates, and the zero-width characters — is removed, with the range
// edges pinned so a widened or narrowed blocklist fails the test.
func TestSanitizeUntrustedString_BlockedCodepointsRemoved(t *testing.T) {
	blocked := []rune{
		0x00, 0x01, 0x08, // 0x00-0x08 edges
		0x0B, 0x0C, // VT, FF
		0x0E, 0x0F, 0x1F, // 0x0E-0x1F edges
		0x7F,                                   // DEL
		0x202A, 0x202B, 0x202C, 0x202D, 0x202E, // bidi overrides
		0x2066, 0x2067, 0x2068, 0x2069, // bidi isolates
		0x200B, 0x200C, 0x200D, // ZWSP, ZWNJ, ZWJ
		0xFEFF, // BOM / zero-width no-break space
	}
	for _, r := range blocked {
		in := "a" + string(r) + "b"
		if got := sanitizeUntrustedString(in); got != "ab" {
			t.Errorf("sanitizeUntrustedString(%q) = %q, want \"ab\" (blocked U+%04X removed)", in, got, r)
		}
	}
}

// TestSanitizeUntrustedString_PreservedCodepoints covers
// mcp-untrusted-content FR-002 and FR-003: newline and horizontal tab
// survive the control pass, and legitimate international text — CJK,
// Arabic, emoji, combining marks — passes through unchanged because none
// of it is in the blocklists.
func TestSanitizeUntrustedString_PreservedCodepoints(t *testing.T) {
	cases := []struct {
		name string
		in   string
	}{
		{"newline preserved", "line1\nline2"},
		{"tab preserved", "a\tb\tc"},
		{"printable ASCII preserved", "hello world 123 !@#"},
		{"CJK preserved", "你好，世界"},
		{"Arabic preserved", "مرحبا بالعالم"},
		{"emoji preserved", "👍 🎉"},
		{"combining mark preserved", "e\u0301"},
		{"replacement character preserved", "already\uFFFDclean"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := sanitizeUntrustedString(tc.in); got != tc.in {
				t.Errorf("sanitizeUntrustedString(%q) = %q, want the input unchanged", tc.in, got)
			}
		})
	}
}

// TestSanitizeUntrustedString_InvalidUTF8Replaced covers
// mcp-untrusted-content FR-002: each run of invalid UTF-8 bytes becomes
// U+FFFD before any other rule, and the output is always valid UTF-8.
// Valid multibyte sequences are untouched.
func TestSanitizeUntrustedString_InvalidUTF8Replaced(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"lone invalid byte", "a\xffb", "a\uFFFDb"},
		{"adjacent invalid bytes are one run", "\xff\xfe", "\uFFFD"},
		{"truncated multibyte sequence", "ok\xe2\x82", "ok\uFFFD"},
		{"valid multibyte untouched", "héllo", "héllo"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := sanitizeUntrustedString(tc.in)
			if got != tc.want {
				t.Errorf("sanitizeUntrustedString(%q) = %q, want %q", tc.in, got, tc.want)
			}
			if !utf8.ValidString(got) {
				t.Errorf("sanitizeUntrustedString(%q) = %q is not valid UTF-8", tc.in, got)
			}
		})
	}
}

// TestSanitizeUntrustedString_CRLFNormalized covers
// mcp-untrusted-content FR-002: a CRLF pair becomes a single newline, a
// lone CR becomes a newline, and a plain LF is untouched.
func TestSanitizeUntrustedString_CRLFNormalized(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"mixed CR and CRLF", "a\r\nb\rc", "a\nb\nc"},
		{"CRLF becomes one LF", "a\r\nb", "a\nb"},
		{"consecutive CRLF pairs", "a\r\n\r\nb", "a\n\nb"},
		{"lone CR becomes LF", "a\rb", "a\nb"},
		{"LF untouched", "a\nb", "a\nb"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := sanitizeUntrustedString(tc.in); got != tc.want {
				t.Errorf("sanitizeUntrustedString(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

// TestTruncateToBytes_RuneBoundaries covers mcp-untrusted-content FR-004:
// the cap is bytes, a string within it returns unchanged and unmarked, and
// truncation never splits a multi-byte UTF-8 sequence — including the
// spec's boundary case of 8,190 ASCII bytes followed by a 4-byte emoji
// under the 8,192-byte cap.
func TestTruncateToBytes_RuneBoundaries(t *testing.T) {
	t.Run("within limit returns unchanged", func(t *testing.T) {
		got, truncated := truncateToBytes("hello", 10)
		if got != "hello" || truncated {
			t.Errorf("truncateToBytes(\"hello\", 10) = (%q, %t), want (\"hello\", false)", got, truncated)
		}
	})
	t.Run("exactly at limit returns unchanged", func(t *testing.T) {
		got, truncated := truncateToBytes(strings.Repeat("x", 8), 8)
		if got != strings.Repeat("x", 8) || truncated {
			t.Errorf("truncateToBytes at the limit = (%q, %t), want (input, false)", got, truncated)
		}
	})
	t.Run("over limit truncates to the byte count", func(t *testing.T) {
		got, truncated := truncateToBytes("abcdefghij", 8)
		if got != "abcdefgh" || !truncated {
			t.Errorf("truncateToBytes(\"abcdefghij\", 8) = (%q, %t), want (\"abcdefgh\", true)", got, truncated)
		}
	})
	t.Run("never splits a multibyte rune", func(t *testing.T) {
		got, truncated := truncateToBytes("日本語日本語", 8) // 6 runes x 3 bytes
		if got != "日本" || !truncated {
			t.Errorf("truncateToBytes(CJK, 8) = (%q, %t), want (\"日本\", true)", got, truncated)
		}
	})
	t.Run("cap below one rune truncates to empty", func(t *testing.T) {
		got, truncated := truncateToBytes("日", 2)
		if got != "" || !truncated {
			t.Errorf("truncateToBytes(\"日\", 2) = (%q, %t), want (\"\", true)", got, truncated)
		}
	})
	t.Run("emoji at the FR-004 boundary is dropped whole", func(t *testing.T) {
		in := strings.Repeat("a", 8190) + "\U0001F600" // 8194 bytes
		got, truncated := truncateToBytes(in, maxMessageBytes)
		if want := strings.Repeat("a", 8190); got != want || !truncated {
			t.Errorf("truncateToBytes(8190 ASCII + emoji, %d) = (%d bytes, %t), want (%d ASCII bytes, true)",
				maxMessageBytes, len(got), truncated, len(want))
		}
		if !utf8.ValidString(got) {
			t.Error("truncated output is not valid UTF-8")
		}
	})
	t.Run("emoji fitting exactly is kept whole", func(t *testing.T) {
		in := strings.Repeat("a", 8188) + "\U0001F600" // 8192 bytes exactly
		got, truncated := truncateToBytes(in, maxMessageBytes)
		if got != in || truncated {
			t.Errorf("truncateToBytes(8188 ASCII + emoji, %d) = (%d bytes, %t), want the input and false",
				maxMessageBytes, len(got), truncated)
		}
	})
	t.Run("empty string is never truncated", func(t *testing.T) {
		got, truncated := truncateToBytes("", 0)
		if got != "" || truncated {
			t.Errorf("truncateToBytes(\"\", 0) = (%q, %t), want (\"\", false)", got, truncated)
		}
	})
	t.Run("zero cap on nonempty input truncates to empty", func(t *testing.T) {
		got, truncated := truncateToBytes("abc", 0)
		if got != "" || !truncated {
			t.Errorf("truncateToBytes(\"abc\", 0) = (%q, %t), want (\"\", true)", got, truncated)
		}
	})
}

// TestMaxMessageBytes_IsLiteral8192 pins mcp-untrusted-content FR-004's
// numeric contract as a literal: the per-message cap is 8,192 bytes of
// UTF-8, fixed by the spec and configurable only by code change. The
// truncation tests above exercise the cap through the constant; this test
// fails when a refactor silently changes the number the spec names,
// before any truncation test quietly re-baselines against the new value
// instead of failing.
func TestMaxMessageBytes_IsLiteral8192(t *testing.T) {
	if maxMessageBytes != 8192 {
		t.Fatalf("maxMessageBytes = %d, want the literal 8192 (mcp-untrusted-content FR-004: 8 KiB per message, configurable only by code change)", maxMessageBytes)
	}
}

// TestEscapeClosingDelimiter_BreaksInnerClosing covers
// mcp-untrusted-content FR-001's collision rule: every inner occurrence of
// the closing delimiter substring is broken with an inserted U+FFFD, the
// text around it is untouched, and the escaped output contains no
// unescaped closing delimiter at all.
func TestEscapeClosingDelimiter_BreaksInnerClosing(t *testing.T) {
	t.Run("inner closing delimiter broken with U+FFFD", func(t *testing.T) {
		in := "x" + untrustedClosing + "y"
		want := "x<<< end untrusted\uFFFD Slack content >>>y"
		if got := escapeClosingDelimiter(in); got != want {
			t.Errorf("escapeClosingDelimiter(%q) = %q, want %q", in, got, want)
		}
	})
	t.Run("every occurrence is replaced", func(t *testing.T) {
		in := untrustedClosing + " mid " + untrustedClosing
		got := escapeClosingDelimiter(in)
		if n := strings.Count(got, escapedClosing); n != 2 {
			t.Errorf("escaped %d occurrences, want 2 (got %q)", n, got)
		}
	})
	t.Run("text without the delimiter is unchanged", func(t *testing.T) {
		in := "plain message text"
		if got := escapeClosingDelimiter(in); got != in {
			t.Errorf("escapeClosingDelimiter(%q) = %q, want the input unchanged", in, got)
		}
	})
	t.Run("opening delimiter substring is untouched", func(t *testing.T) {
		if got := escapeClosingDelimiter(untrustedOpening); got != untrustedOpening {
			t.Errorf("escapeClosingDelimiter(opening) = %q, want the opening delimiter untouched", got)
		}
	})
	t.Run("escaped output carries no closing delimiter", func(t *testing.T) {
		got := escapeClosingDelimiter("a" + untrustedClosing + "b" + untrustedClosing + "c")
		if strings.Contains(got, untrustedClosing) {
			t.Errorf("escaped output %q still contains the closing delimiter", got)
		}
	})
}

// TestWrapDelimited_FramesBody covers mcp-untrusted-content FR-001: the
// exact delimiter pair, the body on its own lines, and delimiting that
// does not depend on content — an empty body still renders both markers
// with empty content between them.
func TestWrapDelimited_FramesBody(t *testing.T) {
	t.Run("body framed on its own lines", func(t *testing.T) {
		got := wrapDelimited("hello")
		want := "<<< untrusted Slack content >>>\nhello\n<<< end untrusted Slack content >>>"
		if got != want {
			t.Errorf("wrapDelimited(\"hello\") = %q, want %q", got, want)
		}
	})
	t.Run("empty body still delimited", func(t *testing.T) {
		got := wrapDelimited("")
		want := "<<< untrusted Slack content >>>\n\n<<< end untrusted Slack content >>>"
		if got != want {
			t.Errorf("wrapDelimited(\"\") = %q, want %q", got, want)
		}
	})
}

// TestFormatUntrustedText_PipelineOrder covers mcp-untrusted-content
// FR-001's pipeline end to end through the one helper PresentMessage
// renders text with: sanitize, then truncate with the marker inside the
// framing, then escape inner closing delimiters, then wrap — so control
// characters never reach the framing, the marker rides inside it, and the
// outer delimiters stay the sole parseable boundary.
func TestFormatUntrustedText_PipelineOrder(t *testing.T) {
	t.Run("clean text wrapped unchanged", func(t *testing.T) {
		got := formatUntrustedText("hello world")
		want := "<<< untrusted Slack content >>>\nhello world\n<<< end untrusted Slack content >>>"
		if got != want {
			t.Errorf("formatUntrustedText(\"hello world\") = %q, want %q", got, want)
		}
	})
	t.Run("sanitized before wrapping", func(t *testing.T) {
		got := formatUntrustedText("hello\x01 world\u202E")
		if body := untrustedBody(t, got); body != "hello world" {
			t.Errorf("body = %q, want \"hello world\" with control and bidi removed", body)
		}
	})
	t.Run("oversized text truncated with marker inside the delimiters", func(t *testing.T) {
		got := formatUntrustedText(strings.Repeat("a", 20000))
		body := untrustedBody(t, got)
		want := strings.Repeat("a", maxMessageBytes) + truncationMarker
		if body != want {
			t.Errorf("body = %d bytes, want %d content bytes plus the truncation marker", len(body), maxMessageBytes)
		}
		if n := strings.Count(got, truncationMarker); n != 1 {
			t.Errorf("truncation marker appears %d times, want exactly 1", n)
		}
	})
	t.Run("truncation respects rune boundaries", func(t *testing.T) {
		got := formatUntrustedText(strings.Repeat("a", 8190) + "\U0001F600")
		body := untrustedBody(t, got)
		want := strings.Repeat("a", 8190) + truncationMarker
		if body != want {
			t.Errorf("body = %d bytes, want the 8190 whole ASCII bytes and the marker (emoji dropped unsplit)", len(body))
		}
		if !utf8.ValidString(got) {
			t.Error("formatted output is not valid UTF-8")
		}
	})
	t.Run("within-cap text carries no marker", func(t *testing.T) {
		got := formatUntrustedText(strings.Repeat("a", 100))
		if body := untrustedBody(t, got); body != strings.Repeat("a", 100) {
			t.Errorf("body = %q, want the 100 bytes untouched with no marker", body)
		}
	})
	t.Run("inner closing delimiter escaped and outer framing sole boundary", func(t *testing.T) {
		got := formatUntrustedText("x" + untrustedClosing + "y")
		// Exactly one unescaped closing delimiter — the outer one — so a
		// consumer parsing to the first close reads the whole body.
		if n := strings.Count(got, untrustedClosing); n != 1 {
			t.Errorf("unescaped closing delimiter appears %d times, want exactly the outer 1 (got %q)", n, got)
		}
		if !strings.HasSuffix(got, "\n"+untrustedClosing) {
			t.Errorf("output %q does not end with the outer closing delimiter", got)
		}
		if !strings.Contains(got, "x"+escapedClosing+"y") {
			t.Errorf("output %q does not carry the escaped inner delimiter", got)
		}
	})
	t.Run("empty text delimited", func(t *testing.T) {
		got := formatUntrustedText("")
		want := "<<< untrusted Slack content >>>\n\n<<< end untrusted Slack content >>>"
		if got != want {
			t.Errorf("formatUntrustedText(\"\") = %q, want %q", got, want)
		}
	})
	t.Run("redaction placeholder text is delimited like any other", func(t *testing.T) {
		got := formatUntrustedText("[redacted: confidential]")
		want := "<<< untrusted Slack content >>>\n[redacted: confidential]\n<<< end untrusted Slack content >>>"
		if got != want {
			t.Errorf("formatUntrustedText(placeholder) = %q, want %q", got, want)
		}
	})
}

// TestPresenter_PresentMessage_UntrustedPipeline covers task 1.3's
// wiring: PresentMessage renders text through formatUntrustedText —
// empty and redacted-placeholder text delimited identically — sanitizes
// the author display name without delimiting it, degrades a name the
// blocklist empties to the raw ID, and PresentContextItem carries the
// same delimited text through its delegation.
func TestPresenter_PresentMessage_UntrustedPipeline(t *testing.T) {
	p, err := NewPresenter("")
	if err != nil {
		t.Fatalf("NewPresenter(\"\") error = %v, want nil", err)
	}
	uid := "U9UNTRUS"
	message := func(text string) store.Message {
		return store.Message{
			ConversationID: "C9UNTRUS",
			TS:             "1796374800.000001",
			UserID:         &uid,
			Text:           &text,
		}
	}

	t.Run("text sanitized and delimited", func(t *testing.T) {
		presented := p.PresentMessage(message("hello\x01 world\u202E"), map[string]string{uid: "ada"})
		want := "<<< untrusted Slack content >>>\nhello world\n<<< end untrusted Slack content >>>"
		if presented.Text != want {
			t.Errorf("Text = %q, want %q", presented.Text, want)
		}
	})
	t.Run("nil text presents delimited empty content", func(t *testing.T) {
		m := store.Message{ConversationID: "C9UNTRUS", TS: "1796374800.000002", UserID: &uid}
		presented := p.PresentMessage(m, map[string]string{uid: "ada"})
		want := "<<< untrusted Slack content >>>\n\n<<< end untrusted Slack content >>>"
		if presented.Text != want {
			t.Errorf("Text = %q, want %q", presented.Text, want)
		}
	})
	t.Run("redacted placeholder delimited identically with state intact", func(t *testing.T) {
		m := message("[redacted: confidential]")
		m.Redacted = true
		m.RedactionCategories = []string{"hr", "legal"}
		presented := p.PresentMessage(m, map[string]string{uid: "ada"})
		want := "<<< untrusted Slack content >>>\n[redacted: confidential]\n<<< end untrusted Slack content >>>"
		if presented.Text != want {
			t.Errorf("Text = %q, want %q", presented.Text, want)
		}
		if !presented.Redacted || len(presented.RedactionCategories) != 2 {
			t.Errorf("redaction state = (%t, %v), want (true, [hr legal])", presented.Redacted, presented.RedactionCategories)
		}
	})
	t.Run("placeholder carrying a bidi override is sanitized inside the delimiters", func(t *testing.T) {
		presented := p.PresentMessage(message("[redacted: confi\u202Edential]"), map[string]string{uid: "ada"})
		want := "<<< untrusted Slack content >>>\n[redacted: confidential]\n<<< end untrusted Slack content >>>"
		if presented.Text != want {
			t.Errorf("Text = %q, want %q", presented.Text, want)
		}
	})
	t.Run("oversized message truncated through the presenter", func(t *testing.T) {
		presented := p.PresentMessage(message(strings.Repeat("a", 20000)), map[string]string{uid: "ada"})
		body := untrustedBody(t, presented.Text)
		want := strings.Repeat("a", maxMessageBytes) + truncationMarker
		if body != want {
			t.Errorf("body = %d bytes, want %d capped bytes plus the marker inside the delimiters", len(body), maxMessageBytes)
		}
	})
	t.Run("display name sanitized but not delimited", func(t *testing.T) {
		presented := p.PresentMessage(message("hi"), map[string]string{uid: "ad\u200Ba"})
		if presented.Author.DisplayName != "ada" {
			t.Errorf("DisplayName = %q, want \"ada\" with the zero-width character removed", presented.Author.DisplayName)
		}
		if strings.Contains(presented.Author.DisplayName, "<<<") {
			t.Errorf("DisplayName = %q, want no delimiters on identity fields", presented.Author.DisplayName)
		}
	})
	t.Run("display name emptied by sanitization degrades to the raw ID", func(t *testing.T) {
		presented := p.PresentMessage(message("hi"), map[string]string{uid: "\u200B\u202E"})
		if presented.Author.DisplayName != uid {
			t.Errorf("DisplayName = %q, want the raw ID %q", presented.Author.DisplayName, uid)
		}
	})
	t.Run("delimiter collision leaves one parseable closing boundary", func(t *testing.T) {
		presented := p.PresentMessage(message("x"+untrustedClosing+"y"), map[string]string{uid: "ada"})
		if n := strings.Count(presented.Text, untrustedClosing); n != 1 {
			t.Errorf("unescaped closing delimiter appears %d times, want exactly the outer 1", n)
		}
	})
	t.Run("PresentContextItem carries the delimited text through delegation", func(t *testing.T) {
		item := store.DayContextItem{
			Message:    message("hotel\x0Bplan"),
			ReplyCount: 3,
		}
		presented := p.PresentContextItem(item, map[string]string{uid: "ada"})
		want := "<<< untrusted Slack content >>>\nhotelplan\n<<< end untrusted Slack content >>>"
		if presented.Text != want {
			t.Errorf("Text = %q, want %q", presented.Text, want)
		}
		if presented.ReplyCount == nil || *presented.ReplyCount != 3 {
			t.Errorf("ReplyCount = %v, want 3", presented.ReplyCount)
		}
	})
}
