package store

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// TestView_RejectsMalformedAllowlistIDs pins store-access FR-003: a
// malformed allowlist ID fails view construction with an error naming the
// invalid ID and the charset, before any SQL runs.
func TestView_RejectsMalformedAllowlistIDs(t *testing.T) {
	tests := []struct {
		name string
		id   string
	}{
		{"path traversal", "../raw"},
		{"quote injection", "C06'; DROP TABLE messages; --"},
		{"sql comment terminator", "C06ABC--"},
		{"lowercase id", "c06abc123"},
		{"empty id", ""},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			s := openTestStore(t)
			view, err := s.View([]string{test.id})
			if err == nil {
				t.Fatalf("View([%q]) succeeded, want rejection", test.id)
			}
			if view != nil {
				t.Errorf("View([%q]) returned a non-nil view alongside the error", test.id)
			}
			if test.id != "" && !strings.Contains(err.Error(), test.id) {
				t.Errorf("error %q does not name the invalid ID %q", err.Error(), test.id)
			}
			if !strings.Contains(err.Error(), idCharset) {
				t.Errorf("error %q does not name the charset %s", err.Error(), idCharset)
			}
		})
	}
}

// TestView_AcceptsWellFormedAllowlistIDs pins store-access FR-003's
// well-formed scenario: C06ABC123 and D06XYZ789 construct successfully.
func TestView_AcceptsWellFormedAllowlistIDs(t *testing.T) {
	s := openTestStore(t)
	view, err := s.View([]string{"C06ABC123", "D06XYZ789"})
	if err != nil {
		t.Fatalf("View([C06ABC123 D06XYZ789]) failed: %v", err)
	}
	if view == nil {
		t.Fatal("View([C06ABC123 D06XYZ789]) returned nil without an error")
	}
	if want := []string{"C06ABC123", "D06XYZ789"}; !reflect.DeepEqual(view.allowlist, want) {
		t.Errorf("view allowlist = %v, want %v", view.allowlist, want)
	}
}

// TestView_EmptyAllowlistMeansNothingAuthorized pins store-access FR-002:
// nil and empty allowlists construct a valid view — not an error — whose
// scoping predicate is always false with no bound arguments, so every
// query composing it returns zero rows.
func TestView_EmptyAllowlistMeansNothingAuthorized(t *testing.T) {
	s := openTestStore(t)
	for _, allowlist := range [][]string{nil, {}} {
		view, err := s.View(allowlist)
		if err != nil {
			t.Fatalf("View(%v) failed: %v", allowlist, err)
		}
		if len(view.allowlist) != 0 {
			t.Errorf("View(%v) allowlist = %v, want empty", allowlist, view.allowlist)
		}
		predicate, args := view.allowlistPredicate("messages.conversation_id")
		if predicate != "1 = 0" {
			t.Errorf("empty-allowlist predicate = %q, want %q", predicate, "1 = 0")
		}
		if len(args) != 0 {
			t.Errorf("empty-allowlist args = %v, want none", args)
		}
	}
}

// TestView_AllowlistPredicateBindsOnePlaceholderPerID pins store-access
// FR-004: the conversation restriction renders one ? per allowlisted ID
// with the IDs as bound arguments, and the SQL text never contains an ID.
func TestView_AllowlistPredicateBindsOnePlaceholderPerID(t *testing.T) {
	s := openTestStore(t)
	view, err := s.View([]string{"C06ABC123", "D06XYZ789"})
	if err != nil {
		t.Fatalf("construct view: %v", err)
	}
	predicate, args := view.allowlistPredicate("messages.conversation_id")
	if want := "messages.conversation_id IN (?, ?)"; predicate != want {
		t.Errorf("predicate = %q, want %q", predicate, want)
	}
	if want := []any{"C06ABC123", "D06XYZ789"}; !reflect.DeepEqual(args, want) {
		t.Errorf("args = %v, want %v", args, want)
	}
	for _, id := range []string{"C06ABC123", "D06XYZ789"} {
		if strings.Contains(predicate, id) {
			t.Errorf("predicate %q interpolates the ID %s instead of binding it", predicate, id)
		}
	}

	single, err := s.View([]string{"C06ABC123"})
	if err != nil {
		t.Fatalf("construct single-ID view: %v", err)
	}
	predicate, args = single.allowlistPredicate("conversations.id")
	if want := "conversations.id IN (?)"; predicate != want {
		t.Errorf("single-ID predicate = %q, want %q", predicate, want)
	}
	if want := []any{"C06ABC123"}; !reflect.DeepEqual(args, want) {
		t.Errorf("single-ID args = %v, want %v", args, want)
	}
}

// TestView_AllowlistIsSnapshot pins the snapshot guarantee: mutating the
// caller's slice after construction cannot change the view's
// authorization.
func TestView_AllowlistIsSnapshot(t *testing.T) {
	s := openTestStore(t)
	allowlist := []string{"C06ABC123", "D06XYZ789"}
	view, err := s.View(allowlist)
	if err != nil {
		t.Fatalf("construct view: %v", err)
	}
	allowlist[0] = "../raw"
	allowlist[1] = "C06EVIL999"
	predicate, args := view.allowlistPredicate("messages.conversation_id")
	if want := "messages.conversation_id IN (?, ?)"; predicate != want {
		t.Errorf("predicate after caller mutation = %q, want %q", predicate, want)
	}
	if want := []any{"C06ABC123", "D06XYZ789"}; !reflect.DeepEqual(args, want) {
		t.Errorf("args after caller mutation = %v, want the construction-time snapshot %v", args, want)
	}
}

// TestView_ClosedStoreFailsLoudly pins the closed-store rules: readDB
// resolves the store's handle while it is open, construction refuses a
// closed store, and a view held across Close fails its reads loudly
// rather than using a retired handle.
func TestView_ClosedStoreFailsLoudly(t *testing.T) {
	s := openTestStore(t)
	view, err := s.View([]string{"C06ABC123"})
	if err != nil {
		t.Fatalf("construct view: %v", err)
	}
	db, err := view.readDB("test read")
	if err != nil {
		t.Fatalf("readDB on an open store: %v", err)
	}
	if db != s.db {
		t.Error("readDB returned a handle other than the store's own")
	}
	if err := s.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}
	if _, err := s.View([]string{"C06ABC123"}); err == nil {
		t.Error("View on a closed store succeeded, want refusal")
	}
	if _, err := view.readDB("test read"); err == nil {
		t.Error("readDB after Close succeeded, want a closed-store error")
	} else if !strings.Contains(err.Error(), "store is closed") {
		t.Errorf("readDB error = %q, want it to name the closed store", err.Error())
	}
}

// TestView_ConstructsOnReadOnlyStore pins that views serve the read-only
// open mode the serving path (#30) uses: construction runs no SQL and no
// writes, so it succeeds on a mode=ro handle.
func TestView_ConstructsOnReadOnlyStore(t *testing.T) {
	path := filepath.Join(t.TempDir(), "read-only.db")
	s, err := Open(path)
	if err != nil {
		t.Fatalf("open writable store: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("close writable store: %v", err)
	}
	ro, err := OpenReadOnly(path)
	if err != nil {
		t.Fatalf("open read-only store: %v", err)
	}
	t.Cleanup(func() {
		if err := ro.Close(); err != nil {
			t.Errorf("close read-only store: %v", err)
		}
	})
	view, err := ro.View([]string{"C06ABC123"})
	if err != nil {
		t.Fatalf("construct view on read-only store: %v", err)
	}
	if _, err := view.readDB("test read"); err != nil {
		t.Errorf("readDB on read-only store: %v", err)
	}
}

// TestValidateFilterID_RejectsMalformedValues pins the shared filter
// validation (store-access FR-004): an empty filter means "no filter",
// well-formed IDs pass, and a malformed value fails with an error naming
// both the filter kind and the value, before any SQL runs.
func TestValidateFilterID_RejectsMalformedValues(t *testing.T) {
	tests := []struct {
		name    string
		kind    string
		id      string
		wantErr bool
	}{
		{"empty means no filter", "conversation", "", false},
		{"well-formed conversation id", "conversation", "C06ABC123", false},
		{"well-formed user id", "user", "U06ABC123", false},
		{"quote injection", "user", "x' OR '1'='1", true},
		{"path traversal", "conversation", "../raw", true},
		{"lowercase id", "user", "u06abc", true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := validateFilterID(test.kind, test.id)
			if !test.wantErr {
				if err != nil {
					t.Fatalf("validateFilterID(%q) failed: %v", test.id, err)
				}
				return
			}
			if err == nil {
				t.Fatalf("validateFilterID(%q) succeeded, want rejection", test.id)
			}
			if !strings.Contains(err.Error(), test.id) {
				t.Errorf("error %q does not name the invalid ID %q", err.Error(), test.id)
			}
			if !strings.Contains(err.Error(), test.kind) {
				t.Errorf("error %q does not name the filter kind %q", err.Error(), test.kind)
			}
		})
	}
}
