package collector

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jflowers/get-out/pkg/rawrecord"
	"github.com/jflowers/get-out/pkg/slackapi"
)

func TestConversationState_Validate(t *testing.T) {
	tests := []struct {
		name    string
		state   *ConversationState
		wantErr string // empty means Validate must return nil
	}{
		{
			name:  "ZeroValueIsFirstRun",
			state: &ConversationState{},
		},
		{
			name: "ValidFullState",
			state: &ConversationState{
				LastSeenTS: "1712150400.000100",
				LastSeenAt: "2026-12-04T12:00:00Z",
				Threads: map[string]string{
					"1712150300.000100": "1712150500.000300",
					"1712150400.000100": "1712150400.000200",
				},
			},
		},
		{
			name: "EmptyLastSeenTSIsValidFirstRun",
			state: &ConversationState{
				Threads: map[string]string{
					"1712150400.000100": "1712150400.000200",
				},
			},
		},
		{
			name: "LastSeenTSMissingFraction",
			state: &ConversationState{
				LastSeenTS: "1712150400",
			},
			wantErr: `last_seen_ts "1712150400" must match ^[0-9]+\.[0-9]+$`,
		},
		{
			name: "LastSeenTSGarbage",
			state: &ConversationState{
				LastSeenTS: "not-a-ts",
			},
			wantErr: `last_seen_ts "not-a-ts" must match ^[0-9]+\.[0-9]+$`,
		},
		{
			name: "ThreadKeyMalformed",
			state: &ConversationState{
				LastSeenTS: "1712150400.000100",
				Threads: map[string]string{
					"1712150400": "1712150400.000200",
				},
			},
			wantErr: `thread_ts "1712150400" must match ^[0-9]+\.[0-9]+$`,
		},
		{
			name: "ThreadValueMalformed",
			state: &ConversationState{
				LastSeenTS: "1712150400.000100",
				Threads: map[string]string{
					"1712150400.000100": "later",
				},
			},
			wantErr: `latest_reply_seen "later" for thread "1712150400.000100" must match ^[0-9]+\.[0-9]+$`,
		},
		{
			name:    "NilState",
			state:   nil,
			wantErr: "conversation state is nil",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.state.Validate()
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("Validate() = %q, want nil", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("Validate() = nil, want error %q", tt.wantErr)
			}
			if err.Error() != tt.wantErr {
				t.Errorf("Validate() = %q, want %q", err.Error(), tt.wantErr)
			}
		})
	}
}

func TestConversationState_ValidateDeterministicError(t *testing.T) {
	// A corrupt file must fail identically on every load, so validation
	// reports the lexicographically first offending thread key regardless
	// of Go's random map iteration order. The well-formed entry must not
	// stop the bad ones from being reported.
	state := &ConversationState{
		LastSeenTS: "1712150400.000100",
		Threads: map[string]string{
			"9999.0001": "9999.0002",
			"bbb.ts":    "1712150400.000200",
			"aaa.ts":    "1712150400.000200",
		},
	}
	const want = `thread_ts "aaa.ts" must match ^[0-9]+\.[0-9]+$`
	for i := 0; i < 25; i++ {
		err := state.Validate()
		if err == nil {
			t.Fatalf("Validate() = nil on iteration %d, want error %q", i, want)
		}
		if err.Error() != want {
			t.Fatalf("Validate() = %q on iteration %d, want %q", err.Error(), i, want)
		}
	}
}

func TestConversationState_JSONWireShape(t *testing.T) {
	// last_seen_ts carries no omitempty — the checkpoint key is always
	// present and self-describing on the wire — while last_seen_at and
	// threads are omitted when empty (data-model.md).
	zero, err := json.Marshal(&ConversationState{})
	if err != nil {
		t.Fatalf("marshal zero value: %v", err)
	}
	if got, want := string(zero), `{"last_seen_ts":""}`; got != want {
		t.Errorf("zero value marshals as %s, want %s", got, want)
	}

	full := &ConversationState{
		LastSeenTS: "1712150400.000100",
		LastSeenAt: "2026-12-04T12:00:00Z",
		Threads: map[string]string{
			"1712150400.000100": "1712150400.000200",
			"1712150300.000100": "1712150500.000300",
		},
	}
	data, err := json.Marshal(full)
	if err != nil {
		t.Fatalf("marshal full state: %v", err)
	}
	// encoding/json emits struct fields in declaration order and sorts
	// map keys, so the wire form is byte-stable.
	want := `{"last_seen_ts":"1712150400.000100","last_seen_at":"2026-12-04T12:00:00Z",` +
		`"threads":{"1712150300.000100":"1712150500.000300","1712150400.000100":"1712150400.000200"}}`
	if got := string(data); got != want {
		t.Errorf("full state marshals as %s, want %s", got, want)
	}

	var restored ConversationState
	if err := json.Unmarshal(data, &restored); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if restored.LastSeenTS != full.LastSeenTS {
		t.Errorf("round trip last_seen_ts = %q, want %q", restored.LastSeenTS, full.LastSeenTS)
	}
	if restored.LastSeenAt != full.LastSeenAt {
		t.Errorf("round trip last_seen_at = %q, want %q", restored.LastSeenAt, full.LastSeenAt)
	}
	if len(restored.Threads) != len(full.Threads) {
		t.Fatalf("round trip threads has %d entries, want %d", len(restored.Threads), len(full.Threads))
	}
	for ts, latest := range full.Threads {
		if got, ok := restored.Threads[ts]; !ok {
			t.Errorf("round trip threads missing entry %q", ts)
		} else if got != latest {
			t.Errorf("round trip threads[%q] = %q, want %q", ts, got, latest)
		}
	}
}

func TestThreadState_Validate(t *testing.T) {
	tests := []struct {
		name    string
		entry   ThreadState
		wantErr string
	}{
		{
			name:  "ValidEntry",
			entry: ThreadState{ThreadTS: "1712150400.000100", LatestReplySeen: "1712150400.000200"},
		},
		{
			name:  "EqualTimestampsValid",
			entry: ThreadState{ThreadTS: "1712150400.000100", LatestReplySeen: "1712150400.000100"},
		},
		{
			name:    "ThreadTSMissingFraction",
			entry:   ThreadState{ThreadTS: "1712150400", LatestReplySeen: "1712150400.000200"},
			wantErr: `thread_ts "1712150400" must match ^[0-9]+\.[0-9]+$`,
		},
		{
			name:    "LatestReplySeenEmpty",
			entry:   ThreadState{ThreadTS: "1712150400.000100"},
			wantErr: `latest_reply_seen "" for thread "1712150400.000100" must match ^[0-9]+\.[0-9]+$`,
		},
		{
			name:    "LatestReplySeenGarbage",
			entry:   ThreadState{ThreadTS: "1712150400.000100", LatestReplySeen: "soon"},
			wantErr: `latest_reply_seen "soon" for thread "1712150400.000100" must match ^[0-9]+\.[0-9]+$`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.entry.Validate()
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("Validate() = %q, want nil", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("Validate() = nil, want error %q", tt.wantErr)
			}
			if err.Error() != tt.wantErr {
				t.Errorf("Validate() = %q, want %q", err.Error(), tt.wantErr)
			}
		})
	}
}

func TestThreadState_JSONWireNames(t *testing.T) {
	// ThreadState itself is never a JSON object in collector-state.json —
	// the flat Threads map is the wire shape — but the tags pin the field
	// names data-model.md documents so the type and the spec cannot drift.
	data, err := json.Marshal(ThreadState{
		ThreadTS:        "1712150400.000100",
		LatestReplySeen: "1712150400.000200",
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	want := `{"thread_ts":"1712150400.000100","latest_reply_seen":"1712150400.000200"}`
	if got := string(data); got != want {
		t.Errorf("ThreadState marshals as %s, want %s", got, want)
	}
}

func TestUserState_Validate(t *testing.T) {
	tests := []struct {
		name    string
		state   UserState
		wantErr string
	}{
		{name: "NilIsValid", state: nil},
		{name: "EmptyIsValid", state: UserState{}},
		{
			name: "ValidIDs",
			state: UserState{
				"U012ABCDE": 1712150400,
				"U098ZABCD": 1712140000,
			},
		},
		{
			name:    "LowercasePrefixRejected",
			state:   UserState{"u012abcde": 1},
			wantErr: `user id "u012abcde" must match ^U[A-Z0-9]+$`,
		},
		{
			name:    "ConversationPrefixRejected",
			state:   UserState{"C012ABC34D": 1},
			wantErr: `user id "C012ABC34D" must match ^U[A-Z0-9]+$`,
		},
		{
			name:    "EmptyIDRejected",
			state:   UserState{"": 1},
			wantErr: `user id "" must match ^U[A-Z0-9]+$`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.state.Validate()
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("Validate() = %q, want nil", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("Validate() = nil, want error %q", tt.wantErr)
			}
			if err.Error() != tt.wantErr {
				t.Errorf("Validate() = %q, want %q", err.Error(), tt.wantErr)
			}
		})
	}
}

func TestUserState_JSONWireShape(t *testing.T) {
	state := UserState{"U098ZABCD": 1712140000, "U012ABCDE": 1712150400}
	data, err := json.Marshal(state)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	// Values are Unix-second integers from users.info updated, and
	// encoding/json sorts map keys so the wire form is byte-stable.
	want := `{"U012ABCDE":1712150400,"U098ZABCD":1712140000}`
	if got := string(data); got != want {
		t.Errorf("UserState marshals as %s, want %s", got, want)
	}

	var restored UserState
	if err := json.Unmarshal(data, &restored); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got := restored["U012ABCDE"]; got != 1712150400 {
		t.Errorf("round trip U012ABCDE = %d, want 1712150400", got)
	}
	if got := restored["U098ZABCD"]; got != 1712140000 {
		t.Errorf("round trip U098ZABCD = %d, want 1712140000", got)
	}
}

func TestIsConversationKey(t *testing.T) {
	tests := []struct {
		name string
		key  string
		want bool
	}{
		{name: "Channel", key: "C012ABC34D", want: true},
		{name: "DirectMessage", key: "D012ABC34D", want: true},
		{name: "Group", key: "G024BE89L", want: true},
		{name: "WPrefix", key: "W012A9BCDE", want: true},
		{name: "MinimumShape", key: "C1", want: true},
		{name: "ReservedUsersKey", key: "users", want: false},
		{name: "UserIDIsNotConversation", key: "U012ABCDE", want: false},
		{name: "Lowercase", key: "c012abc34d", want: false},
		{name: "WrongPrefix", key: "X012ABC34D", want: false},
		{name: "PrefixAlone", key: "C", want: false},
		{name: "NoPrefix", key: "012ABC34D", want: false},
		{name: "EmbeddedSpace", key: "C012 ABC34D", want: false},
		{name: "Empty", key: "", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := IsConversationKey(tt.key); got != tt.want {
				t.Errorf("IsConversationKey(%q) = %v, want %v", tt.key, got, tt.want)
			}
		})
	}
}

func TestIsValidSlackTS(t *testing.T) {
	tests := []struct {
		ts   string
		want bool
	}{
		{"1712150400.000100", true},
		{"0.0", true},
		{"1712150400", false},          // no fraction
		{".000100", false},             // no seconds
		{"1712150400.", false},         // empty fraction
		{"1712.1504.00", false},        // two dots
		{"1712150400.0001a0", false},   // non-digit in fraction
		{" 1712150400.000100", false},  // leading space
		{"1712150400.000100\n", false}, // trailing newline
		{"", false},
	}

	for _, tt := range tests {
		if got := isValidSlackTS(tt.ts); got != tt.want {
			t.Errorf("isValidSlackTS(%q) = %v, want %v", tt.ts, got, tt.want)
		}
	}
}

func TestCollectorState_MarshalFlattensIntoOneObject(t *testing.T) {
	tests := []struct {
		name  string
		state *CollectorState
		want  string
	}{
		{
			name:  "ZeroValueMarshalsEmptyObject",
			state: &CollectorState{},
			want:  `{}`,
		},
		{
			name: "EmptyUsersKeyOmitted",
			state: &CollectorState{
				Conversations: map[string]*ConversationState{
					"C012ABC34D": {LastSeenTS: "1712150400.000100"},
				},
			},
			want: `{"C012ABC34D":{"last_seen_ts":"1712150400.000100"}}`,
		},
		{
			name: "ConversationsAndUsersShareOneFlatObject",
			state: &CollectorState{
				Conversations: map[string]*ConversationState{
					"C012ABC34D": {
						LastSeenTS: "1712150400.000100",
						LastSeenAt: "2026-12-04T12:00:00Z",
						Threads: map[string]string{
							"1712150400.000100": "1712150400.000200",
						},
					},
					"D012ABC34D": {LastSeenTS: "1712150300.000100"},
				},
				Users: UserState{"U012ABCDE": 1712150400},
			},
			// Conversation checkpoints are top-level keys, Users folds
			// into the reserved "users" key (FR-012, research Decision 1),
			// and encoding/json sorts map keys so the flat object is
			// byte-stable.
			want: `{"C012ABC34D":{"last_seen_ts":"1712150400.000100","last_seen_at":"2026-12-04T12:00:00Z","threads":{"1712150400.000100":"1712150400.000200"}},"D012ABC34D":{"last_seen_ts":"1712150300.000100"},"users":{"U012ABCDE":1712150400}}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data, err := json.Marshal(tt.state)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			if got := string(data); got != tt.want {
				t.Errorf("state marshals as %s, want %s", got, tt.want)
			}
		})
	}
}

func TestCollectorState_MarshalRejectsInvalidState(t *testing.T) {
	// MarshalJSON validates first: an invalid state must fail the save
	// rather than persist a file the loader would reject — the data-model
	// rule that malformed values are never persisted.
	tests := []struct {
		name    string
		state   *CollectorState
		wantErr string
	}{
		{
			name: "NonConversationKey",
			state: &CollectorState{
				Conversations: map[string]*ConversationState{
					"X012ABC34D": {LastSeenTS: "1712150400.000100"},
				},
			},
			wantErr: `marshaling collector state: conversation key "X012ABC34D" must match ^[CDGW][A-Z0-9]+$`,
		},
		{
			name: "ReservedUsersKeyAsConversation",
			state: &CollectorState{
				Conversations: map[string]*ConversationState{
					"users": {LastSeenTS: "1712150400.000100"},
				},
			},
			wantErr: `marshaling collector state: conversation key "users" collides with the reserved "users" key`,
		},
		{
			name: "MalformedLastSeenTS",
			state: &CollectorState{
				Conversations: map[string]*ConversationState{
					"C012ABC34D": {LastSeenTS: "1712150400"},
				},
			},
			wantErr: `marshaling collector state: conversation "C012ABC34D": last_seen_ts "1712150400" must match ^[0-9]+\.[0-9]+$`,
		},
		{
			name: "MalformedThreadValue",
			state: &CollectorState{
				Conversations: map[string]*ConversationState{
					"C012ABC34D": {
						LastSeenTS: "1712150400.000100",
						Threads:    map[string]string{"1712150400.000100": "later"},
					},
				},
			},
			wantErr: `marshaling collector state: conversation "C012ABC34D": latest_reply_seen "later" for thread "1712150400.000100" must match ^[0-9]+\.[0-9]+$`,
		},
		{
			name: "MalformedUserID",
			state: &CollectorState{
				Users: UserState{"c012abc34": 1},
			},
			wantErr: `marshaling collector state: users: user id "c012abc34" must match ^U[A-Z0-9]+$`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Call MarshalJSON directly: json.Marshal wraps a custom
			// marshaler's error in its own prefix, and the method's own
			// message is the contract. The happy-path tests above prove
			// json.Marshal routes through this method.
			data, err := tt.state.MarshalJSON()
			if err == nil {
				t.Fatalf("MarshalJSON() = %s, want error %q", data, tt.wantErr)
			}
			if err.Error() != tt.wantErr {
				t.Errorf("MarshalJSON() error = %q, want %q", err.Error(), tt.wantErr)
			}
		})
	}
}

func TestCollectorState_UnmarshalPartitionsFlatObject(t *testing.T) {
	data := []byte(`{
		"C012ABC34D": {"last_seen_ts": "1712150400.000100", "threads": {"1712150400.000100": "1712150400.000200"}},
		"G024BE89L": {"last_seen_ts": "1712150300.000100"},
		"users": {"U012ABCDE": 1712150400}
	}`)
	var state CollectorState
	if err := json.Unmarshal(data, &state); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(state.Conversations) != 2 {
		t.Fatalf("Conversations has %d entries, want 2", len(state.Conversations))
	}
	cs, ok := state.Conversations["C012ABC34D"]
	if !ok {
		t.Fatalf("Conversations missing C012ABC34D")
	}
	if cs.LastSeenTS != "1712150400.000100" {
		t.Errorf("C012ABC34D last_seen_ts = %q, want %q", cs.LastSeenTS, "1712150400.000100")
	}
	if got := cs.Threads["1712150400.000100"]; got != "1712150400.000200" {
		t.Errorf("C012ABC34D threads[1712150400.000100] = %q, want %q", got, "1712150400.000200")
	}
	if got := state.Conversations["G024BE89L"].LastSeenTS; got != "1712150300.000100" {
		t.Errorf("G024BE89L last_seen_ts = %q, want %q", got, "1712150300.000100")
	}
	if got := state.Users["U012ABCDE"]; got != 1712150400 {
		t.Errorf("Users[U012ABCDE] = %d, want 1712150400", got)
	}

	// An empty file object is the first-run state: the partition step
	// always returns a ready-to-use (non-nil, empty) Conversations map,
	// while Users stays nil when the reserved key is absent — mirroring
	// marshal's omit-while-empty behavior.
	var empty CollectorState
	if err := json.Unmarshal([]byte(`{}`), &empty); err != nil {
		t.Fatalf("unmarshal empty object: %v", err)
	}
	if empty.Conversations == nil || len(empty.Conversations) != 0 {
		t.Errorf("empty object decoded Conversations to %#v, want non-nil empty map", empty.Conversations)
	}
	if empty.Users != nil {
		t.Errorf("empty object decoded Users to %#v, want nil", empty.Users)
	}
	var noUsers CollectorState
	if err := json.Unmarshal([]byte(`{"C012ABC34D": {"last_seen_ts": "1712150400.000100"}}`), &noUsers); err != nil {
		t.Fatalf("unmarshal without users key: %v", err)
	}
	if noUsers.Users != nil {
		t.Errorf("Users = %#v, want nil when the reserved key is absent", noUsers.Users)
	}
}

func TestCollectorState_UnmarshalFailsFastOnCorruptInput(t *testing.T) {
	// Every malformed input fails the file as corrupt, naming the
	// offending key — never a silent repair (data-model.md, Validation
	// Rules).
	tests := []struct {
		name    string
		data    string
		wantErr string
	}{
		{
			name:    "NullTopLevel",
			data:    `null`,
			wantErr: `collector state must be a JSON object`,
		},
		{
			name:    "ArrayTopLevel",
			data:    `[]`,
			wantErr: `collector state must be a JSON object`,
		},
		{
			name:    "ScalarTopLevel",
			data:    `"nope"`,
			wantErr: `collector state must be a JSON object`,
		},
		{
			// json.Unmarshal syntax-checks the whole document before it
			// dispatches to UnmarshalJSON, so truncated input surfaces the
			// stdlib error, not the method's own wrap.
			name:    "EmptyInput",
			data:    ``,
			wantErr: `unexpected end of JSON input`,
		},
		{
			name:    "TrailingGarbage",
			data:    `{} x`,
			wantErr: `invalid character 'x' after top-level value`,
		},
		{
			name:    "UnknownTopLevelKey",
			data:    `{"foo": {}}`,
			wantErr: `top-level key "foo" is neither a conversation ID matching ^[CDGW][A-Z0-9]+$ nor the reserved "users" key`,
		},
		{
			name:    "LowercaseConversationKey",
			data:    `{"c012abc34d": {}}`,
			wantErr: `top-level key "c012abc34d" is neither a conversation ID matching ^[CDGW][A-Z0-9]+$ nor the reserved "users" key`,
		},
		{
			name:    "UserIDAsTopLevelKey",
			data:    `{"U012ABCDE": {}}`,
			wantErr: `top-level key "U012ABCDE" is neither a conversation ID matching ^[CDGW][A-Z0-9]+$ nor the reserved "users" key`,
		},
		{
			name:    "NullConversationEntry",
			data:    `{"C012ABC34D": null}`,
			wantErr: `conversation "C012ABC34D" must hold an object, got null`,
		},
		{
			name:    "NullUsersEntry",
			data:    `{"users": null}`,
			wantErr: `reserved "users" key must hold an object, got null`,
		},
		{
			name:    "MalformedLastSeenTS",
			data:    `{"C012ABC34D": {"last_seen_ts": "1712150400"}}`,
			wantErr: `invalid collector state: conversation "C012ABC34D": last_seen_ts "1712150400" must match ^[0-9]+\.[0-9]+$`,
		},
		{
			name:    "MalformedThreadKey",
			data:    `{"C012ABC34D": {"last_seen_ts": "1712150400.000100", "threads": {"1712150400": "1712150400.000200"}}}`,
			wantErr: `invalid collector state: conversation "C012ABC34D": thread_ts "1712150400" must match ^[0-9]+\.[0-9]+$`,
		},
		{
			name:    "MalformedUserID",
			data:    `{"users": {"u012abcde": 1}}`,
			wantErr: `invalid collector state: users: user id "u012abcde" must match ^U[A-Z0-9]+$`,
		},
		{
			name:    "WrongTypeForLastSeenTS",
			data:    `{"C012ABC34D": {"last_seen_ts": 123}}`,
			wantErr: `decoding conversation "C012ABC34D": json: cannot unmarshal number into Go struct field ConversationState.last_seen_ts of type string`,
		},
		{
			name:    "WrongTypeForUsers",
			data:    `{"users": 5}`,
			wantErr: `decoding users: json: cannot unmarshal number into Go value of type collector.UserState`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var state CollectorState
			err := json.Unmarshal([]byte(tt.data), &state)
			if err == nil {
				t.Fatalf("unmarshal = nil, want error %q", tt.wantErr)
			}
			if err.Error() != tt.wantErr {
				t.Errorf("unmarshal error = %q, want %q", err.Error(), tt.wantErr)
			}
		})
	}
}

func TestCollectorState_UnmarshalWrapsParseErrors(t *testing.T) {
	// Called directly (not through json.Unmarshal, which syntax-checks
	// the whole document first), a truncated object still fails fast and
	// the method wraps the parse error with its own context.
	var state CollectorState
	err := state.UnmarshalJSON([]byte(`{"C012ABC34D": `))
	if err == nil {
		t.Fatalf("UnmarshalJSON() = nil, want parse error")
	}
	want := `parsing collector state: unexpected end of JSON input`
	if err.Error() != want {
		t.Errorf("UnmarshalJSON() error = %q, want %q", err.Error(), want)
	}
}

func TestCollectorState_UnmarshalLeavesReceiverUntouchedOnCorruptInput(t *testing.T) {
	// A corrupt file must fail without partially mutating in-memory state:
	// the receiver keeps its pre-load contents so a failed load can never
	// masquerade as an empty or merged state.
	state := &CollectorState{
		Conversations: map[string]*ConversationState{
			"C012ABC34D": {LastSeenTS: "1712150400.000100"},
		},
		Users: UserState{"U012ABCDE": 1712150400},
	}
	corrupt := []byte(`{"D012ABC34D": {"last_seen_ts": "1712150300.000100"}, "bad key": {}}`)
	if err := json.Unmarshal(corrupt, state); err == nil {
		t.Fatalf("unmarshal corrupt data = nil, want error")
	}
	if len(state.Conversations) != 1 {
		t.Fatalf("Conversations has %d entries after failed load, want 1", len(state.Conversations))
	}
	if got := state.Conversations["C012ABC34D"].LastSeenTS; got != "1712150400.000100" {
		t.Errorf("C012ABC34D last_seen_ts = %q after failed load, want %q", got, "1712150400.000100")
	}
	if _, ok := state.Conversations["D012ABC34D"]; ok {
		t.Errorf("Conversations contains D012ABC34D from the corrupt file; receiver was mutated")
	}
	if got := state.Users["U012ABCDE"]; got != 1712150400 {
		t.Errorf("Users[U012ABCDE] = %d after failed load, want 1712150400", got)
	}
}

func TestCollectorState_UnmarshalDeterministicError(t *testing.T) {
	// A corrupt file must fail identically on every load: with two invalid
	// top-level keys, the lexicographically first is reported regardless of
	// Go's random map iteration order.
	data := []byte(`{"zzz": {}, "aaa": {}}`)
	want := `top-level key "aaa" is neither a conversation ID matching ^[CDGW][A-Z0-9]+$ nor the reserved "users" key`
	for i := 0; i < 25; i++ {
		var state CollectorState
		err := json.Unmarshal(data, &state)
		if err == nil {
			t.Fatalf("unmarshal = nil on iteration %d, want error %q", i, want)
		}
		if err.Error() != want {
			t.Fatalf("unmarshal error = %q on iteration %d, want %q", err.Error(), i, want)
		}
	}
}

func TestCollectorState_JSONRoundTrip(t *testing.T) {
	state := &CollectorState{
		Conversations: map[string]*ConversationState{
			"C012ABC34D": {
				LastSeenTS: "1712150400.000100",
				LastSeenAt: "2026-12-04T12:00:00Z",
				Threads: map[string]string{
					"1712150400.000100": "1712150400.000200",
					"1712150300.000100": "1712150500.000300",
				},
			},
			"W012A9BCDE": {LastSeenTS: "1712150200.000100"},
		},
		Users: UserState{"U012ABCDE": 1712150400, "U098ZABCD": 1712140000},
	}
	data, err := json.Marshal(state)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var restored CollectorState
	if err := json.Unmarshal(data, &restored); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(restored.Conversations) != 2 {
		t.Fatalf("round trip Conversations has %d entries, want 2", len(restored.Conversations))
	}
	cs := restored.Conversations["C012ABC34D"]
	if cs == nil {
		t.Fatalf("round trip missing C012ABC34D")
	}
	if cs.LastSeenTS != "1712150400.000100" || cs.LastSeenAt != "2026-12-04T12:00:00Z" {
		t.Errorf("round trip C012ABC34D = {LastSeenTS: %q, LastSeenAt: %q}, want unchanged", cs.LastSeenTS, cs.LastSeenAt)
	}
	if len(cs.Threads) != 2 {
		t.Fatalf("round trip C012ABC34D threads has %d entries, want 2", len(cs.Threads))
	}
	for ts, latest := range state.Conversations["C012ABC34D"].Threads {
		if got, ok := cs.Threads[ts]; !ok {
			t.Errorf("round trip threads missing entry %q", ts)
		} else if got != latest {
			t.Errorf("round trip threads[%q] = %q, want %q", ts, got, latest)
		}
	}
	if got := restored.Conversations["W012A9BCDE"].LastSeenTS; got != "1712150200.000100" {
		t.Errorf("round trip W012A9BCDE last_seen_ts = %q, want %q", got, "1712150200.000100")
	}
	if len(restored.Users) != 2 {
		t.Fatalf("round trip Users has %d entries, want 2", len(restored.Users))
	}
	for id, updated := range state.Users {
		if got, ok := restored.Users[id]; !ok {
			t.Errorf("round trip Users missing %q", id)
		} else if got != updated {
			t.Errorf("round trip Users[%q] = %d, want %d", id, got, updated)
		}
	}
	// What marshals must load back and re-marshal byte-equal — the
	// round-trip guarantee behind "never persist what the loader rejects".
	again, err := json.Marshal(&restored)
	if err != nil {
		t.Fatalf("re-marshal: %v", err)
	}
	if string(again) != string(data) {
		t.Errorf("re-marshal = %s, want %s", again, data)
	}
}

// TestPromoteConversation_NeverMovesLastSeenTSBackward pins the
// data-model validation rule "ConversationState.LastSeenTS must not
// move backward — staging compares and only promotes the greatest seen
// in the run" at the promotion boundary itself (T045): whatever
// candidate a caller stages, the merge keeps the stored checkpoint at
// the greatest ts it has ever accepted. The walks already report only
// past-checkpoint candidates, so the guard is defense in depth — but it
// is the guard, not the callers' convention, that upholds the
// invariant, the same way the thread merge's >= comparison upholds it
// for Threads. LastSeenAt follows the same discipline because it
// documents itself as stamped "when LastSeenTS last advanced": no
// advancement, no re-stamp.
func TestPromoteConversation_NeverMovesLastSeenTSBackward(t *testing.T) {
	state := &CollectorState{Conversations: make(map[string]*ConversationState)}

	// First promotion: an entry with no checkpoint admits any candidate
	// — the first successful emission creates it.
	state.promoteConversation("C012ABC34D", "1712150400.000200", "2026-12-04T00:00:02Z", nil)
	entry := state.Conversations["C012ABC34D"]
	if entry == nil {
		t.Fatal("promotion created no entry for C012ABC34D")
	}
	if got, want := entry.LastSeenTS, "1712150400.000200"; got != want {
		t.Fatalf("first promotion LastSeenTS = %q, want %q", got, want)
	}
	if got, want := entry.LastSeenAt, "2026-12-04T00:00:02Z"; got != want {
		t.Fatalf("first promotion LastSeenAt = %q, want %q", got, want)
	}

	// A lower candidate is rejected outright: the checkpoint did not
	// advance, so neither LastSeenTS nor LastSeenAt moves.
	state.promoteConversation("C012ABC34D", "1712150300.000100", "2026-12-04T00:00:03Z", nil)
	if got, want := entry.LastSeenTS, "1712150400.000200"; got != want {
		t.Errorf("LastSeenTS after lower candidate = %q, want %q (a stale candidate must not rewind the checkpoint)", got, want)
	}
	if got, want := entry.LastSeenAt, "2026-12-04T00:00:02Z"; got != want {
		t.Errorf("LastSeenAt after lower candidate = %q, want %q (no advancement, no re-stamp)", got, want)
	}

	// An equal candidate is not an advancement either.
	state.promoteConversation("C012ABC34D", "1712150400.000200", "2026-12-04T00:00:04Z", nil)
	if got, want := entry.LastSeenTS, "1712150400.000200"; got != want {
		t.Errorf("LastSeenTS after equal candidate = %q, want %q", got, want)
	}
	if got, want := entry.LastSeenAt, "2026-12-04T00:00:02Z"; got != want {
		t.Errorf("LastSeenAt after equal candidate = %q, want %q (an equal ts is not an advancement)", got, want)
	}

	// A greater candidate advances the checkpoint and re-stamps.
	state.promoteConversation("C012ABC34D", "1712150400.000300", "2026-12-04T00:00:05Z", nil)
	if got, want := entry.LastSeenTS, "1712150400.000300"; got != want {
		t.Errorf("LastSeenTS after greater candidate = %q, want %q", got, want)
	}
	if got, want := entry.LastSeenAt, "2026-12-04T00:00:05Z"; got != want {
		t.Errorf("LastSeenAt after greater candidate = %q, want %q", got, want)
	}

	// Out-of-order promotions keep the greatest: after the .000300
	// promotion above, a .000250 candidate leaves the checkpoint where
	// the greater promotion put it.
	state.promoteConversation("C012ABC34D", "1712150400.000250", "2026-12-04T00:00:06Z", nil)
	if got, want := entry.LastSeenTS, "1712150400.000300"; got != want {
		t.Errorf("LastSeenTS after out-of-order candidate = %q, want %q (promotion keeps the greatest seen in the run)", got, want)
	}

	// An empty candidate is the thread-only walk — a late reply that
	// arrived before the stored checkpoint: the checkpoint stays
	// untouched while the staged threads still merge.
	state.promoteConversation("C012ABC34D", "", "2026-12-04T00:00:07Z", map[string]string{
		"1712150200.000100": "1712150350.000100",
	})
	if got, want := entry.LastSeenTS, "1712150400.000300"; got != want {
		t.Errorf("LastSeenTS after empty candidate = %q, want %q (a thread-only walk leaves the checkpoint)", got, want)
	}
	if got, want := entry.LastSeenAt, "2026-12-04T00:00:05Z"; got != want {
		t.Errorf("LastSeenAt after empty candidate = %q, want %q", got, want)
	}
	if got, want := entry.Threads["1712150200.000100"], "1712150350.000100"; got != want {
		t.Errorf("Threads[1712150200.000100] = %q, want %q (thread staging merges independently of the checkpoint)", got, want)
	}

	// The thread merge never moves backward either — the same rule for
	// Threads entries: a lower staged value cannot rewind a thread's
	// latest_reply.
	state.promoteConversation("C012ABC34D", "", "2026-12-04T00:00:08Z", map[string]string{
		"1712150200.000100": "1712150300.000100",
	})
	if got, want := entry.Threads["1712150200.000100"], "1712150350.000100"; got != want {
		t.Errorf("Threads[1712150200.000100] after lower staged value = %q, want %q (threads never move backward)", got, want)
	}

	// Every merged value stayed well-formed, so the hardened state
	// still passes the validation both JSON boundaries run.
	if err := state.Validate(); err != nil {
		t.Errorf("Validate() after promotions = %v, want nil", err)
	}
}

func TestMemoryStateStore_LoadBeforeSaveReturnsFirstRunState(t *testing.T) {
	// The double mirrors FileStateStore's missing-file branch exactly:
	// before any save, Load returns the first-run state — a ready-to-use
	// empty Conversations map and no Users — so a test that seeds nothing
	// observes the same starting point a fresh config directory would give
	// the collector, and no save has been counted.
	store := &MemoryStateStore{}
	state, err := store.Load()
	if err != nil {
		t.Fatalf("Load() error = %v, want nil", err)
	}
	if state == nil {
		t.Fatal("Load() = nil state, want non-nil")
	}
	if state.Conversations == nil || len(state.Conversations) != 0 {
		t.Errorf("Conversations = %#v, want non-nil empty map", state.Conversations)
	}
	if state.Users != nil {
		t.Errorf("Users = %#v, want nil", state.Users)
	}
	if store.Writes != 0 {
		t.Errorf("Writes = %d before any save, want 0", store.Writes)
	}
}

func TestMemoryStateStore_SaveThenLoadRoundTrips(t *testing.T) {
	// What Save snapshots, Load hands back with the same wire form: the
	// double holds the partitioned maps exactly as saved, so a test
	// seeding state through Save observes the same values — and the same
	// marshaled bytes — the collector would read back from the file
	// (FR-012).
	store := &MemoryStateStore{}
	seed := &CollectorState{
		Conversations: map[string]*ConversationState{
			"C012ABC34D": {
				LastSeenTS: "1712150400.000100",
				LastSeenAt: "2026-12-04T12:00:00Z",
				Threads: map[string]string{
					"1712150400.000100": "1712150400.000200",
					"1712150300.000100": "1712150500.000300",
				},
			},
			"D012ABC34D": {LastSeenTS: "1712150300.000100"},
		},
		Users: UserState{"U012ABCDE": 1712150400},
	}
	if err := store.Save(seed); err != nil {
		t.Fatalf("Save() error = %v, want nil", err)
	}

	loaded, err := store.Load()
	if err != nil {
		t.Fatalf("Load() error = %v, want nil", err)
	}
	if len(loaded.Conversations) != 2 {
		t.Fatalf("Conversations has %d entries, want 2", len(loaded.Conversations))
	}
	cs, ok := loaded.Conversations["C012ABC34D"]
	if !ok {
		t.Fatal("Conversations missing C012ABC34D")
	}
	if cs.LastSeenTS != "1712150400.000100" || cs.LastSeenAt != "2026-12-04T12:00:00Z" {
		t.Errorf("C012ABC34D = {LastSeenTS: %q, LastSeenAt: %q}, want the seeded values", cs.LastSeenTS, cs.LastSeenAt)
	}
	if len(cs.Threads) != 2 {
		t.Fatalf("C012ABC34D threads has %d entries, want 2", len(cs.Threads))
	}
	for ts, latest := range seed.Conversations["C012ABC34D"].Threads {
		if got, ok := cs.Threads[ts]; !ok {
			t.Errorf("threads missing entry %q", ts)
		} else if got != latest {
			t.Errorf("threads[%q] = %q, want %q", ts, got, latest)
		}
	}
	if got := loaded.Conversations["D012ABC34D"].LastSeenTS; got != "1712150300.000100" {
		t.Errorf("D012ABC34D last_seen_ts = %q, want %q", got, "1712150300.000100")
	}
	if got := loaded.Users["U012ABCDE"]; got != 1712150400 {
		t.Errorf("Users[U012ABCDE] = %d, want 1712150400", got)
	}
	if store.Writes != 1 {
		t.Errorf("Writes = %d after one save, want 1", store.Writes)
	}

	// The loaded state marshals byte-equal to the seed — the comparison a
	// byte-equal state assertion (SC-002) performs against the file.
	seedBytes, err := json.Marshal(seed)
	if err != nil {
		t.Fatalf("marshal seed: %v", err)
	}
	loadedBytes, err := json.Marshal(loaded)
	if err != nil {
		t.Fatalf("marshal loaded: %v", err)
	}
	if string(loadedBytes) != string(seedBytes) {
		t.Errorf("loaded state marshals as %s, want %s", loadedBytes, seedBytes)
	}
}

func TestMemoryStateStore_WritesCountsSuccessfulSaves(t *testing.T) {
	// Writes is the observable the SC-002 re-run asserts on: it advances
	// once per successful Save and not at all for a rejected one, so a
	// test capturing Writes before a run proves Save was never invoked by
	// capturing it again after (FR-019, tasks.md T025).
	store := &MemoryStateStore{}
	for i := 1; i <= 3; i++ {
		if err := store.Save(&CollectorState{}); err != nil {
			t.Fatalf("Save() #%d error = %v, want nil", i, err)
		}
		if store.Writes != i {
			t.Errorf("Writes = %d after %d successful saves, want %d", store.Writes, i, i)
		}
	}
	if err := store.Save(nil); err == nil {
		t.Fatal("Save(nil) = nil, want error")
	}
	if store.Writes != 3 {
		t.Errorf("Writes = %d after a rejected save, want 3", store.Writes)
	}
}

func TestMemoryStateStore_SaveRejectsInvalidStateWithoutCounting(t *testing.T) {
	// Save admits only states the file loader would accept (data-model.md:
	// never persist what the loader rejects), and a rejected save is not a
	// write: Writes stays put and the previously stored snapshot is left
	// undisturbed — the in-memory form of a temp-file write that never
	// reached the rename (FR-014).
	store := &MemoryStateStore{}
	if err := store.Save(&CollectorState{
		Conversations: map[string]*ConversationState{
			"C012ABC34D": {LastSeenTS: "1712150400.000100"},
		},
	}); err != nil {
		t.Fatalf("seeding Save() error = %v, want nil", err)
	}
	tests := []struct {
		name    string
		state   *CollectorState
		wantErr string
	}{
		{
			name:    "NilState",
			state:   nil,
			wantErr: "saving collector state: state is nil",
		},
		{
			name: "MalformedLastSeenTS",
			state: &CollectorState{
				Conversations: map[string]*ConversationState{
					"C012ABC34D": {LastSeenTS: "1712150400"},
				},
			},
			wantErr: `saving collector state: conversation "C012ABC34D": last_seen_ts "1712150400" must match ^[0-9]+\.[0-9]+$`,
		},
		{
			name:    "MalformedUserID",
			state:   &CollectorState{Users: UserState{"c012abc34": 1}},
			wantErr: `saving collector state: users: user id "c012abc34" must match ^U[A-Z0-9]+$`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := store.Save(tt.state)
			if err == nil {
				t.Fatalf("Save() = nil, want error %q", tt.wantErr)
			}
			if err.Error() != tt.wantErr {
				t.Errorf("Save() error = %q, want %q", err.Error(), tt.wantErr)
			}
			if store.Writes != 1 {
				t.Errorf("Writes = %d after rejected save, want 1 (only the seed)", store.Writes)
			}
			loaded, err := store.Load()
			if err != nil {
				t.Fatalf("Load() after rejected save error = %v, want nil", err)
			}
			if got := loaded.Conversations["C012ABC34D"].LastSeenTS; got != "1712150400.000100" {
				t.Errorf("stored C012ABC34D last_seen_ts = %q after rejected save, want the seeded value", got)
			}
		})
	}
}

func TestMemoryStateStore_LoadReturnsIndependentCopy(t *testing.T) {
	// The double must model a file, not a shared reference: mutating the
	// state Load returns — including nested conversation entries and their
	// thread maps — must not leak into the store, or a before/after Load
	// comparison could not prove the collector left state untouched. This
	// is the property behind SC-002's in-memory byte-equal assertion.
	store := &MemoryStateStore{}
	if err := store.Save(&CollectorState{
		Conversations: map[string]*ConversationState{
			"C012ABC34D": {
				LastSeenTS: "1712150400.000100",
				Threads:    map[string]string{"1712150400.000100": "1712150400.000200"},
			},
		},
		Users: UserState{"U012ABCDE": 1712150400},
	}); err != nil {
		t.Fatalf("Save() error = %v, want nil", err)
	}

	before, err := store.Load()
	if err != nil {
		t.Fatalf("Load() error = %v, want nil", err)
	}
	beforeBytes, err := json.Marshal(before)
	if err != nil {
		t.Fatalf("marshal before: %v", err)
	}

	// Simulate everything a collector run might do to loaded state without
	// saving: rewrite fields, mutate a nested thread entry, add and drop
	// map entries, and touch the user map. None of it may reach the store.
	before.Conversations["C012ABC34D"].LastSeenTS = "1712159999.999999"
	before.Conversations["C012ABC34D"].Threads["1712150400.000100"] = "9999999999.999999"
	before.Users["U012ABCDE"] = 9999999999
	before.Conversations["D012ABC34D"] = &ConversationState{LastSeenTS: "1712150300.000100"}
	delete(before.Conversations, "C012ABC34D")

	after, err := store.Load()
	if err != nil {
		t.Fatalf("Load() error = %v, want nil", err)
	}
	if store.Writes != 1 {
		t.Errorf("Writes = %d after mutating a loaded copy, want 1", store.Writes)
	}
	afterBytes, err := json.Marshal(after)
	if err != nil {
		t.Fatalf("marshal after: %v", err)
	}
	if string(afterBytes) != string(beforeBytes) {
		t.Errorf("state changed across an unsaved mutation: after = %s, want %s", afterBytes, beforeBytes)
	}
}

func TestMemoryStateStore_SaveSnapshotsCallerState(t *testing.T) {
	// The snapshot half of the file model: once Save returns, the store
	// holds the state as saved, and later mutations of the caller's object
	// — the collector keeps staging into its working copy after a save —
	// must not rewrite it, the in-memory analogue of a completed atomic
	// write (FR-014).
	store := &MemoryStateStore{}
	state := &CollectorState{
		Conversations: map[string]*ConversationState{
			"C012ABC34D": {
				LastSeenTS: "1712150400.000100",
				Threads:    map[string]string{"1712150400.000100": "1712150400.000200"},
			},
		},
		Users: UserState{"U012ABCDE": 1712150400},
	}
	if err := store.Save(state); err != nil {
		t.Fatalf("Save() error = %v, want nil", err)
	}

	// Mutate the caller's state after the save, in every nested layer.
	state.Conversations["C012ABC34D"].LastSeenTS = "1712159999.999999"
	state.Conversations["C012ABC34D"].Threads["1712150400.000100"] = "9999999999.999999"
	state.Users["U012ABCDE"] = 9999999999
	state.Conversations["D012ABC34D"] = &ConversationState{LastSeenTS: "1712150300.000100"}

	loaded, err := store.Load()
	if err != nil {
		t.Fatalf("Load() error = %v, want nil", err)
	}
	cs, ok := loaded.Conversations["C012ABC34D"]
	if !ok {
		t.Fatal("Conversations missing C012ABC34D")
	}
	if cs.LastSeenTS != "1712150400.000100" {
		t.Errorf("stored last_seen_ts = %q after the caller mutated its copy, want the saved value", cs.LastSeenTS)
	}
	if got := cs.Threads["1712150400.000100"]; got != "1712150400.000200" {
		t.Errorf("stored thread entry = %q after the caller mutated its copy, want the saved value", got)
	}
	if got := loaded.Users["U012ABCDE"]; got != 1712150400 {
		t.Errorf("stored Users[U012ABCDE] = %d after the caller mutated its copy, want the saved value", got)
	}
	if _, ok := loaded.Conversations["D012ABC34D"]; ok {
		t.Errorf("Conversations contains D012ABC34D added to the caller's copy after the save; the snapshot was not deep")
	}
}

func TestMemoryStateStore_ConcurrentAccessIsRaceFree(t *testing.T) {
	// The collector calls the store sequentially, but tests may poke the
	// double from parallel goroutines; the mutex keeps that safe under
	// -race, matching the other in-package fakes (TC-005).
	store := &MemoryStateStore{}
	if err := store.Save(&CollectorState{
		Conversations: map[string]*ConversationState{
			"C012ABC34D": {LastSeenTS: "1712150400.000100"},
		},
	}); err != nil {
		t.Fatalf("seeding Save() error = %v, want nil", err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			if _, err := store.Load(); err != nil {
				t.Errorf("Load() error = %v, want nil", err)
			}
		}()
		go func() {
			defer wg.Done()
			if err := store.Save(&CollectorState{}); err != nil {
				t.Errorf("Save() error = %v, want nil", err)
			}
		}()
	}
	wg.Wait()
	if store.Writes != 9 {
		t.Errorf("Writes = %d after 1 seed and 8 concurrent saves, want 9", store.Writes)
	}
}

// The FileStateStore tests below complete the T012 persistence battery
// (FR-012, FR-014; data-model.md "Validation on load" and "Persistence
// invariants"): the missing-file first-run case, corrupt-file fail-fast
// without repair, and the owner-only 0600 + atomic-rename save contract.
// T012's remaining scope — CollectorState JSON round-trip and the reserved
// users-key partitioning — is covered by the tests above, and errors_test.go
// covers the StateError typing for a syntactically truncated file and an
// unreadable path.

// TestFileStateStore_Load_MissingFileReturnsFirstRunState pins the
// missing-file edge case (FR-012; spec edge case "state file is missing on
// first run"): a config directory holding no collector-state.json is the
// first run, so Load returns the same ready-to-use state an empty JSON
// object decodes to — a non-nil empty Conversations map and no Users — with
// no error, leaving every in-scope conversation unseen (the next run omits
// oldest per FR-005). The load itself creates no file: the checkpoint first
// appears when a save advances a conversation, which is what keeps an empty
// run byte-equal (FR-019).
func TestFileStateStore_Load_MissingFileReturnsFirstRunState(t *testing.T) {
	configDir := t.TempDir()
	store, err := NewFileStateStore(configDir)
	if err != nil {
		t.Fatalf("NewFileStateStore(%q) error = %v, want nil", configDir, err)
	}

	state, err := store.Load()
	if err != nil {
		t.Fatalf("Load() on missing state file error = %v, want nil", err)
	}
	if state == nil {
		t.Fatal("Load() = nil state, want non-nil")
	}
	if state.Conversations == nil || len(state.Conversations) != 0 {
		t.Errorf("Conversations = %#v, want non-nil empty map", state.Conversations)
	}
	if state.Users != nil {
		t.Errorf("Users = %#v, want nil", state.Users)
	}
	if err := state.Validate(); err != nil {
		t.Errorf("first-run state fails Validate(): %v", err)
	}
	if _, statErr := os.Stat(store.Path); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("Stat(%s) after Load = %v, want os.ErrNotExist: a load must not create the state file", store.Path, statErr)
	}
}

// TestFileStateStore_Load_CorruptFileFailsFastWithoutRepair pins the corrupt
// state edge case at the file boundary (FR-012; data-model.md "Validation on
// load"): a file whose content fails CollectorState validation — well-formed
// JSON carrying a key that is neither a conversation ID nor the reserved
// "users" key — fails the load with a *StateError (Op "loading") naming the
// checkpoint path and the offending key, and the corrupt bytes survive the
// failed load byte for byte: no delete, no overwrite, no silent repair
// (quickstart.md's troubleshooting contract).
func TestFileStateStore_Load_CorruptFileFailsFastWithoutRepair(t *testing.T) {
	configDir := t.TempDir()
	store, err := NewFileStateStore(configDir)
	if err != nil {
		t.Fatalf("NewFileStateStore(%q) error = %v, want nil", configDir, err)
	}

	// Valid JSON, invalid state: "bogus" passes the JSON parser and fails
	// the partition step inside UnmarshalJSON, exercising the load path a
	// syntax error never reaches.
	corrupt := []byte(`{"C012ABC34D": {"last_seen_ts": "1712150400.000100"}, "bogus": {}}`)
	if err := os.WriteFile(store.Path, corrupt, 0o600); err != nil {
		t.Fatalf("writing corrupt state file %s: %v", store.Path, err)
	}

	state, err := store.Load()
	if err == nil {
		t.Fatalf("Load() on corrupt file = %+v, want error", state)
	}
	if !IsStateError(err) {
		t.Fatalf("IsStateError(Load error) = false, want true (err: %v)", err)
	}
	var stateErr *StateError
	if !errors.As(err, &stateErr) {
		t.Fatalf("errors.As(err, &stateErr) = false, want true")
	}
	if stateErr.Op != "loading" {
		t.Errorf("StateError.Op = %q, want %q", stateErr.Op, "loading")
	}
	if stateErr.Path != store.Path {
		t.Errorf("StateError.Path = %q, want %q", stateErr.Path, store.Path)
	}
	if msg := err.Error(); !strings.Contains(msg, `"bogus"`) {
		t.Errorf("Load() error = %q, want it to name the offending key \"bogus\"", msg)
	}

	// The corrupt file is untouched — same bytes, still on disk. The spec
	// forbids deleting, overwriting, or silently repairing it on the way
	// out, so the user can inspect and fix it by hand.
	got, readErr := os.ReadFile(store.Path)
	if readErr != nil {
		t.Fatalf("reading corrupt state file after failed load: %v", readErr)
	}
	if !bytes.Equal(got, corrupt) {
		t.Errorf("state file = %s after failed load, want unchanged %s: the load deleted, overwrote, or repaired it", got, corrupt)
	}
}

// TestFileStateStore_Save_PersistsOwnerOnlyWithAtomicRename pins FR-014's
// save contract on the first write: the checkpoint lands at Path with
// owner-only permissions — rawrecord.FilePerm, 0600, the constitution's
// approved plain-text persistence method VI(b) — holding exactly the
// marshaled state, and the temp file the save wrote is gone (renamed over
// Path, never left behind to break the next save's exclusive create). What
// Save writes, Load reads back: the file-level round trip behind "never
// persist what the loader rejects" (data-model.md).
func TestFileStateStore_Save_PersistsOwnerOnlyWithAtomicRename(t *testing.T) {
	configDir := t.TempDir()
	store, err := NewFileStateStore(configDir)
	if err != nil {
		t.Fatalf("NewFileStateStore(%q) error = %v, want nil", configDir, err)
	}

	state := &CollectorState{
		Conversations: map[string]*ConversationState{
			"C012ABC34D": {
				LastSeenTS: "1712150400.000100",
				LastSeenAt: "2026-12-04T12:00:00Z",
				Threads: map[string]string{
					"1712150400.000100": "1712150400.000200",
				},
			},
			"D012ABC34D": {LastSeenTS: "1712150300.000100"},
		},
		Users: UserState{"U012ABCDE": 1712150400},
	}
	if err := store.Save(state); err != nil {
		t.Fatalf("Save() error = %v, want nil", err)
	}

	// Owner-only permissions: the temp file is created with
	// rawrecord.FilePerm and the rename carries that mode to Path.
	info, statErr := os.Stat(store.Path)
	if statErr != nil {
		t.Fatalf("Stat(%s) after Save: %v", store.Path, statErr)
	}
	if got := info.Mode().Perm(); got != rawrecord.FilePerm {
		t.Errorf("state file mode = %#o, want %#o (rawrecord.FilePerm)", got, rawrecord.FilePerm)
	}

	// The rename consumed the temp file.
	if _, statErr := os.Stat(store.Path + ".tmp"); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("Stat(%s.tmp) after Save = %v, want os.ErrNotExist: the temp file was left behind", store.Path, statErr)
	}

	// The checkpoint holds exactly the marshaled state, byte for byte.
	wantBytes, err := json.Marshal(state)
	if err != nil {
		t.Fatalf("marshaling saved state: %v", err)
	}
	gotBytes, err := os.ReadFile(store.Path)
	if err != nil {
		t.Fatalf("reading state file %s: %v", store.Path, err)
	}
	if !bytes.Equal(gotBytes, wantBytes) {
		t.Errorf("state file = %s, want the marshaled state %s", gotBytes, wantBytes)
	}

	loaded, err := store.Load()
	if err != nil {
		t.Fatalf("Load() after Save error = %v, want nil", err)
	}
	if len(loaded.Conversations) != 2 {
		t.Fatalf("loaded Conversations has %d entries, want 2", len(loaded.Conversations))
	}
	cs, ok := loaded.Conversations["C012ABC34D"]
	if !ok {
		t.Fatal("loaded Conversations missing C012ABC34D")
	}
	if cs.LastSeenTS != "1712150400.000100" || cs.LastSeenAt != "2026-12-04T12:00:00Z" {
		t.Errorf("loaded C012ABC34D = {LastSeenTS: %q, LastSeenAt: %q}, want the saved values", cs.LastSeenTS, cs.LastSeenAt)
	}
	if got := cs.Threads["1712150400.000100"]; got != "1712150400.000200" {
		t.Errorf("loaded C012ABC34D threads[1712150400.000100] = %q, want %q", got, "1712150400.000200")
	}
	if got := loaded.Conversations["D012ABC34D"].LastSeenTS; got != "1712150300.000100" {
		t.Errorf("loaded D012ABC34D last_seen_ts = %q, want %q", got, "1712150300.000100")
	}
	if got := loaded.Users["U012ABCDE"]; got != 1712150400 {
		t.Errorf("loaded Users[U012ABCDE] = %d, want %d", got, 1712150400)
	}
}

// TestFileStateStore_Save_ReplacesExistingCheckpointViaRename pins the
// overwrite half of FR-014's atomicity: saving over an existing checkpoint
// installs the new bytes by renaming the temp file over Path, never by
// rewriting Path in place. Three observables distinguish the two — the file
// at Path carries the temp file's 0600 mode rather than the pre-existing
// file's, it is a different inode than the file it replaced (os.SameFile
// compares device and inode), and its content is exactly the new marshaled
// state with no tail residue from the longer previous checkpoint. That
// replacement-by-rename is what leaves the previous checkpoint intact when
// a write tears on the way there (research.md Decision 8).
func TestFileStateStore_Save_ReplacesExistingCheckpointViaRename(t *testing.T) {
	configDir := t.TempDir()
	store, err := NewFileStateStore(configDir)
	if err != nil {
		t.Fatalf("NewFileStateStore(%q) error = %v, want nil", configDir, err)
	}

	// Seed a pre-existing checkpoint that is longer than the incoming state
	// and deliberately world-readable: an in-place truncate+write would
	// leave the old bytes' tail on a short write and preserve the
	// permissive mode entirely.
	oldState := &CollectorState{
		Conversations: map[string]*ConversationState{
			"C012ABC34D": {LastSeenTS: "1712150400.000100"},
			"D012ABC34D": {LastSeenTS: "1712150300.000100"},
			"G024BE89L":  {LastSeenTS: "1712150200.000100"},
		},
		Users: UserState{"U012ABCDE": 1712150400, "U098ZABCD": 1712140000},
	}
	oldBytes, err := json.Marshal(oldState)
	if err != nil {
		t.Fatalf("marshaling old state: %v", err)
	}
	if err := os.WriteFile(store.Path, oldBytes, 0o644); err != nil {
		t.Fatalf("seeding pre-existing state file %s: %v", store.Path, err)
	}
	oldInfo, err := os.Stat(store.Path)
	if err != nil {
		t.Fatalf("statting pre-existing state file: %v", err)
	}
	if oldInfo.Mode().Perm() != 0o644 {
		t.Fatalf("seeded state file mode = %#o, want 0644 for the overwrite scenario", oldInfo.Mode().Perm())
	}

	newState := &CollectorState{
		Conversations: map[string]*ConversationState{
			"C012ABC34D": {LastSeenTS: "1712150900.000100"},
		},
	}
	if err := store.Save(newState); err != nil {
		t.Fatalf("Save() over existing checkpoint error = %v, want nil", err)
	}

	newInfo, err := os.Stat(store.Path)
	if err != nil {
		t.Fatalf("Stat(%s) after Save: %v", store.Path, err)
	}
	// The renamed temp file's owner-only mode, not the seeded 0644: the
	// file at Path is the temp file Save created, moved into place.
	if got := newInfo.Mode().Perm(); got != rawrecord.FilePerm {
		t.Errorf("replaced state file mode = %#o, want %#o (rawrecord.FilePerm): the save rewrote the existing file in place", got, rawrecord.FilePerm)
	}
	// A rename-installed checkpoint is a new inode: the pre-existing file
	// was unlinked and replaced, not rewritten.
	if os.SameFile(oldInfo, newInfo) {
		t.Error("os.SameFile(pre-save, post-save) = true, want false: the save must replace the checkpoint via rename, not rewrite it in place")
	}
	// Exactly the new bytes — no residue of the longer old checkpoint.
	wantBytes, err := json.Marshal(newState)
	if err != nil {
		t.Fatalf("marshaling new state: %v", err)
	}
	gotBytes, err := os.ReadFile(store.Path)
	if err != nil {
		t.Fatalf("reading replaced state file %s: %v", store.Path, err)
	}
	if !bytes.Equal(gotBytes, wantBytes) {
		t.Errorf("replaced state file = %s, want exactly the new marshaled state %s (no old-byte tail)", gotBytes, wantBytes)
	}
	if _, statErr := os.Stat(store.Path + ".tmp"); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("Stat(%s.tmp) after Save = %v, want os.ErrNotExist: the temp file was left behind", store.Path, statErr)
	}

	loaded, err := store.Load()
	if err != nil {
		t.Fatalf("Load() after overwrite error = %v, want nil", err)
	}
	if len(loaded.Conversations) != 1 {
		t.Fatalf("loaded Conversations has %d entries, want 1 (the new state only)", len(loaded.Conversations))
	}
	if got := loaded.Conversations["C012ABC34D"].LastSeenTS; got != "1712150900.000100" {
		t.Errorf("loaded C012ABC34D last_seen_ts = %q, want %q", got, "1712150900.000100")
	}
	if loaded.Users != nil {
		t.Errorf("loaded Users = %#v, want nil (the new state tracks no users)", loaded.Users)
	}
}

// The tests below are the T051 security-control verification battery
// (spec-review iteration 1 HIGH finding). Each pins one control from
// research.md's "Path and temp-file safety" section or the spec's
// Credential Hygiene NFR at the boundary where it is enforced.

// TestFileStateStore_Save_RejectsPrePlantedSymlinkAtTempPath pins the
// temp-file symlink defense: Save's exclusive create (O_CREATE|O_EXCL on
// Path+".tmp") must fail when a symlink is pre-planted at the temp path
// instead of writing through it to the symlink's target. A plain
// os.WriteFile to the predictable temp name would follow the symlink and
// let the save redirect bytes to an arbitrary file (research.md, "Path
// and temp-file safety"); the exclusive create is the control that
// prevents exactly that.
func TestFileStateStore_Save_RejectsPrePlantedSymlinkAtTempPath(t *testing.T) {
	configDir := t.TempDir()
	store, err := NewFileStateStore(configDir)
	if err != nil {
		t.Fatalf("NewFileStateStore(%q) error = %v, want nil", configDir, err)
	}

	// The victim lives outside the config dir to show the redirect an
	// attacker would aim for: an arbitrary target the save must never
	// reach.
	victimDir := t.TempDir()
	victim := filepath.Join(victimDir, "victim.dat")
	const sentinel = "pre-existing victim contents"
	if err := os.WriteFile(victim, []byte(sentinel), 0o600); err != nil {
		t.Fatalf("writing victim %s: %v", victim, err)
	}

	tmp := store.Path + ".tmp"
	if err := os.Symlink(victim, tmp); err != nil {
		t.Fatalf("pre-planting symlink %s -> %s: %v", tmp, victim, err)
	}

	state := &CollectorState{
		Conversations: map[string]*ConversationState{
			"C012ABC34D": {LastSeenTS: "1712150400.000100"},
		},
	}
	if err := store.Save(state); err == nil {
		t.Fatal("Save() = nil error despite a pre-planted symlink at the temp path, want a save failure")
	} else {
		if !IsStateError(err) {
			t.Errorf("Save() error = %v, want a *StateError (IsStateError)", err)
		}
		var stateErr *StateError
		if errors.As(err, &stateErr) {
			if stateErr.Op != "saving" {
				t.Errorf("StateError.Op = %q, want %q", stateErr.Op, "saving")
			}
			if stateErr.Path != store.Path {
				t.Errorf("StateError.Path = %q, want %q", stateErr.Path, store.Path)
			}
		}
		if msg := err.Error(); !strings.Contains(msg, "creating temp state file") {
			t.Errorf("Save() error = %q, want it to name the temp-file create failure", msg)
		}
	}

	// The write must not have gone through the symlink: the victim keeps
	// its contents byte for byte.
	got, readErr := os.ReadFile(victim)
	if readErr != nil {
		t.Fatalf("reading victim %s: %v", victim, readErr)
	}
	if string(got) != sentinel {
		t.Errorf("victim contents = %q, want unchanged %q: the save wrote through the symlink", got, sentinel)
	}
	// The rename never happened, so no state file exists.
	if _, statErr := os.Stat(store.Path); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("state file %s exists after the failed save (stat error = %v), want no file", store.Path, statErr)
	}
	// The attacker's symlink is left in place: Save removes only temp
	// files it created itself, and the exclusive create failed before
	// this save owned anything at the temp path.
	if info, statErr := os.Lstat(tmp); statErr != nil {
		t.Errorf("Lstat(%s) error = %v, want the pre-planted symlink to remain", tmp, statErr)
	} else if info.Mode()&os.ModeSymlink == 0 {
		t.Errorf("Lstat(%s).Mode() = %v, want a symlink", tmp, info.Mode())
	}
}

// TestFileStateStore_Load_RejectsSymlinkedStateFile pins the destination half
// of the state file's symlink defense (SC-004, review iteration 1): a
// collector-state.json that is itself a symbolic link is refused by Load —
// os.ReadFile would follow it — instead of reading a checkpoint outside the
// config root the store was constructed with. The link is reported, never
// deleted or chased, matching the corrupt-file fail-fast contract.
func TestFileStateStore_Load_RejectsSymlinkedStateFile(t *testing.T) {
	configDir := t.TempDir()
	store, err := NewFileStateStore(configDir)
	if err != nil {
		t.Fatalf("NewFileStateStore(%q) error = %v, want nil", configDir, err)
	}

	// The victim lives outside the config dir — the redirect a planted
	// symlink aims for — and holds a document Load would happily accept,
	// so only the symlink rejection keeps it out.
	victimDir := t.TempDir()
	victim := filepath.Join(victimDir, "elsewhere-state.json")
	if err := os.WriteFile(victim, []byte(`{}`), 0o600); err != nil {
		t.Fatalf("writing victim %s: %v", victim, err)
	}
	if err := os.Symlink(victim, store.Path); err != nil {
		t.Fatalf("planting symlink %s -> %s: %v", store.Path, victim, err)
	}

	if _, err := store.Load(); err == nil {
		t.Fatal("Load() = nil error despite a symlinked state file, want a read failure")
	} else {
		if !IsStateError(err) {
			t.Errorf("Load() error = %v, want a *StateError (IsStateError)", err)
		}
		var stateErr *StateError
		if errors.As(err, &stateErr) {
			if stateErr.Op != "reading" {
				t.Errorf("StateError.Op = %q, want %q", stateErr.Op, "reading")
			}
			if stateErr.Path != store.Path {
				t.Errorf("StateError.Path = %q, want %q", stateErr.Path, store.Path)
			}
		}
		if msg := err.Error(); !strings.Contains(msg, "symbolic link") {
			t.Errorf("Load() error = %q, want it to name the symlink", msg)
		}
	}

	// Read-only on the way out: the planted link survives the refusal.
	if info, statErr := os.Lstat(store.Path); statErr != nil {
		t.Errorf("Lstat(%s) error = %v, want the planted symlink to remain", store.Path, statErr)
	} else if info.Mode()&os.ModeSymlink == 0 {
		t.Errorf("Lstat(%s).Mode() = %v, want a symlink", store.Path, info.Mode())
	}
}

// TestFileStateStore_Save_RejectsSymlinkedStateFile pins the same defense on
// the write side: Save refuses a state file that is a symbolic link outright
// rather than replacing or following it, so a planted link can neither
// redirect the checkpoint outside the config root nor be silently destroyed
// by the collector (SC-004, review iteration 1).
func TestFileStateStore_Save_RejectsSymlinkedStateFile(t *testing.T) {
	configDir := t.TempDir()
	store, err := NewFileStateStore(configDir)
	if err != nil {
		t.Fatalf("NewFileStateStore(%q) error = %v, want nil", configDir, err)
	}

	victimDir := t.TempDir()
	victim := filepath.Join(victimDir, "elsewhere-state.json")
	const sentinel = "pre-existing victim contents"
	if err := os.WriteFile(victim, []byte(sentinel), 0o600); err != nil {
		t.Fatalf("writing victim %s: %v", victim, err)
	}
	if err := os.Symlink(victim, store.Path); err != nil {
		t.Fatalf("planting symlink %s -> %s: %v", store.Path, victim, err)
	}

	state := &CollectorState{
		Conversations: map[string]*ConversationState{
			"C012ABC34D": {LastSeenTS: "1712150400.000100"},
		},
	}
	if err := store.Save(state); err == nil {
		t.Fatal("Save() = nil error despite a symlinked state file, want a save failure")
	} else {
		if !IsStateError(err) {
			t.Errorf("Save() error = %v, want a *StateError (IsStateError)", err)
		}
		var stateErr *StateError
		if errors.As(err, &stateErr) {
			if stateErr.Op != "saving" {
				t.Errorf("StateError.Op = %q, want %q", stateErr.Op, "saving")
			}
			if stateErr.Path != store.Path {
				t.Errorf("StateError.Path = %q, want %q", stateErr.Path, store.Path)
			}
		}
		if msg := err.Error(); !strings.Contains(msg, "symbolic link") {
			t.Errorf("Save() error = %q, want it to name the symlink", msg)
		}
	}

	// The victim keeps its contents and the planted link stays in place:
	// the refusal touched nothing.
	got, readErr := os.ReadFile(victim)
	if readErr != nil {
		t.Fatalf("reading victim %s: %v", victim, readErr)
	}
	if string(got) != sentinel {
		t.Errorf("victim contents = %q, want unchanged %q", got, sentinel)
	}
	if info, statErr := os.Lstat(store.Path); statErr != nil {
		t.Errorf("Lstat(%s) error = %v, want the planted symlink to remain", store.Path, statErr)
	} else if info.Mode()&os.ModeSymlink == 0 {
		t.Errorf("Lstat(%s).Mode() = %v, want a symlink", store.Path, info.Mode())
	}
	// No temp file was created either: the refusal happens before staging.
	if _, statErr := os.Lstat(store.Path + ".tmp"); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("temp file exists after the refused save (stat error = %v), want none", statErr)
	}
}

// TestFileStateStore_Save_RecoversStaleTempFromTornRun pins the crash-recovery
// half of writeStateTemp's ErrExist handling (review iteration 1): a regular
// temp file left by a run killed between create and rename is removed and the
// save proceeds, so one torn run cannot permanently block every later
// checkpoint save (FR-014). The previous checkpoint survives the torn run
// untouched, the recovered save lands, and no temp file remains after it.
func TestFileStateStore_Save_RecoversStaleTempFromTornRun(t *testing.T) {
	configDir := t.TempDir()
	store, err := NewFileStateStore(configDir)
	if err != nil {
		t.Fatalf("NewFileStateStore(%q) error = %v, want nil", configDir, err)
	}

	// The torn run left a checkpoint behind and died before its rename.
	prior := &CollectorState{
		Conversations: map[string]*ConversationState{
			"C012ABC34D": {LastSeenTS: "1712150400.000100"},
		},
	}
	if err := store.Save(prior); err != nil {
		t.Fatalf("seeding the prior checkpoint: %v", err)
	}
	priorBytes, err := os.ReadFile(store.Path)
	if err != nil {
		t.Fatalf("reading the prior checkpoint: %v", err)
	}
	tmp := store.Path + ".tmp"
	const stale = "bytes from a run killed between create and rename"
	if err := os.WriteFile(tmp, []byte(stale), 0o600); err != nil {
		t.Fatalf("planting the stale temp file %s: %v", tmp, err)
	}

	// The next save recovers instead of failing on the exclusive create.
	next := &CollectorState{
		Conversations: map[string]*ConversationState{
			"C012ABC34D": {LastSeenTS: "1712150400.000900"},
		},
	}
	if err := store.Save(next); err != nil {
		t.Fatalf("Save() error = %v, want the stale temp recovered and the save to succeed", err)
	}

	// The stale bytes are gone and no temp file remains after the rename.
	if _, statErr := os.Lstat(tmp); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("temp file %s remains after the recovered save (stat error = %v), want none", tmp, statErr)
	}
	loaded, err := store.Load()
	if err != nil {
		t.Fatalf("Load() after the recovered save: %v", err)
	}
	if got := loaded.Conversations["C012ABC34D"].LastSeenTS; got != "1712150400.000900" {
		t.Errorf("loaded LastSeenTS = %q, want the recovered save's %q (prior bytes were %q)", got, "1712150400.000900", priorBytes)
	}
}

// TestConfigDirTraversal_RejectedByStateAndScopeLoads pins the
// canonicalization + prefix-verification control on the --config value:
// both loads that derive a path from it — NewFileStateStore's
// collector-state.json and LoadCollectionScope's conversations.json —
// reject a config dir containing ".." traversal segments with the same
// error rather than cleaning it into a different root, and a clean value
// canonicalizes so both derived paths stay inside the canonical root
// (research.md, "Path and temp-file safety"; data-model.md,
// CollectionScope load rules). scope_test.go covers the scope loader's
// own behavior; this battery verifies the paired control both loads
// enforce on the same flag value.
func TestConfigDirTraversal_RejectedByStateAndScopeLoads(t *testing.T) {
	tests := []struct {
		name      string
		configDir string
	}{
		{name: "BareParent", configDir: ".."},
		{name: "RelativeParentEscape", configDir: "../elsewhere"},
		{name: "InteriorTraversal", configDir: "foo/../bar"},
		{name: "AbsoluteWithTraversal", configDir: "/tmp/x/../../y"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			wantErr := fmt.Sprintf(`config dir %q contains ".." traversal segments`, tt.configDir)

			store, err := NewFileStateStore(tt.configDir)
			if err == nil {
				t.Fatalf("NewFileStateStore(%q) = %+v, want error %q", tt.configDir, store, wantErr)
			}
			if store != nil {
				t.Errorf("NewFileStateStore(%q) = %+v alongside error, want nil store", tt.configDir, store)
			}
			if err.Error() != wantErr {
				t.Errorf("NewFileStateStore(%q) error = %q, want %q", tt.configDir, err.Error(), wantErr)
			}

			scope, err := LoadCollectionScope(tt.configDir)
			if err == nil {
				t.Fatalf("LoadCollectionScope(%q) = %+v, want error %q", tt.configDir, scope, wantErr)
			}
			if scope != nil {
				t.Errorf("LoadCollectionScope(%q) = %+v alongside error, want nil scope", tt.configDir, scope)
			}
			if err.Error() != wantErr {
				t.Errorf("LoadCollectionScope(%q) error = %q, want %q", tt.configDir, err.Error(), wantErr)
			}
		})
	}

	// The control's other half: a clean but non-canonical --config value
	// (trailing "/.") is accepted, canonicalized, and both loads derive a
	// path inside the canonical root — the prefix verification
	// filepath.Dir(path) == root asserts on every accepted value.
	base := t.TempDir()
	messy := filepath.Join(base, "cfg") + string(filepath.Separator) + "."
	root := filepath.Clean(messy)
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatalf("creating config root %s: %v", root, err)
	}

	store, err := NewFileStateStore(messy)
	if err != nil {
		t.Fatalf("NewFileStateStore(%q) error = %v, want nil", messy, err)
	}
	if want := filepath.Join(root, StateFileName); store.Path != want {
		t.Errorf("store.Path = %q, want the canonicalized %q", store.Path, want)
	}
	if dir := filepath.Dir(store.Path); dir != root {
		t.Errorf("filepath.Dir(store.Path) = %q, want the canonical root %q: the state path escaped the root", dir, root)
	}

	writeScopeFile(t, root, `{"conversations": [{"id": "C012ABC34D", "name": "engineering", "type": "channel", "export": true}]}`)
	scope, err := LoadCollectionScope(messy)
	if err != nil {
		t.Fatalf("LoadCollectionScope(%q) error = %v, want nil", messy, err)
	}
	if scope == nil {
		t.Fatalf("LoadCollectionScope(%q) = nil scope, want non-nil", messy)
	}
	if len(scope.IDs) != 1 || scope.IDs[0] != "C012ABC34D" {
		t.Errorf("LoadCollectionScope(%q).IDs = %v, want [C012ABC34D]", messy, scope.IDs)
	}
}

// TestTeamIDCharset_RejectedAtConstructionAndPathDerivation pins the
// TeamID safe-charset control as a layered defense: New rejects a
// TeamID outside ^[A-Z0-9]+$ at construction, and
// rawrecord.RecordPath independently rejects the same values before
// deriving a path (research.md, "Path and temp-file safety"). A
// regression in either boundary alone cannot reopen a path escape
// through the team segment. TestNew_RejectsTeamIDOutsideSafeCharset
// (collector_test.go) covers the constructor's full rejection table;
// this battery cross-checks the path-escape-relevant values against
// RecordPath and verifies the accepted value derives a path whose team
// segment is exactly the TeamID.
func TestTeamIDCharset_RejectedAtConstructionAndPathDerivation(t *testing.T) {
	// malicious values are the ones that could corrupt RecordPath's team
	// segment: traversal segments, separators, and an absolute path.
	malicious := []string{"", "..", "../raw", "foo/bar", "/etc/passwd"}
	for _, teamID := range malicious {
		t.Run(fmt.Sprintf("Rejects_%q", teamID), func(t *testing.T) {
			opts := validOptions(t)
			opts.TeamID = teamID

			c, err := New(opts)
			if err == nil {
				t.Fatalf("New() = %+v, want an error for TeamID %q", c, teamID)
			}
			if c != nil {
				t.Errorf("New() = %+v alongside error, want nil collector", c)
			}
			if msg := err.Error(); !strings.Contains(msg, "Options.TeamID") || !strings.Contains(msg, "^[A-Z0-9]+$") {
				t.Errorf("New() error = %q, want it to name Options.TeamID and the safe-ID charset", msg)
			}

			record := &rawrecord.MessageRecord{
				TeamID:         teamID,
				ConversationID: "C012ABC34D",
				TS:             "1712150400.000100",
			}
			if _, err := rawrecord.RecordPath(record); !errors.Is(err, rawrecord.ErrInvalidID) {
				t.Errorf("RecordPath(TeamID %q) error = %v, want an error wrapping rawrecord.ErrInvalidID", teamID, err)
			}
		})
	}

	// The accepted value derives a path whose team segment is exactly the
	// TeamID — no transformation of the validated value intervenes.
	const teamID = "T012ABCD9"
	opts := validOptions(t)
	opts.TeamID = teamID
	if c, err := New(opts); err != nil {
		t.Fatalf("New() error = %v, want nil for TeamID %q", err, teamID)
	} else if c == nil {
		t.Fatalf("New() = nil collector alongside nil error, want a collector")
	}
	record := &rawrecord.MessageRecord{
		TeamID:         teamID,
		ConversationID: "C012ABC34D",
		TS:             "1712150400.000100",
	}
	path, err := rawrecord.RecordPath(record)
	if err != nil {
		t.Fatalf("RecordPath() error = %v, want nil", err)
	}
	wantPrefix := "raw/" + teamID + "/C012ABC34D/"
	if !strings.HasPrefix(path, wantPrefix) {
		t.Errorf("RecordPath() = %q, want prefix %q: the team segment is not exactly the validated TeamID", path, wantPrefix)
	}
}

// TestTypedAuthErrors_CarryNoCredentialMaterial pins the Credential
// Hygiene NFR on the typed error surface: the xoxc token, the d cookie,
// and Authorization header material must never appear in a surfaced
// error message, bare or wrapped (spec NFR "Credential Hygiene";
// RunSummary's doc contract).
//
// slackapi.classifyError constructs *AuthError with Code only — never
// the Message field — so production auth errors are clean by
// construction. This test deliberately seeds AuthError.Message with
// credential material to pin the rendering contract instead of trusting
// the constructor: Error() prints only Code, so even a future change
// that populates Message from credential-adjacent input cannot surface
// it. It verifies every layer the collector adds — ConversationError
// and caller %w context — renders clean while keeping IsAuthError
// classification (the global auth fail-fast depends on that visibility),
// and that the exhausted-retry shape named by the same NFR is equally
// clean.
func TestTypedAuthErrors_CarryNoCredentialMaterial(t *testing.T) {
	token := "xoxc-123456789-123456789-123456789-123456789"
	dCookie := "xoxd-987654321-987654321-987654321-987654321"
	material := fmt.Sprintf("token %s, d=%s, Authorization: Bearer %s", token, dCookie, token)
	markers := []string{"xoxc", "xoxd", token, dCookie, "Authorization", "Bearer"}

	authErr := &slackapi.AuthError{Code: slackapi.ErrCodeInvalidAuth, Message: material}
	convErr := &ConversationError{
		ConversationID: "C012ABC34D",
		Op:             OpConversationHistory,
		Err:            authErr,
	}
	runErr := fmt.Errorf("collect run: %w", convErr)
	exhaustedRetry := &ConversationError{
		ConversationID: "G012ABC34D",
		Op:             OpConversationReplies,
		Err:            &slackapi.RateLimitError{RetryAfter: 2 * time.Second},
	}
	apiAuthErr := &ConversationError{
		ConversationID: "D012ABC34D",
		Op:             OpUserInfo,
		Err:            &slackapi.APIError{Code: slackapi.ErrCodeNotAuthed},
	}

	surfaces := []struct {
		name string
		err  error
		want string
	}{
		{
			name: "BareAuthErrorWithSeededMessage",
			err:  authErr,
			want: "authentication error: invalid_auth",
		},
		{
			name: "ConversationErrorWrappingAuthError",
			err:  convErr,
			want: "conversations.history C012ABC34D: authentication error: invalid_auth",
		},
		{
			name: "CallerWrappedConversationError",
			err:  runErr,
			want: "collect run: conversations.history C012ABC34D: authentication error: invalid_auth",
		},
		{
			name: "ExhaustedRetryConversationError",
			err:  exhaustedRetry,
			want: "conversations.replies G012ABC34D: rate limited, retry after 2s",
		},
		{
			name: "ConversationErrorWrappingAuthCodeAPIError",
			err:  apiAuthErr,
			want: "users.info D012ABC34D: slack api error: not_authed",
		},
	}
	for _, tt := range surfaces {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.err.Error(); got != tt.want {
				t.Errorf("Error() = %q, want %q", got, tt.want)
			}
			for _, marker := range markers {
				if strings.Contains(tt.err.Error(), marker) {
					t.Errorf("Error() = %q, contains credential material %q", tt.err.Error(), marker)
				}
			}
		})
	}

	// Classification survives the wrapping: the global auth fail-fast
	// reads IsAuthError through ConversationError and caller context.
	if !IsAuthError(convErr) {
		t.Error("IsAuthError(convErr) = false, want true")
	}
	if !IsAuthError(runErr) {
		t.Error("IsAuthError(runErr) = false, want true")
	}
	if !IsAuthError(apiAuthErr) {
		t.Error("IsAuthError(apiAuthErr) = false, want true")
	}
	if IsAuthError(exhaustedRetry) {
		t.Error("IsAuthError(exhaustedRetry) = true, want false")
	}

	// The wrapped errors recovered from the chain render clean too: the
	// typed error an errors.As caller lands on is the same scrubbed
	// surface, not a richer one.
	var recovered *slackapi.AuthError
	if !errors.As(runErr, &recovered) {
		t.Fatal("errors.As(runErr, &recovered) = false, want true")
	}
	if got := recovered.Error(); got != "authentication error: invalid_auth" {
		t.Errorf("recovered AuthError.Error() = %q, want %q", got, "authentication error: invalid_auth")
	}
	for _, marker := range markers {
		if strings.Contains(recovered.Error(), marker) {
			t.Errorf("recovered AuthError.Error() = %q, contains credential material %q", recovered.Error(), marker)
		}
	}
}
