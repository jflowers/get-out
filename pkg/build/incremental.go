package build

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/jflowers/get-out/pkg/rawrecord"
	"github.com/jflowers/get-out/pkg/store"
)

// errInjectedApplyFailure is the error Incremental injects at the
// FailAfter test seam: the (FailAfter+1)-th changed file's apply fails with
// it so tests can exercise the partial-failure contract deterministically
// (build-incremental FR-004) without corrupting a real day file.
var errInjectedApplyFailure = errors.New("injected apply failure (test seam)")

// IncrementalOptions configures one incremental build: the fallback-to-full
// and in-place apply paths share it. Its fields mirror FullOptions where the
// two builds agree; callers construct the archive-metadata resolver
// (NewArchiveMetadata) and pass it as Metadata exactly as for a full
// rebuild.
type IncrementalOptions struct {
	// RawRoot is the raw tree root to walk: the directory whose
	// {team}/{conversation}/{yyyy}/{mm}/{dd}.jsonl subtree holds the day
	// files. It MUST be a caller-validated path — the canonical traversal
	// guard and symlink resolution of build-full-rebuild FR-006 live in
	// the path layer (ResolvePaths) and the CLI — exactly as for
	// FullOptions.RawRoot. A raw root that does not exist is an empty
	// build, not an error (FR-010).
	RawRoot string

	// DB is the live database path the incremental build applies into —
	// the same caller-validated path FullOptions.DB swaps onto. The
	// incremental path opens it in place and never renames it
	// (build-incremental FR-007); the fallback path hands it to Full,
	// whose temp-database swap applies.
	DB string

	// LockWait bounds the walker's per-day-file shared-lock wait before
	// the file is skipped for this pass. Zero selects Walk's five-second
	// default; a negative value degrades to one non-blocking attempt. See
	// WalkOptions.LockWait.
	LockWait time.Duration

	// Warn receives the build's warning lines — the walker's warnings and
	// the partial-failure per-file summary of build-incremental FR-004.
	// When nil, os.Stderr applies.
	Warn io.Writer

	// Metadata is the conversation and user metadata seam. When nil the
	// build stores messages only; the archive-sidecar resolver plugs in
	// here exactly as for FullOptions.Metadata. On the incremental path
	// only the changed day files' records are observed; the resolved rows
	// are applied as idempotent upserts after every changed file
	// succeeds, satisfying FR-004's "conversations/users when sidecars
	// changed" conservatively.
	Metadata MetadataResolver

	// FailAfter is a test seam: when greater than zero, the
	// (FailAfter+1)-th changed file's apply fails with
	// errInjectedApplyFailure after FailAfter files have committed,
	// leaving the remaining files not attempted. It exists so
	// partial-failure behavior is testable without sabotaging real files;
	// production callers leave it zero. It is injectable in the same
	// spirit as FullOptions.StatDevice.
	FailAfter int

	// OnApplyFile, when non-nil, is called with each changed day file's
	// relative path immediately before that file's apply transaction —
	// the watch timer's shutdown path uses it to name the in-flight day
	// file in its timeout warning (build-trigger FR-003). Nil by default:
	// zero behavior change. Not invoked on the fallback full-rebuild
	// path, which has no per-file transaction granularity. Distinct from
	// WalkOptions.OnFile, the walker's per-file observe callback.
	OnApplyFile func(string)

	// Embeddings configures the build's optional embedding pass (009
	// FR-005, tasks T012/T030/T031). Nil or a nil Embedder means inert
	// maintenance: changed day files' buckets are wiped of vectors — a
	// rewritten file's edited or removed messages must not stay
	// searchable — and the sidecar's embeddings group is marked
	// incomplete so a later enabled build backfills the wiped rows, while
	// an inert build with no changed files carries the group forward
	// verbatim. When enabled, the pass runs after every changed file's
	// messages have committed — never inside a messages transaction (009
	// research §3): new day files embed their whole bucket, changed day
	// files embed only the rows whose text actually changed (the
	// per-message prior diff, US4 scenario 1) and prune the vectors of
	// the messages they dropped or tombstoned, unchanged day files cost
	// nothing (FR-005's no-re-embed rule), and deleted day files follow
	// the additive-log rule — their messages, and therefore their
	// vectors, stay (research §6). A recorded group that disagrees with
	// the configuration — model, dimensions, or normalization marker —
	// forces the full-rebuild fallback instead (FR-013), and a recorded
	// incomplete pass runs the backfill scan over the archive's carried,
	// vectorless rows (T031), on this build even when nothing else
	// changed. The fallback path threads these options into Full.
	Embeddings *EmbeddingsOptions
}

// IncrementalResult reports one incremental build's outcome.
type IncrementalResult struct {
	// Fallback reports that the build ran a full rebuild (temp-DB and
	// atomic swap) and wrote a fresh ModeFull sidecar. Three conditions
	// select it: no live database or no readable build-state sidecar
	// (build-incremental FR-001's and FR-006's fallback), and an
	// embeddings configuration that no longer matches the sidecar's
	// recorded group — model, dimensions, or normalization marker — whose
	// stored vectors must be re-derived wholesale (009 FR-013). All exit
	// 0 through the caller.
	Fallback bool

	// Full carries the fallback full rebuild's result; nil unless Fallback
	// is true.
	Full *FullResult

	// Walk carries the fingerprint pass's walk counts — day files read,
	// records emitted, rejected lines, skipped symbolic links, lock-skipped
	// day files — for the CLI's build-wide summary. On the fallback path
	// the populate walk's counts live in Full.Walk.
	Walk WalkResult

	// ChangeSet carries the fingerprint classification of the current raw
	// tree against the pre-build sidecar (build-incremental FR-003): New
	// and Changed files were applied, Unchanged files cost stat(2) alone,
	// and Deleted files' messages remain stored. Zero value when Fallback
	// is true.
	ChangeSet ChangeSet

	// Conversations is the number of conversation rows stored through the
	// metadata seam; zero when no resolver was configured or the build
	// fell back (the fallback's counts live in Full).
	Conversations int

	// Users is the number of user rows stored through the metadata seam;
	// zero when no resolver was configured or the build fell back.
	Users int

	// Embeddings reports the embedding pass's outcome (009 FR-006); nil
	// when no pass ran — embeddings disabled — which is not incomplete.
	// The fallback path's pass outcome lives in Full.Embeddings.
	Embeddings *EmbedMessagesResult
}

// Incremental performs one incremental build of the Slack archive database
// (build-incremental FR-001): when a live database and a readable
// build-state sidecar exist, it applies only the day files whose content
// changed since the last successful build — determined by fingerprint
// comparison (FR-003) — directly into the live database in place, one
// PutMessages transaction per changed file so a failed file's batch rolls
// back fully while previously applied files stay committed (FR-004), and it
// never renames the live file (FR-007). When no prior database or sidecar
// exists — or the sidecar is missing, unreadable, or invalid, which
// ReadBuildState already warned about — it falls back to a full rebuild via
// Full and writes a fresh ModeFull sidecar.
//
// The sidecar is written only after a fully successful build: a partial
// failure leaves it at its pre-build state, so the next build re-detects —
// and idempotently re-applies, under the store's greatest-collected_at
// revision rule — every file whose fingerprint still differs, the
// already-committed ones included (FR-004).
//
// Callers own the build lock: watch iterations, the debounced hook, and the
// CLI acquire AcquireLock's <db>.lock around Incremental per
// build-trigger's caller-owned locking; Incremental never acquires it
// itself so composition stays possible. Readers are never blocked either
// way — the store's WAL mode is what separates them.
//
// Unlike FullOptions, IncrementalOptions carries no BatchSize: each changed
// file's records apply in a single transaction (PutMessages is the
// transactional unit), which is what makes the failed file's full rollback
// possible; a day file's records fit one transaction by construction.
func Incremental(opts IncrementalOptions) (*IncrementalResult, error) {
	if opts.RawRoot == "" {
		return nil, errors.New("incremental build: raw root is empty")
	}
	if opts.DB == "" {
		return nil, errors.New("incremental build: database path is empty")
	}
	db := filepath.Clean(opts.DB)
	if hasTraversalSegment(db) {
		return nil, fmt.Errorf("incremental build: database path %q escapes its base directory", opts.DB)
	}
	warn := opts.Warn
	if warn == nil {
		warn = os.Stderr
	}
	// ReadBuildState returns (nil, nil) — with its own warning — when the
	// sidecar is missing, unreadable, or invalid: every one of those
	// falls back to full (FR-001, FR-006), never fails the build.
	prev, err := ReadBuildState(ReadBuildStateOptions{DB: db, Warn: warn})
	if err != nil {
		return nil, fmt.Errorf("incremental build: %w", err)
	}
	if _, statErr := os.Stat(db); statErr != nil {
		if !errors.Is(statErr, os.ErrNotExist) {
			return nil, fmt.Errorf("incremental build: stat database %s: %w", db, statErr)
		}
		// A stale sidecar without its database is no prior state: the
		// rebuild starts from scratch, fingerprinting every file fresh.
		return fullFallback(opts)
	}
	if prev == nil {
		return fullFallback(opts)
	}
	// An embeddings configuration that no longer matches the sidecar's
	// recorded group — model, dimensions, or normalization marker — cannot
	// be reconciled incrementally: the stored vectors live in the wrong
	// space, and re-embedding them in place would mix spaces inside one
	// store. The full rebuild re-derives every vector under the new
	// configuration (009 FR-013; a scan-based re-embed cannot substitute,
	// because the additive messages table would resurrect vectors for rows
	// the raw tree no longer carries). An empty recorded group is not
	// drift: it is the never-embedded or pre-009 state the backfill scan
	// covers (009 data-model §4).
	if opts.Embeddings.enabled() && embeddingsDrifted(prev, opts.Embeddings) {
		return fullFallback(opts)
	}
	return applyIncremental(opts, db, warn, prev)
}

// fullFallback runs the fallback path through Full, which fingerprints the
// raw tree before its populate walk and writes the fresh ModeFull sidecar
// itself (009 T011 moved both into Full, so a plain full rebuild and a
// fallback rebuild leave identical state). The fingerprint snapshot at or
// before the rebuild's reads — the ordering this path originally pinned —
// is Full's own guarantee now; the wrapper only marks the result as a
// fallback for the CLI's summary and threads the embedding options through.
func fullFallback(opts IncrementalOptions) (*IncrementalResult, error) {
	fullResult, err := Full(FullOptions{
		RawRoot:    opts.RawRoot,
		DB:         opts.DB,
		LockWait:   opts.LockWait,
		Warn:       opts.Warn,
		Metadata:   opts.Metadata,
		Embeddings: opts.Embeddings,
	})
	if err != nil {
		return nil, fmt.Errorf("incremental build: %w", err)
	}
	return &IncrementalResult{Fallback: true, Full: fullResult, Walk: fullResult.Walk}, nil
}

// applyIncremental runs the in-place apply path against a live database and
// a readable pre-build sidecar.
func applyIncremental(opts IncrementalOptions, db string, warn io.Writer, prev *BuildState) (*IncrementalResult, error) {
	// One walk both fingerprints the tree and retains the candidate
	// records — only the files whose stat already differs from the
	// sidecar, or that are new, are hashed and retained; a file whose
	// mtime and size match is carried forward at stat(2) cost alone
	// (FR-003's no-content-read rule for unchanged files).
	current := make(map[string]FileFingerprint)
	candidates := make(map[string][]rawrecord.MessageRecord)
	// The backfill decision is made before the walk because the walk's
	// OnFile — the one place every current file's records exist, the
	// stat-unchanged included — is where the carried set is captured
	// (task T031): the backfill scan must never re-embed a message the
	// raw tree no longer carries, and file membership is exactly what the
	// walk observes. The set is captured only on a backfill-eligible
	// build — a prior incomplete pass, or a first-enabled build over a
	// database that predates embeddings — so unchanged, complete trees
	// pay nothing for it.
	backfillNeeded := opts.Embeddings.enabled() &&
		(prev.EmbeddingsIncomplete || prev.EmbeddingsModel == "")
	var carried map[string]struct{}
	walkResult, err := Walk(WalkOptions{
		RawRoot:  opts.RawRoot,
		LockWait: opts.LockWait,
		Warn:     warn,
		OnFile: func(rel string, records []rawrecord.MessageRecord) error {
			if backfillNeeded {
				if carried == nil {
					carried = make(map[string]struct{})
				}
				for _, record := range records {
					if !record.Deleted {
						carried[backfillKey(record.ConversationID, record.TS)] = struct{}{}
					}
				}
			}
			abs := filepath.Join(opts.RawRoot, filepath.FromSlash(rel))
			if prevFP, ok := prev.Files[rel]; ok {
				if fi, statErr := os.Stat(abs); statErr == nil &&
					fi.ModTime().UnixNano() == prevFP.ModTime && fi.Size() == prevFP.Size {
					current[rel] = prevFP
					return nil
				}
			}
			fp, fpErr := FingerprintFile(abs)
			if fpErr != nil {
				return fpErr
			}
			current[rel] = fp
			candidates[rel] = records
			return nil
		},
	})
	if err != nil {
		return nil, fmt.Errorf("incremental build: %w", err)
	}
	changeSet := CompareFiles(current, prev)
	// Walk order is lexicographic and CompareFiles sorts its buckets, so
	// the merged, sorted list reproduces the walk's file order (FR-004's
	// apply order).
	changed := append([]string{}, changeSet.New...)
	changed = append(changed, changeSet.Changed...)
	sort.Strings(changed)

	// A build with nothing to apply is still a successful build: refresh
	// the sidecar's timestamp and mode (FR-002) without touching the
	// database. An unchanged tree has nothing new to embed (FR-005) — but
	// a prior pass recorded incomplete still has unembedded work anywhere
	// in the archive, so the backfill scan runs even here: an Ollama-down
	// build succeeds, advances the sidecar, and leaves zero changed files
	// behind, which makes this no-change path the recovery build's normal
	// shape (US3 scenario 4, task T031). Only a complete, matching group
	// takes the zero-cost carry below, where the sidecar's embeddings
	// group carries forward verbatim from the prior sidecar.
	if len(changed) == 0 {
		if backfillNeeded {
			result, err := runBackfillOnly(opts, db, warn, current, changeSet, walkResult, carried)
			if err != nil {
				return nil, err
			}
			return result, nil
		}
		sidecar := WriteBuildStateOptions{DB: db, Mode: ModeIncremental, Files: current}
		carryEmbeddingsState(&sidecar, prev)
		if _, err := WriteBuildState(sidecar); err != nil {
			return nil, fmt.Errorf("incremental build: %w", err)
		}
		return &IncrementalResult{Walk: *walkResult, ChangeSet: changeSet}, nil
	}

	st, err := store.Open(db)
	if err != nil {
		return nil, fmt.Errorf("incremental build: open live database %s: %w", db, err)
	}
	// The per-message diff basis (US4 scenario 1): the changed files'
	// bucket rows as they stand before this build's apply rewrites them.
	// Captured only when the embedding pass may run — a disabled build
	// diffs nothing — and before applyChangedFiles, the only point where
	// the pre-apply text is still the stored text.
	var priors map[string]map[string]store.StoredMessage
	if opts.Embeddings.enabled() && len(changeSet.Changed) > 0 {
		var priorErr error
		priors, priorErr = capturePriorBuckets(st, changeSet.Changed)
		if priorErr != nil {
			return nil, closeLiveStore(db, fmt.Errorf("incremental build: %w", priorErr), st.Close())
		}
	}
	conversations, users, applyErr := applyChangedFiles(st, opts, changed, candidates, warn)
	// The embedding work runs after every changed file's messages have
	// committed — never inside a messages transaction (009 research §3) —
	// and only when the apply itself succeeded: a partial apply returns
	// below with the pre-build sidecar intact, and the next build
	// re-detects every unapplied file. New day files embed their whole
	// bucket (new-file semantics); changed day files embed only the rows
	// whose prior revision no longer matches — US4 scenario 1's exactly
	// one — and prune the vectors of the messages they dropped or
	// tombstoned. A disabled pass wipes each changed file's whole bucket
	// instead (no configured dimensionality to diff with) and marks the
	// sidecar's group incomplete for the next enabled build to backfill.
	// Unchanged and deleted day files are absent from both plans by
	// construction: unchanged files cost zero Ollama calls (FR-005), and
	// deleted files follow the additive-log rule (research §6). ctx is
	// Background for the same one-shot reason Full's pass documents; watch
	// iterations thread their own cancellation around the builds they
	// call.
	var embeddings *EmbedMessagesResult
	var wipedBuckets bool
	if applyErr == nil {
		switch {
		case opts.Embeddings.enabled():
			files := make([]embeddingDayFile, 0, len(changeSet.New)+len(changeSet.Changed))
			for _, rel := range changeSet.New {
				files = append(files, embeddingDayFile{rel: rel})
			}
			for _, rel := range changeSet.Changed {
				// Non-nil even for a file rewritten to carry no records:
				// changed-file semantics prunes every row the file no
				// longer carries, and a nil current would silently select
				// the embed-everything new-file semantics instead.
				current := candidates[rel]
				if current == nil {
					current = []rawrecord.MessageRecord{}
				}
				files = append(files, embeddingDayFile{rel: rel, current: current, prior: priors[rel]})
			}
			var backfillWork []EmbedMessage
			if backfillNeeded {
				backfillWork, applyErr = resolveBackfillWork(context.Background(), st, opts.Embeddings, carried)
			}
			if applyErr == nil {
				embeddings, applyErr = runEmbeddingPass(context.Background(), st, opts.Embeddings, files, backfillWork, warn)
			}
		case prev.EmbeddingsModel != "":
			// A recorded group means vectors exist to maintain. The wipe
			// is one bulk delete per changed file; a failure is
			// structural and fails the build before the sidecar
			// advances, exactly like the enabled path's prunes.
			var wiped int64
			wiped, applyErr = pruneDisabledDayEmbeddings(context.Background(), st, changed)
			if applyErr == nil {
				wipedBuckets = true
				fmt.Fprintf(warn, "incremental build: pruned %d embeddings across %d changed day files (embeddings disabled; an enabled build backfills them)\n",
					wiped, len(changed))
			}
		}
	}
	// The presence sweep — vectors whose message row is gone entirely —
	// runs on every changed build regardless of the embeddings setting:
	// pruning by message presence is setting-independent (009
	// contracts/embeddings.md). The additive messages table means the
	// normal build flow never creates such a vector, so this is a
	// consistency pass for restored or hand-mended databases, costing one
	// statement.
	if applyErr == nil {
		swept, sweepErr := st.DeleteOrphanEmbeddings(context.Background())
		switch {
		case sweepErr != nil:
			applyErr = fmt.Errorf("incremental build: sweep orphaned embeddings: %w", sweepErr)
		case swept > 0:
			fmt.Fprintf(warn, "incremental build: pruned %d orphaned embeddings (message row absent)\n", swept)
		}
	}
	// Close runs the WAL checkpoint on success and error paths alike
	// (FR-004: the database stays queryable either way); a close failure
	// after an apply failure is reported alongside it, never swallowed.
	if err := closeLiveStore(db, applyErr, st.Close()); err != nil {
		return nil, err
	}
	// The sidecar is written only now, after every changed file succeeded:
	// a partial failure returned above with the pre-build sidecar intact.
	sidecar := WriteBuildStateOptions{DB: db, Mode: ModeIncremental, Files: current}
	switch {
	case opts.Embeddings.enabled():
		applyEmbeddingsState(&sidecar, opts.Embeddings, embeddings, time.Now())
	case wipedBuckets:
		// The disabled path wiped changed buckets, so the recorded group
		// no longer describes the store: mark it incomplete while
		// carrying the recorded model, dimensions, and normalization
		// forward, so re-enabling under the same configuration backfills
		// rather than triggering the drift rebuild (task T030).
		markEmbeddingsIncomplete(&sidecar, prev, time.Now())
	default:
		// A disabled pass that wiped nothing leaves the vectors, and the
		// state describing them, untouched: the group carries forward
		// exactly as the no-change path carries it.
		carryEmbeddingsState(&sidecar, prev)
	}
	if _, err := WriteBuildState(sidecar); err != nil {
		return nil, fmt.Errorf("incremental build: %w", err)
	}
	return &IncrementalResult{
		Walk:          *walkResult,
		ChangeSet:     changeSet,
		Conversations: conversations,
		Users:         users,
		Embeddings:    embeddings,
	}, nil
}

// runBackfillOnly runs the no-change path's backfill repair (task T031):
// the tree is unchanged, but the recorded pass is incomplete — or was
// never run over this database — so the scan's carried, vectorless rows
// re-attempt through one embedding pass. No message rows are touched and
// no prunes run; the sidecar is written only after the store closes
// cleanly, matching the changed-files path's ordering.
func runBackfillOnly(
	opts IncrementalOptions,
	db string,
	warn io.Writer,
	current map[string]FileFingerprint,
	changeSet ChangeSet,
	walkResult *WalkResult,
	carried map[string]struct{},
) (*IncrementalResult, error) {
	st, err := store.Open(db)
	if err != nil {
		return nil, fmt.Errorf("incremental build: open live database %s: %w", db, err)
	}
	work, resolveErr := resolveBackfillWork(context.Background(), st, opts.Embeddings, carried)
	var embeddings *EmbedMessagesResult
	if resolveErr == nil {
		embeddings, resolveErr = runEmbeddingPass(context.Background(), st, opts.Embeddings, nil, work, warn)
	}
	if err := closeLiveStore(db, resolveErr, st.Close()); err != nil {
		return nil, err
	}
	sidecar := WriteBuildStateOptions{DB: db, Mode: ModeIncremental, Files: current}
	applyEmbeddingsState(&sidecar, opts.Embeddings, embeddings, time.Now())
	if _, err := WriteBuildState(sidecar); err != nil {
		return nil, fmt.Errorf("incremental build: %w", err)
	}
	return &IncrementalResult{Walk: *walkResult, ChangeSet: changeSet, Embeddings: embeddings}, nil
}

// closeLiveStore joins the live store's close with any in-flight apply
// failure, the rule both incremental exit paths share (FR-004: the WAL
// checkpoint runs on success and error paths alike, and a close failure
// after an apply failure is reported alongside it, never swallowed). A
// nil applyErr and closeErr return nil.
func closeLiveStore(db string, applyErr, closeErr error) error {
	switch {
	case applyErr != nil && closeErr != nil:
		return errors.Join(applyErr, closeErr)
	case applyErr != nil:
		return applyErr
	case closeErr != nil:
		return fmt.Errorf("incremental build: close live database %s: %w", db, closeErr)
	}
	return nil
}

// applyChangedFiles applies each changed day file's records into the open
// live store — one PutMessages transaction per file, metadata observation
// before each store, and the resolver's rows applied once after every file
// succeeds — and returns the metadata row counts. On any failure it emits
// the per-file outcome summary to warn (committed / failed / not attempted,
// build-incremental FR-004) and returns the wrapped error; the caller
// closes the store through its WAL checkpoint and leaves the sidecar at its
// pre-build state.
func applyChangedFiles(st *store.Store, opts IncrementalOptions, changed []string, candidates map[string][]rawrecord.MessageRecord, warn io.Writer) (conversations, users int, err error) {
	committed := 0
	for i, rel := range changed {
		if opts.FailAfter > 0 && committed == opts.FailAfter {
			applyErr := fmt.Errorf("apply %s: %w", rel, errInjectedApplyFailure)
			writeApplySummary(warn, changed, i, applyErr)
			return 0, 0, applyErr
		}
		// The progress seam fires before the file's transaction begins,
		// so an outside observer tracking OnApplyFile always names the
		// file whose commit-or-rollback is pending (build-trigger FR-003).
		if opts.OnApplyFile != nil {
			opts.OnApplyFile(rel)
		}
		records := candidates[rel]
		if opts.Metadata != nil {
			if err := opts.Metadata.ObserveRecords(records); err != nil {
				applyErr := fmt.Errorf("observe metadata for %s: %w", rel, err)
				writeApplySummary(warn, changed, i, applyErr)
				return 0, 0, applyErr
			}
		}
		if err := st.PutMessages(records); err != nil {
			applyErr := fmt.Errorf("apply %s: %w", rel, err)
			writeApplySummary(warn, changed, i, applyErr)
			return 0, 0, applyErr
		}
		committed++
	}
	if opts.Metadata != nil {
		conversationRows, userRows, resolveErr := opts.Metadata.Resolve()
		if resolveErr != nil {
			applyErr := fmt.Errorf("resolve metadata: %w", resolveErr)
			writeApplySummary(warn, changed, len(changed), applyErr)
			return 0, 0, applyErr
		}
		if err := st.PutConversations(conversationRows); err != nil {
			applyErr := fmt.Errorf("store conversation rows: %w", err)
			writeApplySummary(warn, changed, len(changed), applyErr)
			return 0, 0, applyErr
		}
		if err := st.PutUsers(userRows); err != nil {
			applyErr := fmt.Errorf("store user rows: %w", err)
			writeApplySummary(warn, changed, len(changed), applyErr)
			return 0, 0, applyErr
		}
		return len(conversationRows), len(userRows), nil
	}
	return 0, 0, nil
}

// writeApplySummary emits the per-file outcome summary of a failed
// incremental apply (build-incremental FR-004): each changed file is named
// with its outcome — committed before the failure, the failed file with its
// error, and the files after it not attempted. failedIdx is the index of
// the failed file, or len(changed) when every file committed and the
// failure happened after the apply loop (a metadata failure), in which case
// every line reads committed and the returned error carries the cause.
func writeApplySummary(warn io.Writer, changed []string, failedIdx int, cause error) {
	for i, rel := range changed {
		switch {
		case i < failedIdx:
			fmt.Fprintf(warn, "incremental build: %s: committed\n", rel)
		case i == failedIdx:
			fmt.Fprintf(warn, "incremental build: %s: failed (%v)\n", rel, cause)
		default:
			fmt.Fprintf(warn, "incremental build: %s: not attempted\n", rel)
		}
	}
}
