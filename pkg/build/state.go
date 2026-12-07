package build

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

// Build-state sidecar naming and schema (SC-012: named domain values rather
// than raw literals). The sidecar's shape is build-incremental FR-002's
// contract: version, last_build_at, mode, and a files map from raw-root-
// relative day-file path to fingerprint. Spec 009's optional semantic search
// adds a second, all-optional group on top — the embeddings completeness
// fields of its data-model §4 — carried with omitempty so the schema
// version stays 1: a build that records no embeddings state, and a sidecar
// written before the group existed, both keep the four-field shape above.
const (
	// sidecarSuffix is the filename suffix of a database's build-state
	// sidecar, appended to the target database's base name. For the
	// canonical target name — dbFileName, "slack.db" — the sidecar is
	// slack.db.build.json beside it, the name build-incremental FR-002
	// pins; deriving from the target keeps the sidecar beside whatever
	// --db names, exactly like the temporary database and the lock file.
	sidecarSuffix = ".build.json"

	// BuildStateVersion is the only sidecar schema version this package
	// writes and accepts: version 1, the field set build-incremental
	// FR-002 pins. WriteBuildState always stamps it; ReadBuildState
	// treats a sidecar carrying any other version as unsupported —
	// absent, with a warning — rather than guessing at a foreign schema
	// (FR-006). Spec 009's embeddings completeness fields are additive
	// and optional with omitempty, so they stay inside version 1 with no
	// bump: a pre-009 sidecar decodes with a zero-valued embeddings
	// group, and a build recording none persists the pre-009 field set.
	BuildStateVersion = 1
)

// The sidecar's mode domain (build-incremental FR-002: mode is "full" or
// "incremental"), recording which build kind last completed against the
// database the sidecar sits beside.
const (
	// ModeFull records that a full rebuild — temporary database and
	// atomic swap — last built the database.
	ModeFull = "full"

	// ModeIncremental records that an incremental apply — in-place batch
	// upserts with no swap — last built the database.
	ModeIncremental = "incremental"
)

// Sidecar fallback reasons (build-incremental FR-006), mirroring the
// walker's rejection categories: a warning names the sidecar and one
// content-free reason. I/O and decode error text is carried alongside —
// the sidecar holds fingerprints, never message content, so its error text
// cannot leak record data the way a day file's can.
const (
	// sidecarReasonMissing marks a sidecar that does not exist — the
	// first-build case.
	sidecarReasonMissing = "missing"

	// sidecarReasonUnreadable marks a sidecar that exists but cannot be
	// read.
	sidecarReasonUnreadable = "unreadable"

	// sidecarReasonJSON marks a sidecar whose bytes are not one JSON
	// value of the expected shape.
	sidecarReasonJSON = "invalid-json"

	// sidecarReasonVersion marks a sidecar carrying a version other than
	// BuildStateVersion.
	sidecarReasonVersion = "unsupported-version"
)

// FileFingerprint is one day file's recorded identity in the build-state
// sidecar's files map (build-incremental FR-002): the stat(2) facts and
// content hash that change detection compares against the current raw tree
// to decide which day files an incremental build MUST reprocess. The
// sidecar carries fingerprints opaquely — it persists and restores them;
// computing them is the fingerprint layer's job (task 3.2), never the
// sidecar's.
type FileFingerprint struct {
	// ModTime is the day file's modification time as nanoseconds since
	// the Unix epoch — os.FileInfo.ModTime's UnixNano.
	ModTime int64 `json:"mtime"`

	// Size is the day file's size in bytes.
	Size int64 `json:"size"`

	// Hash is the hex-encoded SHA-256 of the day file's content.
	Hash string `json:"hash"`
}

// BuildState is the decoded content of a database's build-state sidecar
// (build-incremental FR-002): which build kind last completed, when, and
// the fingerprints of every day file that build processed, plus the
// optional embeddings completeness group spec 009's data-model §4 adds.
// ReadBuildState returns it; WriteBuildState stamps and persists it. A
// zero value is not a valid sidecar — Version MUST be BuildStateVersion —
// but a zero-valued embeddings group is: it is the decoded form of every
// sidecar written before the group existed or by a build with no
// embedding pass to record.
type BuildState struct {
	// Version is the sidecar schema version. WriteBuildState always
	// stamps BuildStateVersion; ReadBuildState accepts nothing else
	// (FR-006).
	Version int `json:"version"`

	// LastBuildAt is the RFC 3339 UTC timestamp of the build completion
	// the sidecar records.
	LastBuildAt time.Time `json:"last_build_at"`

	// Mode is the kind of build that last completed: ModeFull or
	// ModeIncremental.
	Mode string `json:"mode"`

	// Files maps each processed day file's raw-root-relative
	// slash-separated path — the same key form Walk's OnFile emits — to
	// its fingerprint. It holds an entry for every day file the recorded
	// build successfully processed (FR-002); a sidecar that recorded no
	// day files decodes a nil map.
	Files map[string]FileFingerprint `json:"files"`

	// EmbeddingsModel records the embedding model the recorded build's
	// embedding pass attempted — e.g. "granite-embedding:30m" (009
	// data-model §4). The sidecar persists and restores it verbatim; an
	// incremental build compares it against the current
	// EmbeddingsConfig and re-embeds everything on mismatch. Empty means
	// no embeddings state is recorded: a build with embeddings disabled,
	// or a sidecar written before the group existed.
	EmbeddingsModel string `json:"embeddings_model,omitempty"`

	// EmbeddingsDimensions records the vector dimensionality the
	// recorded build's embedding pass attempted. Like EmbeddingsModel it
	// exists to be compared: a mismatch with the current configuration
	// triggers a full re-embed on the next build. Zero means no
	// embeddings state is recorded.
	EmbeddingsDimensions int `json:"embeddings_dimensions,omitempty"`

	// EmbeddingsNormalization records the pkg/sanitize version marker
	// the embedding pass normalized input text under — "sanitize-v1" —
	// so a future sanitization change is detectable: a sidecar marker
	// differing from the compiled-in version triggers a full re-embed on
	// the next build (009 FR-013; spec-review iteration-2 finding 10).
	// Empty means no embeddings state is recorded.
	EmbeddingsNormalization string `json:"embeddings_normalization,omitempty"`

	// EmbeddingsIncomplete records that at least one embedding batch of
	// the recorded build failed — Ollama unreachable or returning
	// unexpected dimensions (009 FR-006), or a build-lock renewal
	// failure (009 FR-003's fail-soft rule: the build stops issuing
	// embedding batches, completes the non-embedding tables, and marks
	// incomplete with the cause; the build.lockTimeout floor that keeps
	// renewal viable — twice the heartbeat interval, at least 60 s with
	// embeddings enabled — is enforced fail-closed by Settings.Validate
	// at load time, not here). Present vectors stay searchable; the
	// next incremental build backfills the missing ones. A pre-009
	// sidecar decodes this false next to an empty EmbeddingsModel, and
	// consumers treat that zero-valued group as unknown — the model
	// mismatch already forces the re-embed that backfill needs.
	EmbeddingsIncomplete bool `json:"embeddings_incomplete,omitempty"`

	// EmbeddingsError records the cause accompanying
	// EmbeddingsIncomplete: the error condition only — model name,
	// dimensions, condition, and counts, never Slack content, per 009
	// FR-006's no-content rule. Empty when the embedding pass completed
	// or no embeddings state is recorded.
	EmbeddingsError string `json:"embeddings_error,omitempty"`

	// EmbeddingsUpdatedAt is the RFC 3339 timestamp of the recorded
	// embedding pass's completion. A pointer so that "no embedding pass
	// recorded" — disabled, or a pre-009 sidecar — is representable as
	// nil and omitted by omitempty rather than confused with the zero
	// time.
	EmbeddingsUpdatedAt *time.Time `json:"embeddings_updated_at,omitempty"`
}

// WriteBuildStateOptions configures WriteBuildState (AP-001).
type WriteBuildStateOptions struct {
	// DB is the target database path whose build state the sidecar
	// records: the sidecar is written beside it as the database's base
	// name plus sidecarSuffix — slack.db.build.json for the canonical
	// dbFileName target. It MUST be a caller-validated path — the
	// canonical traversal guard of build-full-rebuild FR-006 lives in the
	// path layer (ResolvePaths) and the CLI — exactly as for
	// FullOptions.DB; WriteBuildState still rejects an empty path and a
	// path whose cleaned form escapes its base directory. Its parent
	// directories are created owner-only (DirPerm) when absent.
	DB string

	// Mode is the kind of build completing: ModeFull or ModeIncremental
	// (FR-002's mode domain). Any other value is rejected before
	// anything is written.
	Mode string

	// Files maps every day file the completing build successfully
	// processed — raw-root-relative paths, the key form Walk's OnFile
	// emits — to its fingerprint. The caller owns the map's content; a
	// nil map records an empty build (an empty raw tree is a successful
	// rebuild of an empty database, build-full-rebuild FR-010) and is
	// written as an empty JSON object.
	Files map[string]FileFingerprint

	// EmbeddingsModel is the embedding model the completing build's
	// embedding pass attempted, persisted verbatim as
	// BuildState.EmbeddingsModel. It leads the embeddings completeness
	// group (009 data-model §4), which is caller-owned and passes
	// through exactly as Files does — WriteBuildState persists and
	// restores these fields, never computes them — and is
	// all-or-nothing by convention: a build that ran no embedding pass
	// leaves every group field zero, and omitempty then persists none
	// of the embeddings keys, keeping the pre-009 sidecar shape. Zero
	// means no embeddings state is recorded. See the BuildState field
	// docs for each field's consumer semantics.
	EmbeddingsModel string

	// EmbeddingsDimensions is the vector dimensionality attempted;
	// zero means no embeddings state is recorded.
	EmbeddingsDimensions int

	// EmbeddingsNormalization is the pkg/sanitize version marker the
	// pass normalized input under; empty means no embeddings state is
	// recorded.
	EmbeddingsNormalization string

	// EmbeddingsIncomplete marks a pass with at least one failed batch;
	// false means either a completed pass or no embeddings state
	// recorded — the caller sets the distinguishing fields alongside.
	EmbeddingsIncomplete bool

	// EmbeddingsError is the content-free cause accompanying
	// EmbeddingsIncomplete; empty when the pass completed or none was
	// recorded.
	EmbeddingsError string

	// EmbeddingsUpdatedAt is the embedding pass's completion time; nil
	// means no embeddings state is recorded. It is not stamped from Now:
	// the embedding pass finishes at its own moment, which the caller —
	// typically through its own injected clock — supplies.
	EmbeddingsUpdatedAt *time.Time

	// Now reports the build completion time WriteBuildState stamps as
	// last_build_at. When nil, time.Now applies. Injectable so tests pin
	// the timestamp (dependencies flow in, never out).
	Now func() time.Time
}

// ReadBuildStateOptions configures ReadBuildState (AP-001).
type ReadBuildStateOptions struct {
	// DB is the target database path whose build-state sidecar is read:
	// the same path WriteBuildStateOptions.DB derives its sidecar from.
	// It MUST be a caller-validated path exactly as for
	// WriteBuildStateOptions.DB; ReadBuildState still rejects an empty
	// path.
	DB string

	// Warn receives the fallback warnings — the missing, unreadable,
	// invalid-JSON, and unsupported-version reasons of build-incremental
	// FR-006. When nil, ReadBuildState substitutes os.Stderr.
	Warn io.Writer
}

// WriteBuildState records a completed build's state as the database's
// build-state sidecar (build-incremental FR-002): the JSON document at
// <db>.build.json — slack.db.build.json beside the canonical dbFileName
// target — carrying the schema version, the build completion timestamp,
// the build mode, and a fingerprint for every day file the build
// processed. Every successful build — full or incremental — persists this
// state; callers MUST invoke it only after their database work has fully
// succeeded, so the sidecar never records a build that did not complete.
//
// The sidecar is written atomically with full durability, matching the
// swap discipline of build-full-rebuild FR-004: the temporary file — the
// sidecar's base name plus buildingSuffix, beside the target — is created
// with an exclusive O_CREAT|O_EXCL create at FilePerm (0600), written,
// fsynced, and renamed onto the sidecar path, and the parent directory is
// fsynced after the rename so it survives a crash. The rename is the
// single point of replacement, so no reader ever observes a half-written
// sidecar. A failure before the rename removes the temporary file and
// leaves any existing sidecar untouched; a failure of the final directory
// fsync is reported after the fact as a durability gap, exactly as Full
// treats its post-swap fsync, because the replacement already happened.
//
// WriteBuildState stamps the mechanical fields itself — Version is always
// BuildStateVersion and LastBuildAt the injected clock's now in UTC —
// while the caller supplies the semantic ones: Mode MUST be ModeFull or
// ModeIncremental, Files MUST hold a fingerprint for every day file the
// build successfully processed, and the embeddings completeness group
// passes through verbatim from the options — a zero-valued group persists
// no embeddings keys, so a build with embeddings disabled keeps the
// pre-009 sidecar shape. Version stays BuildStateVersion: 009's embeddings
// fields are additive and optional, not a schema version bump. It returns
// the state as persisted.
func WriteBuildState(opts WriteBuildStateOptions) (*BuildState, error) {
	if opts.DB == "" {
		return nil, errors.New("build state: database path is empty")
	}
	if opts.Mode != ModeFull && opts.Mode != ModeIncremental {
		return nil, fmt.Errorf("build state: mode %q must be %q or %q",
			opts.Mode, ModeFull, ModeIncremental)
	}
	db := filepath.Clean(opts.DB)
	if hasTraversalSegment(db) {
		return nil, fmt.Errorf("build state: database path %q escapes its base directory", opts.DB)
	}
	// A nil files map is a valid empty build (FR-010); normalizing it
	// here keeps the persisted document's files a JSON object, never
	// null, so no reader has to special-case a missing map.
	files := opts.Files
	if files == nil {
		files = make(map[string]FileFingerprint)
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	state := &BuildState{
		Version:                 BuildStateVersion,
		LastBuildAt:             now().UTC(),
		Mode:                    opts.Mode,
		Files:                   files,
		EmbeddingsModel:         opts.EmbeddingsModel,
		EmbeddingsDimensions:    opts.EmbeddingsDimensions,
		EmbeddingsNormalization: opts.EmbeddingsNormalization,
		EmbeddingsIncomplete:    opts.EmbeddingsIncomplete,
		EmbeddingsError:         opts.EmbeddingsError,
		EmbeddingsUpdatedAt:     opts.EmbeddingsUpdatedAt,
	}
	payload, err := json.Marshal(state)
	if err != nil {
		return nil, fmt.Errorf("build state: marshal sidecar: %w", err)
	}
	// One trailing newline keeps the sidecar friendly to cat and jq
	// without changing what a JSON decoder sees.
	payload = append(payload, '\n')
	if err := EnsureParentDir(db); err != nil {
		return nil, fmt.Errorf("build state: %w", err)
	}
	sidecar := sidecarPath(db)
	temp := sidecarTempPath(sidecar)
	if err := writeSidecarTemp(temp, payload); err != nil {
		return nil, fmt.Errorf("build state: %w", err)
	}
	if err := swapSidecar(temp, sidecar); err != nil {
		return nil, fmt.Errorf("build state: %w", err)
	}
	// The rename has already replaced the sidecar, so a failure here is
	// a reported durability gap, not a cleaned-up failure — mirroring
	// Full's post-swap fsync rule (build-full-rebuild FR-004).
	if err := fsyncDir(filepath.Dir(sidecar)); err != nil {
		return nil, fmt.Errorf("build state: %w", err)
	}
	return state, nil
}

// ReadBuildState reads the build-state sidecar of the database at opts.DB
// and returns its decoded state. A sidecar that is missing, unreadable,
// invalid JSON, or carrying an unsupported version is treated as absent
// (build-incremental FR-006): ReadBuildState returns a nil state with no
// error, after emitting one warning naming the sidecar and the problem —
// a build MUST NOT fail solely because its sidecar is corrupt; the caller
// falls back to a full rebuild. A present, valid sidecar decodes with
// Files exactly as written, and with the embeddings completeness group
// exactly as written too: a version-1 sidecar from before spec 009 added
// the group decodes successfully with the group zero-valued — the fields
// are optional with omitempty, so their absence is the old shape, not
// corruption, and no version bump separates the two (009 data-model §4).
// Consumers decide what a zero-valued group means; the sidecar layer
// never does. The only hard error is an empty database path: a
// programming error upstream of every fallback.
func ReadBuildState(opts ReadBuildStateOptions) (*BuildState, error) {
	if opts.DB == "" {
		return nil, errors.New("build state: database path is empty")
	}
	warnOut := opts.Warn
	if warnOut == nil {
		warnOut = os.Stderr
	}
	warn := newBuildWarner(warnOut)
	sidecar := sidecarPath(filepath.Clean(opts.DB))
	data, err := os.ReadFile(sidecar)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			warn.Warn("build state: treating sidecar as absent",
				"sidecar", sidecar, "reason", sidecarReasonMissing)
			return nil, nil
		}
		warn.Warn("build state: treating sidecar as absent",
			"sidecar", sidecar, "reason", sidecarReasonUnreadable, "error", err.Error())
		return nil, nil
	}
	var state BuildState
	if err := json.Unmarshal(data, &state); err != nil {
		warn.Warn("build state: treating sidecar as absent",
			"sidecar", sidecar, "reason", sidecarReasonJSON, "error", err.Error())
		return nil, nil
	}
	if state.Version != BuildStateVersion {
		warn.Warn("build state: treating sidecar as absent",
			"sidecar", sidecar, "reason", sidecarReasonVersion,
			"version", state.Version, "supported", BuildStateVersion)
		return nil, nil
	}
	return &state, nil
}

// sidecarPath returns the build-state sidecar path of the database at db:
// the target's own directory joined with its base name plus sidecarSuffix
// (SC-003 — construction through filepath.Join, the suffix appended to the
// base name so no path separator is ever concatenated). For the canonical
// target name — dbFileName, "slack.db" — the sidecar is
// slack.db.build.json beside it; deriving from the target keeps it beside
// whatever --db names, exactly like the temporary database and the lock
// file.
func sidecarPath(db string) string {
	return filepath.Join(filepath.Dir(db), filepath.Base(db)+sidecarSuffix)
}

// sidecarTempPath returns the temporary path of the sidecar at sidecar:
// the sidecar's own base name plus buildingSuffix —
// slack.db.build.json.building for the canonical target — reusing
// full.go's temp-awaiting-rename marker so one swap discipline leaves one
// stale-temp fingerprint: a crashed sidecar write leaves the same
// .building residue an operator already knows to clean up beside a
// crashed rebuild.
func sidecarTempPath(sidecar string) string {
	return filepath.Join(filepath.Dir(sidecar), filepath.Base(sidecar)+buildingSuffix)
}

// writeSidecarTemp creates the temporary sidecar at path with an exclusive
// O_CREAT|O_EXCL create at FilePerm (0600) — no window exists in which
// the temporary file is readable beyond its owner regardless of umask,
// and the exclusive create rejects both a pre-planted symlink and a
// crashed predecessor's leftover — then writes payload, fsyncs it, and
// closes it (FR-002's durability sequence: the temporary file is fsynced
// before the rename). Any failure after the create removes the temporary
// file, so a failed write never leaves residue blocking the next build's
// exclusive create; a path that already exists is an error naming it with
// the same operator guidance createTempDatabase gives, because a stale
// temp cannot be distinguished from an in-flight writer without the build
// lock.
func writeSidecarTemp(path string, payload []byte) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, FilePerm)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf(
				"temporary sidecar %s already exists; a prior build left it behind — remove it and build again: %w",
				path, err)
		}
		return fmt.Errorf("create temporary sidecar %s: %w", path, err)
	}
	if _, err := file.Write(payload); err != nil {
		_ = file.Close()
		return discardTempSidecar(path, fmt.Errorf("write temporary sidecar %s: %w", path, err))
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return discardTempSidecar(path, fmt.Errorf("fsync temporary sidecar %s: %w", path, err))
	}
	if err := file.Close(); err != nil {
		return discardTempSidecar(path, fmt.Errorf("close temporary sidecar %s: %w", path, err))
	}
	return nil
}

// swapSidecar renames the fully written, fsynced temporary sidecar at
// temp onto path (FR-002's atomic replace): the rename is the single
// point at which a reader switches to the new content, so no half-written
// sidecar is ever observable. A rename failure removes the temporary file
// — any existing sidecar was never touched — so the failed attempt leaves
// no residue blocking the next build.
func swapSidecar(temp, path string) error {
	if err := os.Rename(temp, path); err != nil {
		return discardTempSidecar(temp, fmt.Errorf("rename sidecar onto %s: %w", path, err))
	}
	return nil
}

// discardTempSidecar removes the temporary sidecar at path after a failed
// write and returns cause, joining any removal failure so a temporary
// file that could not be removed is reported rather than silently left
// blocking the next build's exclusive create. A file that is already gone
// is not an error.
func discardTempSidecar(path string, cause error) error {
	if rmErr := os.Remove(path); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
		return errors.Join(cause, fmt.Errorf("remove temporary sidecar %s: %w", path, rmErr))
	}
	return cause
}
