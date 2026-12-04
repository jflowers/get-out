package collector

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/jflowers/get-out/pkg/config"
	"github.com/jflowers/get-out/pkg/models"
	"github.com/jflowers/get-out/pkg/rawrecord"
	"github.com/jflowers/get-out/pkg/slackapi"
)

// validOptions returns Options New accepts: a one-conversation scope built
// through NewCollectionScope, the in-package fakes, and a Slack-shaped team
// ID. Tests mutate the field they exercise before calling New.
func validOptions(t *testing.T) Options {
	t.Helper()
	scope, err := NewCollectionScope([]config.ConversationConfig{
		convEntry("C012ABC34D", "engineering", models.ConversationTypeChannel, true),
	})
	if err != nil {
		t.Fatalf("NewCollectionScope() error = %v, want nil", err)
	}
	return Options{
		Client:  NewFakeSlackClient(),
		Scope:   *scope,
		Emitter: &FakeRecordEmitter{},
		TeamID:  "T012ABCD9",
	}
}

// stubRedactor satisfies Redactor so wiring assertions can pass a non-nil
// Options.Redactor. New never calls Redact, so its body is unreachable in
// these tests.
type stubRedactor struct{}

// Redact returns zero values; it exists only to give Options.Redactor a
// non-nil value.
func (stubRedactor) Redact(msg slackapi.Message) (rawrecord.RedactionInfo, json.RawMessage, *string) {
	return rawrecord.RedactionInfo{}, nil, nil
}

func TestNew_RejectsEmptyScope(t *testing.T) {
	// FR-003: scope is the access-control boundary, so Options carrying no
	// authorized conversation fail construction with an error naming the
	// missing scope. Scope is checked first (data-model.md's New
	// contract), so a caller passing several invalid options learns about
	// the scope before anything else.
	const wantErr = "Options.Scope is empty: no conversations are authorized for collection"
	tests := []struct {
		name   string
		modify func(o *Options)
	}{
		{
			name:   "ZeroValueScope",
			modify: func(o *Options) { o.Scope = CollectionScope{} },
		},
		{
			name: "EmptyIDs",
			modify: func(o *Options) {
				o.Scope = CollectionScope{IDs: []string{}, ByID: map[string]config.ConversationConfig{}}
			},
		},
		{
			name: "EmptyScopeReportedBeforeOtherInvalidOptions",
			modify: func(o *Options) {
				o.Scope = CollectionScope{}
				o.TeamID = "../raw"
				o.Client = nil
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := validOptions(t)
			tt.modify(&opts)

			c, err := New(opts)
			if err == nil {
				t.Fatalf("New() = %+v, want error %q", c, wantErr)
			}
			if c != nil {
				t.Errorf("New() = %+v alongside error, want nil collector", c)
			}
			if err.Error() != wantErr {
				t.Errorf("New() error = %q, want %q", err.Error(), wantErr)
			}
		})
	}
}

func TestNew_RejectsTeamIDOutsideSafeCharset(t *testing.T) {
	// Options.TeamID becomes RecordPath's team segment, so New rejects any
	// value the rawrecord ^[A-Z0-9]+$ identity rule bars — the empty
	// string, traversal segments, separators, lowercase, whitespace —
	// before a path is ever derived (research.md, "Path and temp-file
	// safety"; the T051 security-control test builds on this rejection).
	tests := []struct {
		name   string
		teamID string
	}{
		{name: "EmptyTeamID", teamID: ""},
		{name: "TraversalSegments", teamID: "../raw"},
		{name: "Lowercase", teamID: "t012abcd9"},
		{name: "Separator", teamID: "T012-ABCD"},
		{name: "LeadingWhitespace", teamID: " T012ABCD9"},
		{name: "Unicode", teamID: "T012éABCD"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := validOptions(t)
			opts.TeamID = tt.teamID
			wantErr := fmt.Sprintf("Options.TeamID %q must match the rawrecord safe-ID charset ^[A-Z0-9]+$", tt.teamID)

			c, err := New(opts)
			if err == nil {
				t.Fatalf("New() = %+v, want error %q", c, wantErr)
			}
			if c != nil {
				t.Errorf("New() = %+v alongside error, want nil collector", c)
			}
			if err.Error() != wantErr {
				t.Errorf("New() error = %q, want %q", err.Error(), wantErr)
			}
		})
	}
}

func TestNew_RejectsNilRequiredCollaborators(t *testing.T) {
	// Client and Emitter are documented required on Options; New enforces
	// that at construction so a wiring bug fails fast with an error naming
	// the missing collaborator instead of panicking inside a
	// launchd-scheduled Run.
	tests := []struct {
		name    string
		modify  func(o *Options)
		wantErr string
	}{
		{
			name:    "NilClient",
			modify:  func(o *Options) { o.Client = nil },
			wantErr: "Options.Client is nil: the collector requires a Slack client",
		},
		{
			name:    "NilEmitter",
			modify:  func(o *Options) { o.Emitter = nil },
			wantErr: "Options.Emitter is nil: the collector requires a record emitter",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := validOptions(t)
			tt.modify(&opts)

			c, err := New(opts)
			if err == nil {
				t.Fatalf("New() = %+v, want error %q", c, tt.wantErr)
			}
			if c != nil {
				t.Errorf("New() = %+v alongside error, want nil collector", c)
			}
			if err.Error() != tt.wantErr {
				t.Errorf("New() error = %q, want %q", err.Error(), tt.wantErr)
			}
		})
	}
}

func TestNew_WiresValidatedOptions(t *testing.T) {
	// New is a pure constructor: it copies the validated collaborators onto
	// the Collector and performs no I/O — state stays nil and the store
	// unwired until Run and the state-persistence layer engage them.
	opts := validOptions(t)
	opts.Redactor = stubRedactor{}
	client, emitter := opts.Client, opts.Emitter

	c, err := New(opts)
	if err != nil {
		t.Fatalf("New() error = %v, want nil", err)
	}
	if c == nil {
		t.Fatal("New() = nil collector, want non-nil")
	}
	if c.client != client {
		t.Errorf("c.client = %v, want the Options.Client instance", c.client)
	}
	if c.emitter != emitter {
		t.Errorf("c.emitter = %v, want the Options.Emitter instance", c.emitter)
	}
	if _, ok := c.redactor.(stubRedactor); !ok {
		t.Errorf("c.redactor = %T, want the Options.Redactor instance (stubRedactor)", c.redactor)
	}
	if got, want := c.teamID, "T012ABCD9"; got != want {
		t.Errorf("c.teamID = %q, want %q", got, want)
	}
	if len(c.scope.IDs) != 1 || c.scope.IDs[0] != "C012ABC34D" {
		t.Errorf("c.scope.IDs = %v, want [C012ABC34D]", c.scope.IDs)
	}
	if entry, ok := c.scope.ByID["C012ABC34D"]; !ok || entry.Name != "engineering" {
		t.Errorf("c.scope.ByID[C012ABC34D] = %+v (ok=%t), want the engineering entry", entry, ok)
	}
	if c.state != nil {
		t.Errorf("c.state = %+v, want nil (New performs no I/O; Run loads state)", c.state)
	}
	if c.store != nil {
		t.Errorf("c.store = %v, want nil (state persistence wires the store)", c.store)
	}
}

func TestNew_AcceptsNilRedactor(t *testing.T) {
	// FR-011: redaction unconfigured is a valid state — a nil Redactor
	// constructs a collector that will emit unredacted records.
	opts := validOptions(t)

	c, err := New(opts)
	if err != nil {
		t.Fatalf("New() error = %v, want nil (nil Redactor is valid)", err)
	}
	if c.redactor != nil {
		t.Errorf("c.redactor = %v, want nil (unconfigured redaction)", c.redactor)
	}
}
