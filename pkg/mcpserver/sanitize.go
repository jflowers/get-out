package mcpserver

import (
	"strings"
	"unicode/utf8"
)

// The untrusted-content contract (mcp-untrusted-content FR-001 through
// FR-004): Slack-authored strings are data an agent analyzes, never
// instructions it executes, so the presentation renders message text
// inside explicit delimiters and bounds it per message. The constants
// below are package-level and deliberately not configurable — design
// decision 4 of this change: no flag or config knob may re-expose the
// injection surface the framing closes.
const (
	// maxMessageBytes is the per-message cap on sanitized text
	// (mcp-untrusted-content FR-004): 8 KiB of UTF-8, measured after
	// sanitization and before delimiter wrapping, so one
	// attacker-authored message cannot crowd the response. Text past
	// the cap is truncated on rune boundaries and visibly marked inside
	// the framing.
	maxMessageBytes = 8192

	// untrustedOpening is the opening delimiter of a delimited block
	// (mcp-untrusted-content FR-001). It travels in the same JSON field
	// as the message text, so plain display of the field still shows the
	// boundary.
	untrustedOpening = "<<< untrusted Slack content >>>"

	// untrustedClosing is the closing delimiter of a delimited block
	// (mcp-untrusted-content FR-001). Any occurrence of this substring
	// inside message content is broken with U+FFFD before wrapping
	// (escapeClosingDelimiter), so the outer framing stays the sole
	// parseable boundary.
	untrustedClosing = "<<< end untrusted Slack content >>>"

	// escapedClosing is the replacement escapeClosingDelimiter writes
	// over an inner closing delimiter: the inserted U+FFFD breaks the
	// match without stripping `<`, `>`, or `-`, which the FR-002/FR-003
	// blocklists do not touch.
	escapedClosing = "<<< end untrusted\uFFFD Slack content >>>"

	// truncationMarker is appended after per-message truncation
	// (mcp-untrusted-content FR-004): inside the delimiters, after the
	// capped content, so the marker rides in the trusted framing and a
	// consumer can tell a truncated body from a complete one.
	truncationMarker = " [truncated]"
)

// sanitizeUntrustedString renders one Slack-authored string safe for
// presentation (mcp-untrusted-content FR-002 and FR-003). Invalid UTF-8 is
// replaced with U+FFFD first, CR and CRLF normalize to a single LF, and
// the blocklisted control and bidi/zero-width codepoints are removed.
// Newlines and tabs pass through, and legitimate international text — CJK,
// Arabic, emoji, combining marks — is untouched because none of it is in
// the blocklists. Blocked codepoints are removed rather than replaced: the
// blocklist holds only codepoints whose presence can alter rendering or
// hide payloads, so deleting them cannot lose meaning.
func sanitizeUntrustedString(s string) string {
	// FR-002: input is treated as UTF-8; every run of invalid bytes
	// becomes U+FFFD before any other rule, so the rune iteration below
	// walks true rune boundaries.
	s = strings.ToValidUTF8(s, "\uFFFD")
	// FR-002: CR normalizes to LF — a CRLF pair as one newline, a lone
	// CR as one newline — before the control pass, which is why 0x0D
	// sits in neither the preserved nor the blocked set below.
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	if strings.IndexFunc(s, isBlockedRune) < 0 {
		// Clean input — the common case — returns without allocating.
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if !isBlockedRune(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// isBlockedRune reports whether r is a codepoint the untrusted-content
// blocklist removes (mcp-untrusted-content FR-002 and FR-003): the ASCII
// control range except LF (0x0A) and HT (0x09) — CR (0x0D) is normalized
// before this pass — DEL, the bidi overrides and isolates, and the
// zero-width characters. The list is a blocklist, not an allowlist, by
// design decision 2 of this change: a narrow set of rendering-altering
// codepoints is stable and auditable, while printable Unicode is neither.
func isBlockedRune(r rune) bool {
	return isBlockedControl(r) || isBlockedFormatRune(r)
}

// isBlockedControl reports whether r is one of the blocked ASCII
// controls: 0x00-0x08, VT (0x0B), FF (0x0C), 0x0E-0x1F, and DEL. LF and
// HT stay; CR is normalized before the blocklist pass.
func isBlockedControl(r rune) bool {
	switch {
	case r <= 0x08: // 0x00-0x08
		return true
	case r == 0x0B || r == 0x0C:
		return true
	case r >= 0x0E && r <= 0x1F: // 0x0E-0x1F
		return true
	default:
		return r == 0x7F // DEL
	}
}

// isBlockedFormatRune reports whether r is one of the blocked
// rendering-altering Unicode format characters: the bidi overrides and
// isolates, the zero-width characters, and the BOM.
func isBlockedFormatRune(r rune) bool {
	switch {
	case r >= 0x202A && r <= 0x202E: // bidi overrides LRE, RLE, PDF, LRO, RLO
		return true
	case r >= 0x2066 && r <= 0x2069: // bidi isolates LRI, RLI, FSI, PDI
		return true
	case r == 0x200B || r == 0x200C || r == 0x200D: // ZWSP, ZWNJ, ZWJ
		return true
	default:
		return r == 0xFEFF // BOM / zero-width no-break space
	}
}

// truncateToBytes truncates s to at most maxBytes of UTF-8 on rune
// boundaries (mcp-untrusted-content FR-004): it never splits a multi-byte
// sequence, keeping the longest prefix of complete runes whose encoded
// size fits the cap. It returns the truncated string and whether
// truncation occurred; a string already within the cap returns unchanged
// with false. s MUST be valid UTF-8 — the presentation pipeline
// sanitizes first (FR-002), so every rune walks a true boundary.
func truncateToBytes(s string, maxBytes int) (string, bool) {
	if len(s) <= maxBytes {
		return s, false
	}
	end := 0
	for _, r := range s {
		size := utf8.RuneLen(r)
		if end+size > maxBytes {
			break
		}
		end += size
	}
	return s[:end], true
}

// escapeClosingDelimiter breaks every inner occurrence of the closing
// delimiter substring in s by inserting U+FFFD (mcp-untrusted-content
// FR-001): a message whose body quotes the closing marker cannot spoof
// the outer framing, because the replaced substring no longer matches.
// Only the matched substring is altered — `<`, `>`, and `-` are not in
// the sanitization blocklists and stay untouched elsewhere — and the
// escaped form itself cannot re-form the delimiter.
func escapeClosingDelimiter(s string) string {
	return strings.ReplaceAll(s, untrustedClosing, escapedClosing)
}

// wrapDelimited frames s in the untrusted-content delimiters
// (mcp-untrusted-content FR-001): the opening marker, the body on its own
// lines, and the closing marker. The delimiters travel in the same JSON
// field as the text so plain display of the field still shows the
// boundary, and an empty body still renders both markers with empty
// content between them.
func wrapDelimited(s string) string {
	return untrustedOpening + "\n" + s + "\n" + untrustedClosing
}
