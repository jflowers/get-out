// Package sanitize is the single normalization authority for untrusted
// Slack-authored text (009 FR-013, spec-review iteration-2 finding 5): the
// build's embedding input and the serve path's display input run through the
// same normalization, so query and document vectors compare in one space and
// control-character noise never reaches either consumer. The package was
// extracted from pkg/mcpserver's sanitizeUntrustedString — the logic is
// unchanged — so that pkg/build can normalize embedding input without
// importing a presentation layer; the display-only framing (untrusted-content
// delimiters, the 8 KiB truncation cap) stays in pkg/mcpserver and is
// deliberately not part of embedding input (009 research §7).
//
// Slack content is data, never instructions: sanitization is one layer of the
// defense, and nothing here interprets the text it processes.
package sanitize

import (
	"strings"
)

// Version is the normalization marker a build stamps into its build-state
// sidecar (009 FR-013): a sidecar whose marker differs from this compiled-in
// version means stored vectors were produced by a different normalization,
// and the next build re-embeds everything rather than silently comparing
// vectors from two spaces. It changes only when Sanitize's observable
// behavior changes.
const Version = "sanitize-v1"

// Sanitize renders one Slack-authored string safe for consumption (009
// FR-013; mcp-untrusted-content FR-002 and FR-003 before the extraction).
// Invalid UTF-8 is replaced with U+FFFD first, CR and CRLF normalize to a
// single LF, and the blocklisted control and bidi/zero-width codepoints are
// removed. Newlines and tabs pass through, and legitimate international text
// — CJK, Arabic, emoji, combining marks — is untouched because none of it is
// in the blocklists. Blocked codepoints are removed rather than replaced: the
// blocklist holds only codepoints whose presence can alter rendering or hide
// payloads, so deleting them cannot lose meaning. The result is valid UTF-8
// in the canonical newline form both the embedding input and the display
// pipeline consume.
func Sanitize(s string) string {
	// Input is treated as UTF-8: every run of invalid bytes becomes U+FFFD
	// before any other rule, so the rune iteration below walks true rune
	// boundaries.
	s = strings.ToValidUTF8(s, "\uFFFD")
	// CR normalizes to LF — a CRLF pair as one newline, a lone CR as one
	// newline — before the control pass, which is why 0x0D sits in neither
	// the preserved nor the blocked set below.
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

// isBlockedRune reports whether r is a codepoint the blocklist removes
// (mcp-untrusted-content FR-002 and FR-003): the ASCII control range except
// LF (0x0A) and HT (0x09) — CR (0x0D) is normalized before this pass — DEL,
// the bidi overrides and isolates, and the zero-width characters. The list is
// a blocklist, not an allowlist, by design: a narrow set of
// rendering-altering codepoints is stable and auditable, while printable
// Unicode is neither.
func isBlockedRune(r rune) bool {
	switch {
	case r <= 0x08: // 0x00-0x08
		return true
	case r == 0x0B || r == 0x0C:
		return true
	case r >= 0x0E && r <= 0x1F: // 0x0E-0x1F
		return true
	case r == 0x7F: // DEL
		return true
	case r >= 0x202A && r <= 0x202E: // bidi overrides LRE, RLE, PDF, LRO, RLO
		return true
	case r >= 0x2066 && r <= 0x2069: // bidi isolates LRI, RLI, FSI, PDI
		return true
	case r == 0x200B || r == 0x200C || r == 0x200D: // ZWSP, ZWNJ, ZWJ
		return true
	case r == 0xFEFF: // BOM / zero-width no-break space
		return true
	default:
		return false
	}
}
