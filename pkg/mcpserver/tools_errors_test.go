package mcpserver

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

// The cross-tool error-handling suite (task 4.2): the mcp-tools FR-006
// matrix over the whole served surface. The per-tool suites (tasks 3.3
// through 3.7) pin each tool's own scenarios in its own file; this file
// pins that the error-handling contract holds uniformly across every
// tool, one test per FR-006 error class the task names:
//
//   - missing required fields — TestToolErrors_MissingRequiredFields
//   - malformed ts and date anchors — TestToolErrors_MalformedTimestampAndDate
//   - oversized query — TestToolErrors_OversizedQuery
//   - limit/window clamping — TestToolErrors_OutOfRangePagingResolvesIdentically
//   - store-closed surfacing — TestToolErrors_StoreClosedSurfacesAsToolError
//
// Every rejection table runs against a closed fixture store — the
// validate-before-query proof the per-tool suites established: a
// validation error cannot carry the store's closed-handle text, so its
// absence in a rejection proves no query ran beneath it. The SDK's
// schema-validation layer — a structurally absent required field rejected
// before handler dispatch — is pinned per tool in the Registered* suites
// and once for dispatch order in transport_test.go; this file drives the
// handler layer, the layer this package owns.

// canonicalTSShape is the store's canonical timestamp shape exactly as
// mcp-tools FR-006's requirement text declares it, naming pkg/store's
// pattern as the single source of truth. It is transcribed here rather
// than aliased from the tool files' own searchTSShape, threadTSShape, or
// contextTSShape mirrors so this suite fails independently if any tool's
// malformed-ts error stops naming the canonical shape: every
// ts-accepting parameter must reject the same values for the same stated
// reason.
const canonicalTSShape = `^[0-9]+\.[0-9]+$`

// canonicalDateShape is the UTC calendar-day shape mcp-tools FR-006
// declares for the date anchor, transcribed for the same drift-guard
// reason as canonicalTSShape: the one date-accepting parameter must name
// this shape when it rejects a wrongly-shaped date.
const canonicalDateShape = `^\d{4}-\d{2}-\d{2}$`

// closedStoreText is the failure text pkg/store's closed-handle guard
// returns. The suite reads it in both directions: a validation rejection
// must not carry it — against a closed store only a query that ran can
// surface it, so its absence proves validation preceded the query — and
// a store-layer surfacing must carry it, wrapped under the tool's
// operation name.
const closedStoreText = "store is closed"

// assertToolValidationError checks the structured-error contract every
// validation rejection in this suite shares (mcp-tools FR-006): the call
// fails, the error names the tool operation and the rule it broke, and —
// because every rejection table below runs against a closed store — the
// error does not carry the store's closed-handle text, proving no query
// ran before the rejection.
func assertToolValidationError(t *testing.T, err error, tool, wantContain string) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s accepted the invalid input, want the validation failure", tool)
	}
	if !strings.Contains(err.Error(), tool) {
		t.Errorf("error %q does not name the %s operation", err.Error(), tool)
	}
	if !strings.Contains(err.Error(), wantContain) {
		t.Errorf("error %q does not name %q", err.Error(), wantContain)
	}
	if strings.Contains(err.Error(), closedStoreText) {
		t.Errorf("error %q is the store's closed-handle failure, want validation to precede any query", err.Error())
	}
}

// TestToolErrors_MissingRequiredFields covers mcp-tools FR-006's
// missing-required-field scenario across the tool surface: every tool
// with a required argument, called with that argument empty and the rest
// valid, fails with a validation error naming the missing field — never
// the zero-row or not-found envelope a valid-but-unmatched call renders,
// and never a panic. The empty string is the handler-level form of a
// missing field: the SDK's schema validation rejects a structurally
// absent required argument before the handler runs, so what this package
// owns is the rule that the handler's own validation fails the empty
// value before any query runs — proven against a closed store, whose
// failure text a validation error cannot carry. list_conversations is
// the negative control: it accepts no parameters at all, so its
// zero-value call succeeds.
func TestToolErrors_MissingRequiredFields(t *testing.T) {
	f := SeedFixtureDB(t)
	s, v := f.OpenView(t, f.ConvA)
	if err := s.Close(); err != nil {
		t.Fatalf("close fixture store: %v", err)
	}

	cases := []struct {
		name           string
		tool           string
		call           func(t *testing.T) error
		wantErrContain string
	}{
		{"search_messages without a query", searchMessagesToolName, func(t *testing.T) error {
			_, err := callSearchMessages(t, context.Background(), v, searchMessagesInput{})
			return err
		}, "query"},
		{"get_thread without a conversation", getThreadToolName, func(t *testing.T) error {
			_, err := callGetThread(t, context.Background(), v, getThreadInput{ThreadTS: f.ThreadParentTS})
			return err
		}, "conversation"},
		{"get_thread without a thread_ts", getThreadToolName, func(t *testing.T) error {
			_, err := callGetThread(t, context.Background(), v, getThreadInput{Conversation: f.ConvA})
			return err
		}, "thread_ts"},
		{"get_context without a conversation", getContextToolName, func(t *testing.T) error {
			_, err := callGetContext(t, context.Background(), v, getContextInput{Date: f.Day1})
			return err
		}, "conversation"},
		{"get_user without an id", getUserToolName, func(t *testing.T) error {
			_, err := callGetUser(t, context.Background(), v, getUserInput{})
			return err
		}, "id"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assertToolValidationError(t, tc.call(t), tc.tool, tc.wantErrContain)
		})
	}

	// The negative control: the one tool with no required parameters
	// succeeds on its zero-value call — through an open view, because
	// success runs the listing query.
	_, vOpen := f.OpenView(t, f.ConvA)
	out, err := callListConversations(t, context.Background(), vOpen)
	if err != nil {
		t.Fatalf("list_conversations with no parameters: %v, want nil (no required fields means no validation failure)", err)
	}
	if len(out.Conversations) != 1 || out.Conversations[0].ID != f.ConvA {
		t.Errorf("zero-value listing = %+v, want exactly [%s]", out.Conversations, f.ConvA)
	}
}

// TestToolErrors_MalformedTimestampAndDate covers mcp-tools FR-006's
// malformed-ts and malformed-date classes across every anchor that
// accepts one: the same malformed timestamp values — FR-006's scenario
// value plus an integer-only ts missing its microsecond fraction — fed to
// get_thread's thread_ts, get_context's around_ts, and search_messages'
// since and until all fail validation naming the offending value and the
// store's canonical timestamp shape, the single source of truth FR-006
// names. get_context's date anchor, the only date-accepting parameter,
// rejects wrongly-shaped dates naming FR-006's declared shape and
// shape-valid non-calendar dates — the shape alone admits 2026-02-30;
// the calendar parse rejects it. All rejections run against a closed
// store, so no SQL ran for any of them.
func TestToolErrors_MalformedTimestampAndDate(t *testing.T) {
	f := SeedFixtureDB(t)
	s, v := f.OpenView(t, f.ConvA)
	if err := s.Close(); err != nil {
		t.Fatalf("close fixture store: %v", err)
	}

	// Every ts-accepting parameter, driven with the same malformed values.
	tsParams := []struct {
		param string
		tool  string
		call  func(t *testing.T, ts string) error
	}{
		{"thread_ts", getThreadToolName, func(t *testing.T, ts string) error {
			_, err := callGetThread(t, context.Background(), v, getThreadInput{Conversation: f.ConvA, ThreadTS: ts})
			return err
		}},
		{"around_ts", getContextToolName, func(t *testing.T, ts string) error {
			_, err := callGetContext(t, context.Background(), v, getContextInput{Conversation: f.ConvA, AroundTS: ts})
			return err
		}},
		{"since", searchMessagesToolName, func(t *testing.T, ts string) error {
			_, err := callSearchMessages(t, context.Background(), v, searchMessagesInput{Query: f.TermPlain, Since: ts})
			return err
		}},
		{"until", searchMessagesToolName, func(t *testing.T, ts string) error {
			_, err := callSearchMessages(t, context.Background(), v, searchMessagesInput{Query: f.TermPlain, Until: ts})
			return err
		}},
	}
	for _, param := range tsParams {
		for _, ts := range []string{"not-a-timestamp", "1796115600"} {
			t.Run(fmt.Sprintf("%s=%s", param.param, ts), func(t *testing.T) {
				err := param.call(t, ts)
				assertToolValidationError(t, err, param.tool, canonicalTSShape)
				if !strings.Contains(err.Error(), ts) {
					t.Errorf("error %q does not name the offending value %q", err.Error(), ts)
				}
			})
		}
	}

	// The one date-accepting anchor: shape first, then calendar validity.
	for _, tc := range []struct {
		date   string
		reason string
	}{
		{"2026/12/01", canonicalDateShape},
		{"2026-02-30", "not a UTC calendar date"},
		{"2026-13-01", "not a UTC calendar date"},
	} {
		t.Run("date="+tc.date, func(t *testing.T) {
			_, err := callGetContext(t, context.Background(), v, getContextInput{Conversation: f.ConvA, Date: tc.date})
			assertToolValidationError(t, err, getContextToolName, tc.reason)
			if !strings.Contains(err.Error(), tc.date) {
				t.Errorf("error %q does not name the offending value %q", err.Error(), tc.date)
			}
		})
	}
}

// TestToolErrors_OversizedQuery covers the error class the search cap
// adds to mcp-tools FR-006 (mcp-tools FR-002): a query longer than 1024
// UTF-8 bytes, counted after whitespace trimming, is a validation error
// naming the limit, and no FTS matching runs for it — proven against a
// closed store. The multibyte row pins that the cap counts bytes, not
// runes: 513 two-byte runes are 1026 bytes and cross it. The accepted
// boundary is pinned on an open view: exactly 1024 bytes is a valid query
// whose zero-row result is success, not an error (FR-006: a query that
// returns zero rows MUST NOT be an error).
func TestToolErrors_OversizedQuery(t *testing.T) {
	f := SeedFixtureDB(t)
	s, v := f.OpenView(t, f.ConvA)
	if err := s.Close(); err != nil {
		t.Fatalf("close fixture store: %v", err)
	}

	wantLimit := fmt.Sprintf("%d-byte limit", maxQueryBytes)
	for _, tc := range []struct {
		name  string
		query string
	}{
		{"one byte over the cap", strings.Repeat("a", maxQueryBytes+1)},
		{"multibyte runes over the cap", strings.Repeat("é", maxQueryBytes/2+1)}, // 513 two-byte runes = 1026 bytes
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := callSearchMessages(t, context.Background(), v, searchMessagesInput{Query: tc.query})
			assertToolValidationError(t, err, searchMessagesToolName, wantLimit)
			if want := fmt.Sprintf("%d bytes", len(tc.query)); !strings.Contains(err.Error(), want) {
				t.Errorf("error %q does not name the query's %s size", err.Error(), want)
			}
		})
	}

	// The accepted boundary: exactly maxQueryBytes is valid, and its
	// zero-row result is success — through an open view, because the
	// accepted query runs its search.
	_, vOpen := f.OpenView(t, f.ConvA)
	out, err := callSearchMessages(t, context.Background(), vOpen, searchMessagesInput{Query: strings.Repeat("a", maxQueryBytes)})
	if err != nil {
		t.Fatalf("query of exactly %d bytes: %v, want nil (the cap rejects only longer queries)", maxQueryBytes, err)
	}
	if len(out.Messages) != 0 {
		t.Errorf("boundary query = %d messages, want 0 (the term matches nothing)", len(out.Messages))
	}
}

// TestToolErrors_OutOfRangePagingResolvesIdentically covers mcp-tools
// FR-006's limit/window-out-of-range class as the shared paging rule
// resolves it (mcp-presentation FR-004): the three paged tools —
// search_messages (limit), get_thread (limit over replies), and
// get_context (window, day mode) — resolve the same out-of-range paging
// inputs to the same pages over the same 120-row surface, never an error
// and never a panic. Zero or negative resolves to the default 50, a
// value above the maximum clamps to 200 (which serves every row of a
// 120-row surface), a negative offset resolves to 0, and an offset above
// the 10000 cap returns zero rows without error — with get_thread's
// parent still riding along whole, the one tool whose page sits inside a
// parent-bearing envelope. Around mode's window resolution is pinned in
// tools_context_test.go, whose centered-start paging that mode owns.
func TestToolErrors_OutOfRangePagingResolvesIdentically(t *testing.T) {
	f := SeedFixtureDB(t)
	_, v := f.OpenView(t, f.ConvP)

	// All three surfaces the table pages over carry the same 120 rows —
	// above the default page of 50, below the clamp of 200 — by fixture
	// design, so one expected probe serves every tool.
	if f.BulkTopLevel != f.BigThreadReplies {
		t.Fatalf("fixture paging surfaces disagree: %d bulk top-level vs %d thread replies, want equal", f.BulkTopLevel, f.BigThreadReplies)
	}

	// pageProbe is one paged tool's resolved page in the uniform shape the
	// shared rule makes comparable across tools: rows served, the paging
	// metadata, and whether a whole parent rode along — get_thread's
	// FR-003 rule that the parent never counts against the page; the
	// row-shaped tools have no parent, so their adapters report the
	// identity true.
	type pageProbe struct {
		rows        int
		hasMore     bool
		nextOffset  int
		parentWhole bool
	}
	tools := []struct {
		name string
		call func(t *testing.T, page, offset int) (pageProbe, error)
	}{
		{"search_messages", func(t *testing.T, page, offset int) (pageProbe, error) {
			out, err := callSearchMessages(t, context.Background(), v, searchMessagesInput{Query: f.TermPaging, Limit: page, Offset: offset})
			if err != nil {
				return pageProbe{}, err
			}
			return pageProbe{rows: len(out.Messages), hasMore: out.Pagination.HasMore, nextOffset: out.Pagination.NextOffset, parentWhole: true}, nil
		}},
		{"get_thread", func(t *testing.T, page, offset int) (pageProbe, error) {
			out, err := callGetThread(t, context.Background(), v, getThreadInput{Conversation: f.ConvP, ThreadTS: f.BigThreadParentTS, Limit: page, Offset: offset})
			if err != nil {
				return pageProbe{}, err
			}
			return pageProbe{rows: len(out.Replies), hasMore: out.Pagination.HasMore, nextOffset: out.Pagination.NextOffset, parentWhole: out.Parent != nil}, nil
		}},
		{"get_context", func(t *testing.T, page, offset int) (pageProbe, error) {
			out, err := callGetContext(t, context.Background(), v, getContextInput{Conversation: f.ConvP, Date: f.Day4, Window: page, Offset: offset})
			if err != nil {
				return pageProbe{}, err
			}
			return pageProbe{rows: len(out.Messages), hasMore: out.Pagination.HasMore, nextOffset: out.Pagination.NextOffset, parentWhole: true}, nil
		}},
	}

	cases := []struct {
		name         string
		page, offset int
		want         pageProbe
	}{
		{"zero page size resolves to the default 50", 0, 0, pageProbe{rows: 50, hasMore: true, nextOffset: 50, parentWhole: true}},
		{"negative page size resolves to the default 50", -5, 0, pageProbe{rows: 50, hasMore: true, nextOffset: 50, parentWhole: true}},
		{"negative offset resolves to zero", 0, -3, pageProbe{rows: 50, hasMore: true, nextOffset: 50, parentWhole: true}},
		{"page size above the maximum clamps to 200", 10000, 0, pageProbe{rows: f.BulkTopLevel, hasMore: false, nextOffset: 0, parentWhole: true}},
		{"offset above the cap returns zero rows without error", 0, maxPageOffset + 1, pageProbe{rows: 0, hasMore: false, nextOffset: 0, parentWhole: true}},
	}
	for _, tool := range tools {
		for _, tc := range cases {
			t.Run(tool.name+" "+tc.name, func(t *testing.T) {
				got, err := tool.call(t, tc.page, tc.offset)
				if err != nil {
					t.Fatalf("%s at (page %d, offset %d): %v, want nil (out-of-range paging resolves, never errors)", tool.name, tc.page, tc.offset, err)
				}
				if got != tc.want {
					t.Errorf("%s at (page %d, offset %d) = %+v, want %+v", tool.name, tc.page, tc.offset, got, tc.want)
				}
			})
		}
	}
}

// TestToolErrors_StoreClosedSurfacesAsToolError covers mcp-tools FR-006's
// store-error scenario across the whole tool surface: with the database
// handle closed behind the view, every tool — one row per tool — returns
// a tool error naming its operation and wrapping the store's
// closed-handle reason. A panic would fail the test run itself, so
// surviving the table with errors in hand is the not-a-panic proof.
// Zero-row results are success and are pinned in the per-tool suites;
// this table is the failure path.
func TestToolErrors_StoreClosedSurfacesAsToolError(t *testing.T) {
	f := SeedFixtureDB(t)
	s, v := f.OpenView(t, f.ConvA, f.ConvB, f.ConvP)
	if err := s.Close(); err != nil {
		t.Fatalf("close fixture store: %v", err)
	}

	cases := []struct {
		name string
		tool string
		call func(t *testing.T) error
	}{
		{"list_conversations", listConversationsToolName, func(t *testing.T) error {
			_, err := callListConversations(t, context.Background(), v)
			return err
		}},
		{"search_messages", searchMessagesToolName, func(t *testing.T) error {
			_, err := callSearchMessages(t, context.Background(), v, searchMessagesInput{Query: f.TermPlain})
			return err
		}},
		{"get_thread", getThreadToolName, func(t *testing.T) error {
			_, err := callGetThread(t, context.Background(), v, getThreadInput{Conversation: f.ConvA, ThreadTS: f.ThreadParentTS})
			return err
		}},
		{"get_context", getContextToolName, func(t *testing.T) error {
			_, err := callGetContext(t, context.Background(), v, getContextInput{Conversation: f.ConvA, Date: f.Day1})
			return err
		}},
		{"get_user", getUserToolName, func(t *testing.T) error {
			_, err := callGetUser(t, context.Background(), v, getUserInput{ID: f.UserAda})
			return err
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.call(t)
			if err == nil {
				t.Fatalf("%s against a closed store = nil error, want the closed-handle failure surfaced as a tool error", tc.name)
			}
			if !strings.Contains(err.Error(), tc.tool) {
				t.Errorf("error %q does not name the %s operation", err.Error(), tc.tool)
			}
			if !strings.Contains(err.Error(), closedStoreText) {
				t.Errorf("error %q does not carry the store's closed-handle reason", err.Error())
			}
		})
	}
}
