package mcpserver

import (
	"context"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/jflowers/get-out/pkg/store"
)

// getUserToolName is the MCP tool name the user handler registers under
// (mcp-tools FR-005) and the operation name every error it returns carries
// (mcp-tools FR-006's naming rule).
const getUserToolName = "get_user"

// init registers the get_user tool with the package registry — the per-file
// registration pattern transport.go documents: each tool file registers
// itself from its own init so the parallel task files never edit a shared
// file, and serve binds whatever the registry holds, name-sorted, regardless
// of init order.
func init() {
	RegisterTool(&mcp.Tool{
		Name:        getUserToolName,
		Description: "Fetch the workspace-level metadata of one user of the archived Slack workspace: display name, real name, whether the user is deleted or deactivated, and whether the user is a bot. The required id is a Slack user ID of uppercase letters and digits. User metadata is workspace-level, not conversation-scoped: every known user resolves regardless of which conversations this server is authorized to read, including a server authorized to read none. An id that names no known user is not found — the response carries a null user and no error — while a malformed id fails with a validation error naming it.",
	}, handleGetUser)
}

// getUserInput is the get_user tool's input shape (mcp-tools FR-005): the
// required user id, the tool's entire argument surface. ID carries no
// omitempty so the SDK's schema inference marks it required — a call missing
// it is rejected by schema validation before the handler runs — and because
// the id is a required argument rather than an optional filter, the empty
// string fails the charset check rather than meaning "no filter".
type getUserInput struct {
	// ID is the Slack user identifier of the user to resolve, matching
	// ^[A-Z0-9]+$.
	ID string `json:"id"`
}

// getUserOutput is the get_user tool's response envelope. It mirrors the
// presentation layer's envelope discipline (mcp-presentation FR-005) with
// one deliberate difference from every value-shaped message envelope: User
// is a pointer so the not-found path — the null user mcp-tools FR-005
// mandates for an unknown id — renders as JSON null rather than an empty
// user object, the same intentional-wire-contract choice getThreadOutput's
// Parent makes for the thread tool's not-found parent.
type getUserOutput struct {
	// User is the resolved workspace-level user metadata, or nil — JSON
	// null, never an empty object — when the id names no known user.
	User *presentedUser `json:"user"`
}

// presentedUser is one user as the get_user response carries it (mcp-tools
// FR-005: display name, real name, deleted, and is_bot, plus the id). It is
// a tool-file-local projection of store.User rather than the store type
// itself so the tool's wire shape stays an intentional contract —
// mcp-presentation FR-005 permits only additive changes — instead of
// silently tracking whatever fields a later store revision carries, the
// same rationale presentedConversation applies for conversations. The
// message presentation layer (present.go) owns no user shape because its
// duties — author-name resolution, redaction marking, permalinks, and the
// paged-response caps — are all message-scoped (mcp-presentation FR-001
// through FR-004); a user record triggers none of them, and here the
// display name is the payload itself, not a presentation of a message
// author — so both name fields receive the untrusted-content
// sanitization (mcp-untrusted-content FR-001 through FR-003) inline in
// the handler rather than through the message pipeline.
type presentedUser struct {
	// ID is the Slack user identifier, matching ^[A-Z0-9]+$.
	ID string `json:"id"`

	// DisplayName is the user's preferred display name, rendered through
	// sanitizeUntrustedString (mcp-untrusted-content FR-001 through
	// FR-003: user names are Slack-authored untrusted content) —
	// sanitized identically to message text, not delimited or truncated.
	// Unlike the message author block it carries no degrade-to-ID
	// convention: this surface has no not-found-renders-as-ID path, so a
	// name whose every codepoint the blocklist removes renders as the
	// empty string, with the id field beside it as the stable
	// identifier.
	DisplayName string `json:"display_name"`

	// RealName is the user's real name, sanitized under the same
	// untrusted-content rules (mcp-untrusted-content FR-001 through
	// FR-003) as DisplayName — sanitized but not delimited.
	RealName string `json:"real_name"`

	// Deleted reports whether the user is deleted or deactivated. A
	// deleted user still resolves — messages authored before deletion
	// remain readable and their authorship stays meaningful — so the
	// flag rides as row metadata rather than excluding the row, like
	// tombstones on the message path.
	Deleted bool `json:"deleted"`

	// IsBot reports whether the user is a bot.
	IsBot bool `json:"is_bot"`
}

// handleGetUser implements the get_user tool (mcp-tools FR-005) as the thin
// adapter design decision 4 mandates: validate the input before any query
// runs, translate the request into one View.GetUser call, and shape the
// fetched row into the response envelope. The handler holds no SQL — the
// store's GetUser owns the lookup, the charset rejection, and the
// not-found pair (store-queries FR-006).
//
// The tool is deliberately not allowlist-gated (design decision 10, mcp-tools
// FR-005): users are workspace-level metadata already scoped by collection,
// so the store's GetUser composes no allowlist predicate and this handler
// adds none — a user resolves through any view, including the empty
// fail-closed allowlist, which is the property that separates get_user from
// every content tool in this package.
//
// Not found is a successful response, not an error (FR-005 and FR-006): an
// id naming no users row renders the null-user envelope. Validation
// failures, store-layer failures (closed database, I/O), and context
// cancellation surface as tool errors naming the operation (FR-006) — never
// a panic — each carrying the sanitized audit classification its path owns
// (mcp-profiles FR-004): the validator marks the id rejection below, and
// this handler marks its context and store failures.
//
// No paging participates: get_user is not one of mcp-presentation FR-004's
// paged tools (its result is one bounded record, orders of magnitude under
// the 256 KiB cap, so no cap machinery applies), and none of the
// presentation layer's message-scoped duties reach a user record — the
// presenter parameter is dispatch-contract conformity only and is ignored.
// The user's display and real names are Slack-authored untrusted content,
// so the response renders both through sanitizeUntrustedString
// (mcp-untrusted-content FR-001 through FR-003) — sanitized, not
// delimited.
// The output type is the file-local getUserOutput — a value, so the
// SDK's pointer-Output handling never applies — and the zero value returned
// on every error path is also the not-found envelope; the SDK's
// ToolHandlerFor contract ignores the output value when the error is
// non-nil.
func handleGetUser(ctx context.Context, view *store.View, presenter *Presenter, req *mcp.CallToolRequest, in getUserInput) (*mcp.CallToolResult, getUserOutput, error) {
	if err := ctx.Err(); err != nil {
		return nil, getUserOutput{}, withAuditClass(fmt.Errorf("%s: %w", getUserToolName, err), auditClassContextCancelled)
	}
	if err := validateGetUserInput(in); err != nil {
		// The validator already attached the offending field's class; the
		// tool-name wrap here preserves it through the chain.
		return nil, getUserOutput{}, fmt.Errorf("%s: %w", getUserToolName, err)
	}
	user, err := view.GetUser(in.ID)
	if err != nil {
		return nil, getUserOutput{}, withAuditClass(fmt.Errorf("%s: %w", getUserToolName, err), auditClassStoreQuery)
	}
	if user == nil {
		// Not found (FR-005): the zero output renders the null user,
		// and every not-found cause renders this one envelope.
		return nil, getUserOutput{}, nil
	}
	return nil, getUserOutput{User: &presentedUser{
		ID:          user.ID,
		DisplayName: sanitizeUntrustedString(user.DisplayName),
		RealName:    sanitizeUntrustedString(user.RealName),
		Deleted:     user.Deleted,
		IsBot:       user.IsBot,
	}}, nil
}

// validateGetUserInput checks the required id before any query runs
// (mcp-tools FR-005 and FR-006). The store enforces one rawrecord-safe
// ^[A-Z0-9]+$ vocabulary on every identifier — its own GetUser applies the
// identical charset to the required user argument (store-access FR-004) —
// so the id validates against the same conversationIDPattern and
// conversationIDCharset the access-config loader, the search tool's from
// filter, and the thread tool's conversation all use; validation here
// merely keeps the rejection ahead of any SQL, mirroring the store's own
// rule. Because the id is required, the empty string fails the check rather
// than meaning "no filter". The failure names the offending argument and
// the pattern it must match, so a caller can correct the call without
// reading this code, and the rejection carries the id's sanitized audit
// class (mcp-profiles FR-004) so the audit line reports
// "validation: id" instead of the fixed fallback.
func validateGetUserInput(in getUserInput) error {
	if !conversationIDPattern.MatchString(in.ID) {
		return withAuditClass(
			fmt.Errorf("id %q does not match %s", in.ID, conversationIDCharset),
			auditClassValidationID)
	}
	return nil
}
