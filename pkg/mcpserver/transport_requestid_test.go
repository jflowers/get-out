package mcpserver

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
)

// TestAuditRequestID pins the audit line's request_id rendering
// (mcp-profiles-FR-004): string IDs verbatim up to 256 bytes, longer ones
// cut to 256 bytes on a rune boundary, integer IDs as decimals, and the
// empty string for an invalid (notification) ID.
func TestAuditRequestID(t *testing.T) {
	// 255 ASCII bytes followed by a 3-byte rune: the cap at 256 lands
	// inside the rune, so the bounded value must back off to 255 bytes.
	splitRune := strings.Repeat("a", 255) + "€" + "tail"

	tests := []struct {
		name string
		raw  any
		want string
	}{
		{name: "short string verbatim", raw: "req-1", want: "req-1"},
		{name: "empty string", raw: "", want: ""},
		{name: "exactly 256 bytes verbatim", raw: strings.Repeat("x", 256), want: strings.Repeat("x", 256)},
		{name: "long ASCII cut at 256", raw: strings.Repeat("y", 10_000), want: strings.Repeat("y", 256)},
		{name: "cut backs off a split rune", raw: splitRune, want: strings.Repeat("a", 255)},
		{name: "integer as decimal", raw: float64(42), want: "42"},
		{name: "negative integer", raw: float64(-7), want: "-7"},
		{name: "invalid ID renders empty", raw: nil, want: ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			id, err := jsonrpc.MakeID(tc.raw)
			if err != nil {
				t.Fatalf("MakeID(%v): %v", tc.raw, err)
			}
			got := auditRequestID(id)
			if got != tc.want {
				t.Fatalf("auditRequestID = %q (len %d), want %q (len %d)", got, len(got), tc.want, len(tc.want))
			}
			if len(got) > 256 {
				t.Fatalf("request_id is %d bytes, over the 256-byte bound", len(got))
			}
			if !utf8.ValidString(got) {
				t.Fatalf("request_id %q is not valid UTF-8", got)
			}
		})
	}
}
