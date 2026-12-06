package mcpserver

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"unicode/utf8"
)

// conversationsKey is the JSON key both file shapes use for the array of
// conversation IDs the server's View allowlist gates reads on: the legacy
// flat shape's single top-level key (#30, design decision 6) and the one
// allowed key each profile object of the profiles shape carries
// (mcp-profiles-FR-001, design decision 1).
const conversationsKey = "conversations"

// profilesKey is the top-level JSON key of the profiles shape. Its value is
// the object mapping profile names to their {"conversations": [...]}
// objects (mcp-profiles-FR-001, design decision 1).
const profilesKey = "profiles"

// LegacyProfileKey is the synthetic map key LoadAccessConfig reports the
// legacy flat shape under: a {"conversations": [...]} file parses as the
// one-entry map {LegacyProfileKey: [...]}, so the server treats a legacy
// file as a one-profile database (mcp-profiles design decision 1). The key
// is reserved — the loader rejects a profiles-shape file declaring a
// profile under this name, because that map would be indistinguishable from
// the legacy shape's return and the FR-002 precedence between the two
// shapes would be ambiguous.
const LegacyProfileKey = "__legacy__"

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

// profileNameCharset is the vocabulary every profile name must match:
// ASCII letters, digits, underscore, and hyphen — strict enough that "..",
// "/", and whitespace are impossible, so a name is safe as a JSON key, a
// filename fragment, and a log field (mcp-profiles-FR-001, design
// decision 1).
const profileNameCharset = `^[A-Za-z0-9_-]+$`

// profileNamePattern is the compiled form of profileNameCharset. A compiled
// regexp is safe for concurrent use and is never mutated here (CS-007),
// mirroring conversationIDPattern.
var profileNamePattern = regexp.MustCompile(profileNameCharset)

// profileNameMaxLength bounds a profile name at 64 characters. The charset
// is single-byte ASCII, so byte length and character length coincide
// (mcp-profiles-FR-001).
const profileNameMaxLength = 64

// The access-config file is bounded untrusted input (mcp-profiles-FR-001):
// every cap below fails startup naming the path and the exceeded limit
// rather than trusting unbounded operator-authored content.
const (
	// maxAccessConfigBytes caps the file itself at 1 MiB.
	maxAccessConfigBytes = 1 << 20
	// maxProfiles caps the profile count in one file.
	maxProfiles = 256
	// maxIDsPerProfile caps the conversation IDs one profile may declare.
	maxIDsPerProfile = 4096
	// maxTotalConversationIDs caps the conversation IDs across every
	// profile in one file.
	maxTotalConversationIDs = 65536
)

// forbiddenAccessConfigPermMask isolates the permission bits FR-001's
// owner-only rule forbids: every group and other bit — read, write, and
// execute. The access-config file is the authorization matrix and carries
// the constitution's bar for authorization-bearing plain text, so the gate
// accepts mode 0600 exactly and every stricter mode (0400, 0200, 0000): it
// bounds exposure to other principals, and a missing owner bit is the
// owner's own concern, surfacing as the ordinary open or read failure.
const forbiddenAccessConfigPermMask = fs.FileMode(0o077)

// ErrNoAccessConfigPath is the sentinel LoadAccessConfig returns when its
// path argument is empty. An unset ServerConfig.MCPAccessConfig is not the
// loader's concern: the caller resolves the "no file configured" case —
// which composes into the serve command's precedence chain, --allowlist
// flag over --profile over the access-config file over an empty
// fail-closed allowlist — before calling, and the loader refuses to guess
// what an empty path means so a caller that forgets the check fails loudly
// here instead of silently serving an unintended allowlist.
var ErrNoAccessConfigPath = errors.New("no MCP access config path configured")

// LoadAccessConfig reads the MCP access-config file at path and returns the
// profile map it declares: profile name to conversation-ID allowlist
// (mcp-profiles-FR-001, design decision 1). The file accepts exactly one of
// two shapes:
//
//	{"conversations": ["C06ABC123", "D06XYZ789"]}
//	{"profiles": {"herdr": {"conversations": ["C06SERVA"]}, ...}}
//
// The legacy flat shape parses as the one-entry map {LegacyProfileKey:
// [...]} so the server treats it as a one-profile database; a caller that
// needs to distinguish the shapes checks for the sentinel key, which is
// also the composing layer's cue to emit the deprecation warning advising
// migration to profiles. The profiles shape parses as the map keyed by
// profile name. An empty "profiles" object is valid and means no profile is
// configured; an empty "conversations" array is valid and means fail-closed
// for that profile or, in the legacy shape, for the server.
//
// Every profile name MUST match ^[A-Za-z0-9_-]+$ (1 to 64 ASCII characters),
// and every conversation ID in every profile MUST match the rawrecord-safe
// charset ^[A-Z0-9]+$ — the same vocabulary pkg/store's write path and View
// allowlist enforce. A malformed entry fails with an error naming the file,
// the profile, and the entry index, and a duplicate conversation ID within
// one profile fails naming the profile and the duplicated ID, all before
// any allowlist reaches a View or a query.
//
// The decode is deliberately strict, because a silently ignored typo in an
// access-control file is worse than a failed startup: a file that carries
// both shapes at the top level, an unknown top-level key, a "profiles"
// value that is not an object, a profile value that is not an object,
// carries a key other than "conversations", or misses it, a null where an
// object or array is declared, or trailing data after the document all
// fail with errors naming the path and the offending key. The legacy flat
// shape is parsed exactly as #30 parsed it, duplicate entries and all: the
// store's View binds an allowlist as an IN predicate in which duplicates
// are inert, and an existing lap1 file must keep loading after the upgrade
// (design decision 1's backward-compat commitment). FR-001's duplicate
// rejection scopes to profiles, where a duplicate is likelier a copy-paste
// error in a per-agent authorization than a deliberate re-declaration.
//
// The file is bounded untrusted input: a file larger than 1 MiB, more than
// 256 profiles, more than 4,096 conversation IDs in one profile, or more
// than 65,536 IDs across all profiles fail naming the path and the
// exceeded limit — as do a configured-but-missing, unreadable, and
// not-valid-UTF-8 file.
//
// The path itself is held to the full mcp-server-FR-001 discipline that
// mcp-server-FR-008 extends to the profile map: a leading "~" is expanded,
// the path is canonicalized with filepath.Clean, any ".." segment that
// survives canonicalization is rejected before anything touches the
// filesystem, symlinks are resolved with filepath.EvalSymlinks, and the
// resolved path must be a regular file — so a profile map path, including
// one reached through a symlink, cannot escape its intended location. The
// file is read from the resolved path and every error names the
// canonicalized requested path the operator configured. Like an explicit
// --db path — and unlike a DataDir-derived database path — the
// operator-configured path is bound to no directory boundary, because it
// is never derived from one.
//
// The file is the authorization matrix, so it also carries the
// constitution's owner-only bar for authorization-bearing plain text: once
// the path is opened, the loader requires mode 0600 or stricter — no group
// or other permission bit may be set — and a group- or world-readable file
// fails naming the path and the current mode (mcp-profiles-FR-001).
//
// LoadAccessConfig is a pure file-to-profile-map function. Precedence
// between the --allowlist flag, --profile, this file, and the unset case is
// composed by the serve command's resolution, not here, and an empty path —
// an unset ServerConfig.MCPAccessConfig means "no file configured" and is
// resolved by the caller before calling — returns ErrNoAccessConfigPath
// rather than a guess.
func LoadAccessConfig(path string) (map[string][]string, error) {
	if path == "" {
		return nil, ErrNoAccessConfigPath
	}

	// The full mcp-server-FR-001 path discipline runs before anything is
	// opened (mcp-server-FR-008), and the open below runs against the exact
	// resolved path these checks validated.
	resolved, canonical, err := resolveAccessConfigPath(path)
	if err != nil {
		return nil, err
	}

	// The file is opened once and stat'ed through the same handle, so the
	// owner-only gate below describes exactly the file being read, not a
	// path that could be swapped between a separate stat and read.
	file, err := os.Open(resolved)
	if err != nil {
		// The resolver already refused a missing file; this branch is the
		// race where the file vanishes between resolution and open, kept
		// failing closed with the same not-found shape rather than an
		// opaque open error.
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("read MCP access config %q: not found: %w", canonical, err)
		}
		return nil, fmt.Errorf("read MCP access config %q: %w", canonical, err)
	}
	defer file.Close()

	info, err := file.Stat()
	if err != nil {
		return nil, fmt.Errorf("read MCP access config %q: %w", canonical, err)
	}
	if err := requireOwnerOnlyAccessConfig(canonical, info); err != nil {
		return nil, err
	}

	// The read is bounded one byte past the cap, so an oversized file is
	// refused by the bytes actually read rather than buffered whole.
	data, err := io.ReadAll(io.LimitReader(file, maxAccessConfigBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read MCP access config %q: %w", canonical, err)
	}
	if len(data) > maxAccessConfigBytes {
		return nil, fmt.Errorf("read MCP access config %q: file is %d bytes, exceeding the %d-byte (1 MiB) limit", canonical, info.Size(), maxAccessConfigBytes)
	}
	if !utf8.Valid(data) {
		return nil, fmt.Errorf("parse MCP access config %q: not valid UTF-8", canonical)
	}
	return parseAccessConfig(canonical, data)
}

// requireOwnerOnlyAccessConfig enforces FR-001's owner-only permission bar
// on an already-opened access-config file: no group or other read, write, or
// execute bit may be set (mode 0600 or stricter). A violation fails startup
// naming the path and the current mode, because a group- or world-readable
// authorization matrix widens every profile's allowlist to every principal
// able to read the file — and the operator's fix is one chmod, which the
// error names.
func requireOwnerOnlyAccessConfig(path string, info fs.FileInfo) error {
	if perm := info.Mode().Perm(); perm&forbiddenAccessConfigPermMask != 0 {
		return fmt.Errorf("read MCP access config %q: mode is %04o, not owner-only — chmod 600 the file (no group or other permission bits are allowed)", path, perm)
	}
	return nil
}

// resolveAccessConfigPath applies mcp-server-FR-001's path discipline to the
// access-config path — the discipline mcp-server-FR-008 extends to the
// profile map — and returns the symlink-resolved path to open plus the
// canonicalized requested path for error provenance, mirroring
// resolveDatabasePath's order:
//
//  1. Expand a leading "~" (expandHome) and canonicalize with
//     filepath.Clean.
//  2. Reject any ".." segment that survives canonicalization, before
//     anything touches the filesystem (FR-001's traversal scenario).
//  3. Refuse an absent file with the path named.
//  4. Resolve symlinks (filepath.EvalSymlinks): an unresolvable symlink
//     fails naming the requested path.
//  5. Require the RESOLVED path to be a regular file — directories,
//     devices, and fifos are refused naming the requested and resolved
//     paths.
//
// One FR-001 check deliberately does not apply: the directory boundary.
// The database path earns its DataDir boundary because it can be derived
// from DataDir; ServerConfig.MCPAccessConfig always carries the whole
// operator-configured path, which is the --db flag's position — exempt
// from the boundary, held to every other check. LoadAccessConfig opens the
// RESOLVED path — the exact path these checks validated — so no symlink
// swap between validation and open can redirect the read to an unvalidated
// target.
func resolveAccessConfigPath(path string) (resolved, canonical string, err error) {
	expanded, err := expandHome(path)
	if err != nil {
		return "", "", err
	}
	canonical = filepath.Clean(expanded)

	if containsDotDot(canonical) {
		return "", "", fmt.Errorf("read MCP access config %q: path contains a \"..\" segment after canonicalization", canonical)
	}

	// A configured-but-missing file fails naming the path rather than
	// falling back to an allowlist the operator never declared (FR-003);
	// the distinct not-found text mirrors the absent-database startup
	// error. The stat runs before EvalSymlinks so a missing path reports
	// the operator's requested path, not a resolution failure on it.
	if _, statErr := os.Stat(canonical); statErr != nil {
		if errors.Is(statErr, fs.ErrNotExist) {
			return "", "", fmt.Errorf("read MCP access config %q: not found: %w", canonical, statErr)
		}
		return "", "", fmt.Errorf("read MCP access config %q: %w", canonical, statErr)
	}

	resolved, evalErr := filepath.EvalSymlinks(canonical)
	if evalErr != nil {
		return "", "", fmt.Errorf("read MCP access config %q: resolve symlinks: %w", canonical, evalErr)
	}

	info, statErr := os.Stat(resolved)
	if statErr != nil {
		return "", "", fmt.Errorf("read MCP access config %q: stat resolved path %s: %w", canonical, resolved, statErr)
	}
	if !info.Mode().IsRegular() {
		return "", "", fmt.Errorf("read MCP access config %q: resolved path %s is not a regular file", canonical, resolved)
	}

	return resolved, canonical, nil
}

// parseAccessConfig decodes already-read, valid-UTF-8, size-bounded
// access-config bytes into the profile map. It is pure — LoadAccessConfig
// owns all filesystem I/O — and every malformed shape fails with an error
// naming the path. The strictness decisions beyond the raw JSON grammar
// (unknown fields rejected, both shapes together rejected, exactly one
// shape required, null rejected) keep a misconfigured access-control file
// loud at startup instead of silently fail-closed: the empty map must be
// declared as {"profiles": {}}, never implied by a typo.
func parseAccessConfig(path string, data []byte) (map[string][]string, error) {
	// Decoding into a raw object map rather than straight into a typed
	// struct: json.Unmarshal over the whole document rejects trailing
	// data after the value, and the map carries every top-level key so
	// unknown fields can be rejected by name instead of silently ignored.
	// A document of just null leaves the map nil rather than erroring, so
	// the nil check below is what catches it.
	var object map[string]json.RawMessage
	if err := json.Unmarshal(data, &object); err != nil {
		return nil, fmt.Errorf("parse MCP access config %q: %w", path, err)
	}
	if object == nil {
		return nil, fmt.Errorf("parse MCP access config %q: document is null, not an object (write {\"profiles\": {}} to declare no profiles)", path)
	}

	// One pass classifies the shape and collects unknown keys, which are
	// sorted for a deterministic message across map iteration order.
	var unknown []string
	hasConversations, hasProfiles := false, false
	for key := range object {
		switch key {
		case conversationsKey:
			hasConversations = true
		case profilesKey:
			hasProfiles = true
		default:
			unknown = append(unknown, key)
		}
	}
	if len(unknown) > 0 {
		slices.Sort(unknown)
		return nil, fmt.Errorf("parse MCP access config %q: unknown field(s) %q (the file must carry either a %q array or a %q object)", path, unknown, conversationsKey, profilesKey)
	}
	if hasConversations && hasProfiles {
		return nil, fmt.Errorf("parse MCP access config %q: both %q and %q are present (the legacy flat shape and the profiles shape are mutually exclusive — move the flat array into a profile)", path, conversationsKey, profilesKey)
	}
	switch {
	case hasConversations:
		return parseLegacyConversations(path, object[conversationsKey])
	case hasProfiles:
		return parseProfiles(path, object[profilesKey])
	default:
		return nil, fmt.Errorf("parse MCP access config %q: carries neither %q nor %q (write {\"profiles\": {}} to declare no profiles, or {\"conversations\": []} for the legacy flat shape)", path, conversationsKey, profilesKey)
	}
}

// parseLegacyConversations parses the legacy flat shape — the one #30
// landed — and reports it under the LegacyProfileKey sentinel. Its messages
// and rules are byte-for-byte #30's: an explicitly empty array is the valid
// fail-closed declaration, null is rejected, and duplicate entries are
// preserved verbatim because the store's View binds them as an inert IN
// predicate and an existing lap1 file must keep loading after the upgrade
// (design decision 1's backward-compat commitment). FR-001's duplicate
// rejection scopes to profiles, which parseProfile enforces.
func parseLegacyConversations(path string, raw json.RawMessage) (map[string][]string, error) {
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
	return map[string][]string{LegacyProfileKey: *conversations}, nil
}

// parseProfiles parses the profiles shape: an object whose keys are profile
// names and whose values each carry exactly one allowed key
// "conversations". Profiles are visited in sorted name order so the first
// failure is deterministic across map iteration order, and the
// bounded-input caps (profile count, then per-profile and total IDs as each
// profile parses) fail naming the path and the exceeded limit before
// unbounded content is trusted (mcp-profiles-FR-001).
func parseProfiles(path string, raw json.RawMessage) (map[string][]string, error) {
	// The pointer distinguishes JSON null — a nil map — from the declared
	// empty object, mirroring the legacy conversations decode.
	var profiles *map[string]json.RawMessage
	if err := json.Unmarshal(raw, &profiles); err != nil {
		return nil, fmt.Errorf("parse MCP access config %q: %q is not an object: %w", path, profilesKey, err)
	}
	if profiles == nil {
		return nil, fmt.Errorf("parse MCP access config %q: %q is null, not an object (write {\"profiles\": {}} to declare no profiles)", path, profilesKey)
	}
	if len(*profiles) > maxProfiles {
		return nil, fmt.Errorf("parse MCP access config %q: %d profiles exceeds the %d-profile limit", path, len(*profiles), maxProfiles)
	}

	names := make([]string, 0, len(*profiles))
	for name := range *profiles {
		names = append(names, name)
	}
	slices.Sort(names)

	parsed := make(map[string][]string, len(*profiles))
	total := 0
	for _, name := range names {
		ids, err := parseProfile(path, name, (*profiles)[name])
		if err != nil {
			return nil, err
		}
		parsed[name] = ids
		total += len(ids)
		if total > maxTotalConversationIDs {
			return nil, fmt.Errorf("parse MCP access config %q: %d conversation IDs across all profiles exceeds the %d-ID limit (while loading profile %q)", path, total, maxTotalConversationIDs, name)
		}
	}
	return parsed, nil
}

// parseProfile parses one named profile object into its conversation-ID
// allowlist. Every failure names the path and the profile key — and, for a
// malformed entry, the entry index (mcp-profiles-FR-001): a malformed
// profile name, a profile value that is not an object or carries keys
// beside "conversations" or misses it, a conversations value that is not an
// array, a per-profile ID count over the cap, and a malformed or duplicated
// conversation ID all fail startup here rather than reaching a View.
func parseProfile(path, name string, raw json.RawMessage) ([]string, error) {
	if err := validateProfileName(path, name); err != nil {
		return nil, err
	}

	// The pointer distinguishes JSON null from the declared empty object.
	var object *map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil {
		return nil, fmt.Errorf("parse MCP access config %q: profile %q is not an object: %w", path, name, err)
	}
	if object == nil {
		return nil, fmt.Errorf("parse MCP access config %q: profile %q is null, not an object (write {\"conversations\": []} for a fail-closed empty profile)", path, name)
	}

	var unknown []string
	for key := range *object {
		if key != conversationsKey {
			unknown = append(unknown, key)
		}
	}
	if len(unknown) > 0 {
		slices.Sort(unknown)
		return nil, fmt.Errorf("parse MCP access config %q: profile %q: unknown field(s) %q (a profile carries only a %q array)", path, name, unknown, conversationsKey)
	}

	rawConversations, ok := (*object)[conversationsKey]
	if !ok {
		return nil, fmt.Errorf("parse MCP access config %q: profile %q: missing %q array (write {\"conversations\": []} for a fail-closed empty profile)", path, name, conversationsKey)
	}

	var conversations *[]string
	if err := json.Unmarshal(rawConversations, &conversations); err != nil {
		return nil, fmt.Errorf("parse MCP access config %q: profile %q: %q is not an array of conversation IDs: %w", path, name, conversationsKey, err)
	}
	if conversations == nil {
		return nil, fmt.Errorf("parse MCP access config %q: profile %q: %q is null, not an array (write {\"conversations\": []} for a fail-closed empty profile)", path, name, conversationsKey)
	}

	// The cap fires before entry validation: bounded input is refused by
	// its size, not by how far into it the first bad byte sits.
	if len(*conversations) > maxIDsPerProfile {
		return nil, fmt.Errorf("parse MCP access config %q: profile %q: %d conversation IDs exceeds the %d-ID per-profile limit", path, name, len(*conversations), maxIDsPerProfile)
	}
	if err := validateProfileConversationIDs(path, name, *conversations); err != nil {
		return nil, err
	}
	if err := rejectDuplicateConversationIDs(path, name, *conversations); err != nil {
		return nil, err
	}
	return *conversations, nil
}

// validateProfileName enforces FR-001's profile-name rules: the
// ^[A-Za-z0-9_-]+$ charset (which also rules out the empty string), the
// 64-ASCII-character maximum, and the reserved LegacyProfileKey. Each rule
// fails with its own message naming the path and the offending key, so the
// operator edits one JSON key rather than guessing which bound tripped.
func validateProfileName(path, name string) error {
	if !profileNamePattern.MatchString(name) {
		return fmt.Errorf("parse MCP access config %q: profile name %q does not match %s", path, name, profileNameCharset)
	}
	if len(name) > profileNameMaxLength {
		return fmt.Errorf("parse MCP access config %q: profile name %q is %d characters, exceeding the %d-character profile-name limit", path, name, len(name), profileNameMaxLength)
	}
	if name == LegacyProfileKey {
		return fmt.Errorf("parse MCP access config %q: profile name %q is reserved for the legacy flat shape this loader reports under that key — rename the profile", path, name)
	}
	return nil
}

// validateConversationIDs checks every entry against the rawrecord-safe
// charset, mirroring the View-construction rule the store enforces on its
// own allowlists (store-access FR-003): a malformed entry fails with an
// error naming the entry, its index, and the file it came from. It is the
// legacy flat shape's entry check, unchanged from #30; profile arrays
// route through validateProfileConversationIDs, which adds the profile key
// to the same provenance chain.
func validateConversationIDs(path string, ids []string) error {
	for i, id := range ids {
		if !conversationIDPattern.MatchString(id) {
			return fmt.Errorf("parse MCP access config %q: conversations entry %d %q does not match %s", path, i, id, conversationIDCharset)
		}
	}
	return nil
}

// validateProfileConversationIDs is validateConversationIDs with the
// profile key added to the provenance chain (mcp-profiles-FR-001): a
// malformed entry fails with an error naming the file, the profile, the
// entry, and its index.
func validateProfileConversationIDs(path, profile string, ids []string) error {
	for i, id := range ids {
		if !conversationIDPattern.MatchString(id) {
			return fmt.Errorf("parse MCP access config %q: profile %q: conversations entry %d %q does not match %s", path, profile, i, id, conversationIDCharset)
		}
	}
	return nil
}

// rejectDuplicateConversationIDs enforces FR-001's duplicate rule for
// profiles: the same conversation ID twice in one profile fails naming the
// profile and the duplicated ID. The legacy flat shape is exempt — #30
// preserved duplicates because the store's IN predicate renders them inert
// — so an existing lap1 file with a duplicated entry keeps loading; only
// the profiles shape, where a duplicate is likelier a copy-paste error in
// a per-agent authorization, is held to uniqueness.
func rejectDuplicateConversationIDs(path, profile string, ids []string) error {
	seen := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		if _, duplicate := seen[id]; duplicate {
			return fmt.Errorf("parse MCP access config %q: profile %q: duplicate conversation ID %q", path, profile, id)
		}
		seen[id] = struct{}{}
	}
	return nil
}
