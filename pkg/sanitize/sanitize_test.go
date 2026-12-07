package sanitize

import (
	"testing"
	"unicode/utf8"
)

// This file is the normalization test surface of the shared pkg/sanitize
// authority (009 FR-013, task T014; moved from pkg/mcpserver's
// sanitize_test.go, which kept the display-only framing tests): every blocked
// codepoint class, invalid-UTF-8 replacement, CR/CRLF normalization, and
// international-text preservation. The version marker is pinned literally
// because the build-state sidecar contract depends on it.

// TestVersion_IsPinnedLiteral pins the normalization marker a build stamps
// into its build-state sidecar (009 FR-013): the marker changes only when
// Sanitize's observable behavior changes, and a drifted literal here fails
// the sidecar-contract tests that assert exact values.
func TestVersion_IsPinnedLiteral(t *testing.T) {
	if got, want := Version, "sanitize-v1"; got != want {
		t.Errorf("Version = %q, want %q", got, want)
	}
}

// TestSanitize_BlockedCodepointsRemoved covers mcp-untrusted-content FR-002
// and FR-003 (via 009 FR-013): every codepoint in the blocklists — the ASCII
// control ranges, DEL, the bidi overrides and isolates, and the zero-width
// characters — is removed, with the range edges pinned so a widened or
// narrowed blocklist fails the test.
func TestSanitize_BlockedCodepointsRemoved(t *testing.T) {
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
		if got := Sanitize(in); got != "ab" {
			t.Errorf("Sanitize(%q) = %q, want \"ab\" (blocked U+%04X removed)", in, got, r)
		}
	}
}

// TestSanitize_PreservedCodepoints covers mcp-untrusted-content FR-002 and
// FR-003 (via 009 FR-013): newline and horizontal tab survive the control
// pass, and legitimate international text — CJK, Arabic, emoji, combining
// marks — passes through unchanged because none of it is in the blocklists.
func TestSanitize_PreservedCodepoints(t *testing.T) {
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
			if got := Sanitize(tc.in); got != tc.in {
				t.Errorf("Sanitize(%q) = %q, want the input unchanged", tc.in, got)
			}
		})
	}
}

// TestSanitize_InvalidUTF8Replaced covers mcp-untrusted-content FR-002 (via
// 009 FR-013): each run of invalid UTF-8 bytes becomes U+FFFD before any
// other rule, and the output is always valid UTF-8. Valid multibyte
// sequences are untouched.
func TestSanitize_InvalidUTF8Replaced(t *testing.T) {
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
			got := Sanitize(tc.in)
			if got != tc.want {
				t.Errorf("Sanitize(%q) = %q, want %q", tc.in, got, tc.want)
			}
			if !utf8.ValidString(got) {
				t.Errorf("Sanitize(%q) = %q is not valid UTF-8", tc.in, got)
			}
		})
	}
}

// TestSanitize_CRLFNormalized covers mcp-untrusted-content FR-002 (via 009
// FR-013): a CRLF pair becomes a single newline, a lone CR becomes a newline,
// and a plain LF is untouched.
func TestSanitize_CRLFNormalized(t *testing.T) {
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
			if got := Sanitize(tc.in); got != tc.want {
				t.Errorf("Sanitize(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}
