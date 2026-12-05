package cli

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jflowers/get-out/pkg/config"
	"github.com/jflowers/get-out/pkg/models"
)

// TestLoadPushConfig_Derivation pins loadPushConfig's derivation table
// (FR-007/FR-017, review iteration 2): the configured endpoint contributes
// only its path, query, and port — the push target always rides the
// tunnel's loopback bind, so the remote host never appears in it — a
// missing port defaults to 8765, an explicitly empty port is rejected as a
// config error instead of surfacing later as a tunnel timeout, an omitted
// sshTarget lands on the config default, an absent collector section
// leaves push unconfigured (hasPush false), and a settings file that
// cannot parse fails the load itself before any derivation.
func TestLoadPushConfig_Derivation(t *testing.T) {
	tests := []struct {
		name string
		// settings writes the config directory's settings.json; the
		// derivation runs against whatever it lays down.
		settings func(t *testing.T, dir string)
		// want is the full derived pushConfig on success; nil with
		// wantHas false when push is unconfigured.
		want *pushConfig
		// wantHas is the hasPush return.
		wantHas bool
		// wantErrSub, when non-empty, must appear in the rejection.
		wantErrSub string
		// wantAbsent, when non-empty, must NOT appear in the derived
		// IngestEndpoint (the FR-007 remote-host pin).
		wantAbsent string
	}{
		{
			name: "non-loopback https endpoint rides the tunnel's loopback bind",
			settings: func(t *testing.T, dir string) {
				writeSettingsFile(t, dir, map[string]any{
					"collector": map[string]any{
						"ingestEndpoint": "https://lap1.example.com:9443/ingest",
						"sshTarget":      "user@lap1",
					},
				})
			},
			want: &pushConfig{
				IngestEndpoint: "http://127.0.0.1:9443/ingest",
				SSHTarget:      "user@lap1",
				LocalAddr:      "127.0.0.1:9443",
				RemoteAddr:     "127.0.0.1:9443",
			},
			wantHas:    true,
			wantAbsent: "lap1.example.com",
		},
		{
			name: "loopback http endpoint rewrites to itself",
			settings: func(t *testing.T, dir string) {
				writeSettingsFile(t, dir, map[string]any{
					"collector": map[string]any{
						"ingestEndpoint": "http://127.0.0.1:8765/ingest",
						"sshTarget":      "lap1",
					},
				})
			},
			want: &pushConfig{
				IngestEndpoint: "http://127.0.0.1:8765/ingest",
				SSHTarget:      "lap1",
				LocalAddr:      "127.0.0.1:8765",
				RemoteAddr:     "127.0.0.1:8765",
			},
			wantHas: true,
		},
		{
			name: "portless endpoint defaults to 8765",
			settings: func(t *testing.T, dir string) {
				writeSettingsFile(t, dir, map[string]any{
					"collector": map[string]any{
						"ingestEndpoint": "https://lap1.example.com/ingest",
						"sshTarget":      "lap1",
					},
				})
			},
			want: &pushConfig{
				IngestEndpoint: "http://127.0.0.1:8765/ingest",
				SSHTarget:      "lap1",
				LocalAddr:      "127.0.0.1:8765",
				RemoteAddr:     "127.0.0.1:8765",
			},
			wantHas: true,
		},
		{
			name: "omitted sshTarget lands on the config default",
			settings: func(t *testing.T, dir string) {
				writeSettingsFile(t, dir, map[string]any{
					"collector": map[string]any{
						"ingestEndpoint": "https://lap1.example.com:9443/ingest",
					},
				})
			},
			want: &pushConfig{
				IngestEndpoint: "http://127.0.0.1:9443/ingest",
				SSHTarget:      config.DefaultCollectorSSHTarget,
				LocalAddr:      "127.0.0.1:9443",
				RemoteAddr:     "127.0.0.1:9443",
			},
			wantHas: true,
		},
		{
			name: "query string is preserved on the push target",
			settings: func(t *testing.T, dir string) {
				writeSettingsFile(t, dir, map[string]any{
					"collector": map[string]any{
						"ingestEndpoint": "https://lap1.example.com:9443/ingest?k=v",
						"sshTarget":      "lap1",
					},
				})
			},
			want: &pushConfig{
				IngestEndpoint: "http://127.0.0.1:9443/ingest?k=v",
				SSHTarget:      "lap1",
				LocalAddr:      "127.0.0.1:9443",
				RemoteAddr:     "127.0.0.1:9443",
			},
			wantHas: true,
		},
		{
			name: "trailing-colon endpoint is rejected for its empty port",
			settings: func(t *testing.T, dir string) {
				writeSettingsFile(t, dir, map[string]any{
					"collector": map[string]any{
						"ingestEndpoint": "https://host.example.com:/ingest",
						"sshTarget":      "lap1",
					},
				})
			},
			wantErrSub: "empty port",
		},
		{
			name: "malformed settings file fails the load itself",
			settings: func(t *testing.T, dir string) {
				if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{"collector":`), 0o600); err != nil {
					t.Fatalf("writing the malformed settings file: %v", err)
				}
			},
			wantErrSub: "loading settings",
		},
		{
			name: "absent collector section leaves push unconfigured",
			settings: func(t *testing.T, dir string) {
				writeSettingsFile(t, dir, map[string]any{
					"slackWorkspaceUrl": "https://app.slack.com",
				})
			},
			wantHas: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			tt.settings(t, dir)

			cfg, _, hasPush, err := loadPushConfig(dir)
			if tt.wantErrSub != "" {
				if err == nil {
					t.Fatalf("loadPushConfig() = nil error, want a rejection containing %q", tt.wantErrSub)
				}
				if !strings.Contains(err.Error(), tt.wantErrSub) {
					t.Errorf("loadPushConfig() error = %v, want it to contain %q", err, tt.wantErrSub)
				}
				if hasPush {
					t.Error("loadPushConfig() reported hasPush true alongside an error, want false")
				}
				if cfg != nil {
					t.Errorf("loadPushConfig() cfg = %+v alongside an error, want nil", cfg)
				}
				return
			}
			if err != nil {
				t.Fatalf("loadPushConfig() failed: %v", err)
			}
			if hasPush != tt.wantHas {
				t.Fatalf("loadPushConfig() hasPush = %v, want %v", hasPush, tt.wantHas)
			}
			if !tt.wantHas {
				if cfg != nil {
					t.Errorf("loadPushConfig() cfg = %+v with hasPush false, want nil", cfg)
				}
				return
			}
			if *cfg != *tt.want {
				t.Errorf("loadPushConfig() = %+v, want %+v", *cfg, *tt.want)
			}
			if tt.wantAbsent != "" && strings.Contains(cfg.IngestEndpoint, tt.wantAbsent) {
				t.Errorf("IngestEndpoint = %q, want the configured remote host %q to never appear in the push target (FR-007)", cfg.IngestEndpoint, tt.wantAbsent)
			}
		})
	}
}

// TestCollectRun_EmptyPortEndpointExitsConfigScope pins the empty-port
// rejection's exit classification (FR-015): a trailing-colon
// collector.ingestEndpoint fails the run with exit 3 (ExitConfigScope)
// before any Slack or tunnel work — the client wiring seam is never
// invoked — instead of composing a broken loopback address that would
// later die as a confusing 5s tunnel readiness timeout.
func TestCollectRun_EmptyPortEndpointExitsConfigScope(t *testing.T) {
	resetCollectFlags(t)
	dir := t.TempDir()
	writeConversationsFile(t, dir, config.ConversationConfig{
		ID: "C123ABC45", Name: "ops", Type: models.ConversationTypeChannel, Export: true,
	})
	writeSettingsFile(t, dir, map[string]any{
		"collector": map[string]any{
			"ingestEndpoint": "https://host.example.com:/ingest",
			"sshTarget":      "lap1",
		},
	})

	wireCalls := 0
	var out, errW bytes.Buffer
	err := collectRun(context.Background(), &out, &errW, dir, func(ctx context.Context) (collectClient, error) {
		wireCalls++
		return collectClient{}, errors.New("unreachable: the endpoint rejection must fail first")
	}, nil)
	if err == nil {
		t.Fatal("collectRun with a trailing-colon ingestEndpoint exited clean, want the config rejection")
	}
	if code := ExitCode(err); code != ExitConfigScope {
		t.Fatalf("exit code = %d, want ExitConfigScope (%d) for an empty-port endpoint (err: %v)", code, ExitConfigScope, err)
	}
	if !strings.Contains(err.Error(), "empty port") {
		t.Errorf("error = %v, want the empty-port rejection named", err)
	}
	if wireCalls != 0 {
		t.Error("the client wiring ran, want the endpoint rejection to fail before any Slack work")
	}
}
