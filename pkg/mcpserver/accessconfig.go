package mcpserver

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"slices"
	"unicode/utf8"
)

// conversationsKey is the single JSON key the access-config file carries;
// its value is the array of conversation IDs the server's View allowlist
// gates reads on (design decision 6).
const conversationsKey = "conversations"

// conversationIDCharset is the conversation-ID vocabulary every
// access-config entry must match: rawrecord-safe uppercase alphanumerics.
// It is declared byte-for-byte from pkg/store's unexported idCharset — the
// same ^[A-Z0-9]+$ its write path, View allowlist, and read filters
// enforce (store-access FR-003) — because the store keeps that declaration
// unexported and this change adds no export to pkg/store. The two must not
// diverge: an entry the store could not gate on must not be loadable here,
// so if the store's charset ever changes this constant changes with it.
const conversationIDCharset = `^[A-Z0-9]+$`

// conversationIDPattern is the compiled form of conversationIDCharset. A
// compiled regexp is safe for concurrent use and is never mutated here
// (CS-007), mirroring pkg/store's own idPattern declaration.
var conversationIDPattern = regexp.MustCompile(conversationIDCharset)

// ErrNoAccessConfigPath is the sentinel LoadAccessConfig returns when its
// path argument is empty. An unset ServerConfig.MCPAccessConfig is not the
// loader's concern: the caller resolves the "no file configured" case —
// which composes into the serve command's precedence chain, --allowlist
// flag over access-config file over an empty fail-closed allowlist —
// before calling, and the loader refuses to guess what an empty path
// means so a caller that forgets the check fails loudly here instead of
// silently serving an unintended allowlist.
var ErrNoAccessConfigPath = errors.New("no MCP access config path configured")

// LoadAccessConfig reads the MCP access-config file at path and returns
// the conversation-ID allowlist it declares (mcp-server FR-003, design
// decision 6). The file is a UTF-8 JSON object carrying a single
// "conversations" array:
//
//	{"conversations": ["C06ABC123", "D06XYZ789"]}
//
// Every entry MUST match the rawrecord-safe conversation-ID charset
// ^[A-Z0-9]+$ — the same vocabulary pkg/store's write path and View
// allowlist enforce — and a malformed entry fails with an error naming
// the entry, its index, and the file it came from, before any allowlist
// reaches a View or a query. An explicitly empty array is valid and means
// a fail-closed allowlist: LoadAccessConfig returns the empty list with a
// nil error, the server starts, and every content tool succeeds with zero
// rows.
//
// The decode is deliberately strict, because a silently ignored typo in
// an access-control file is worse than a failed startup: a document that
// is not valid UTF-8, that is not a single JSON object, that carries
// unknown fields beside "conversations", whose "conversations" key is
// missing or null, or that carries data after the object all fail with
// errors naming the path — as do a configured-but-missing and an
// unreadable file. The returned slice preserves the file's entry order
// and any duplicate entries verbatim: pkg/store's View binds an allowlist
// as an IN predicate in which duplicates are inert, so rewriting the
// operator's file here would only hide its actual content.
//
// LoadAccessConfig is a pure file-to-allowlist function. Precedence
// between the --allowlist flag, this file, and the unset case is composed
// by the serve command, not here, and an empty path — an unset
// ServerConfig.MCPAccessConfig means "no file configured" and is resolved
// by the caller before calling — returns ErrNoAccessConfigPath rather
// than a guess.
func LoadAccessConfig(path string) ([]string, error) {
	if path == "" {
		return nil, ErrNoAccessConfigPath
	}

	data, err := os.ReadFile(path)
	if err != nil {
		// A configured-but-missing file fails naming the path rather than
		// falling back to an allowlist the operator never declared
		// (FR-003); the distinct not-found text mirrors the
		// absent-database startup error.
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("read MCP access config %q: not found: %w", path, err)
		}
		return nil, fmt.Errorf("read MCP access config %q: %w", path, err)
	}
	if !utf8.Valid(data) {
		return nil, fmt.Errorf("parse MCP access config %q: not valid UTF-8", path)
	}
	return parseAccessConfig(path, data)
}

// parseAccessConfig decodes already-read, valid-UTF-8 access-config bytes
// into the allowlist. It is pure — LoadAccessConfig owns all filesystem
// I/O — and every malformed shape fails with an error naming path. The
// strictness decisions beyond the raw JSON grammar (unknown fields
// rejected, the conversations key required, null rejected) keep a
// misconfigured access-control file loud at startup instead of silently
// fail-closed: the empty allowlist must be declared as [], never implied
// by a typo.
func parseAccessConfig(path string, data []byte) ([]string, error) {
	// Decoding into a raw object map rather than straight into a typed
	// struct: json.Unmarshal over the whole document rejects trailing
	// data after the value, and the map carries every top-level key so
	// unknown fields can be rejected by name instead of silently ignored.
	var object map[string]json.RawMessage
	if err := json.Unmarshal(data, &object); err != nil {
		return nil, fmt.Errorf("parse MCP access config %q: %w", path, err)
	}

	var unknown []string
	for key := range object {
		if key != conversationsKey {
			unknown = append(unknown, key)
		}
	}
	if len(unknown) > 0 {
		// Sorted for a deterministic message across map iteration order.
		slices.Sort(unknown)
		return nil, fmt.Errorf("parse MCP access config %q: unknown field(s) %q (the file must carry only a %q array)", path, unknown, conversationsKey)
	}

	raw, ok := object[conversationsKey]
	if !ok {
		return nil, fmt.Errorf("parse MCP access config %q: missing %q array (write {\"conversations\": []} for a fail-closed empty allowlist)", path, conversationsKey)
	}

	// Decoding through a pointer distinguishes JSON null — which unmarshal
	// renders as a nil pointer — from the declared empty array, so
	// {"conversations": null} cannot masquerade as the fail-closed
	// declaration.
	var conversations *[]string
	if err := json.Unmarshal(raw, &conversations); err != nil {
		return nil, fmt.Errorf("parse MCP access config %q: %w", path, err)
	}
	if conversations == nil {
		return nil, fmt.Errorf("parse MCP access config %q: %q is null, not an array (write {\"conversations\": []} for a fail-closed empty allowlist)", path, conversationsKey)
	}

	if err := validateConversationIDs(path, *conversations); err != nil {
		return nil, err
	}
	return *conversations, nil
}

// validateConversationIDs checks every entry against the rawrecord-safe
// charset, mirroring the View-construction rule the store enforces on its
// own allowlists (store-access FR-003): a malformed entry fails with an
// error naming the entry, its index, and the file it came from.
func validateConversationIDs(path string, ids []string) error {
	for i, id := range ids {
		if !conversationIDPattern.MatchString(id) {
			return fmt.Errorf("parse MCP access config %q: conversations entry %d %q does not match %s", path, i, id, conversationIDCharset)
		}
	}
	return nil
}
