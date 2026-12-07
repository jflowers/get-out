package store

import (
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/log"
	"modernc.org/sqlite"
)

// The embeddings storage surface (009 contracts/embeddings.md): vectors
// are derived data twice over — the raw JSONL tree is the source of truth,
// messages is its rebuildable cache, and message_embeddings is a
// rebuildable cache over messages — so the table tolerates absence (see
// ErrNoSuchTable), carries no message text (only the little-endian float32
// BLOB, its model, and its dimensionality), and rebuilds with `get-out
// build` run with embeddings enabled.

const (
	// maxEmbeddingDims mirrors message_embeddings' dimensions CHECK
	// (dimensions > 0 AND dimensions <= 4096) at the Go seam, so a
	// misconfigured dimensionality fails store construction before any
	// SQL runs rather than as a mid-batch engine error (CS-012: the
	// schema bound is the domain contract).
	maxEmbeddingDims = 4096

	// scanAllowlistChunk is the largest number of allowlist placeholders
	// one Scan statement carries (FR-008, spec-review iteration-2 finding
	// 3): 500 sits well under modernc.org/sqlite's
	// SQLITE_MAX_VARIABLE_NUMBER (999), so every chunk executes at the
	// driver layer, and chunk results merge before scoring — no valid
	// allowlist of any supported size fails there.
	scanAllowlistChunk = 500
)

// ErrNoSuchTable reports that the message_embeddings table is absent —
// the state of a database whose schema predates migration 0002, which
// OpenReadOnly's version-skew rule admits as valid (spec-review finding
// 11). Scan, Count, and Get return an error wrapping ErrNoSuchTable
// instead of a raw schema error, so the serving path degrades
// semantic_search per FR-011 — embeddings are optional and rebuildable —
// while the five v1 tools keep serving. Test with errors.Is.
var ErrNoSuchTable = errors.New("message_embeddings table is absent")

// DimensionMismatchError reports a systematic mismatch between a vector's
// dimensionality and the dimensionality this store guards: on write, the
// batch's declared dims against the store's configured expectation; on
// scan, the query vector's length against the stored rows' dimensions —
// the state a query embedded with a different model than the stored
// vectors produces. The remediation is rebuilding the embeddings with the
// configured model, mirroring FR-011's optional-and-rebuildable shape
// (contracts/semantic-search.md Error Cases, spec-review finding 4).
type DimensionMismatchError struct {
	// GotDims is the dimensionality the guard saw: the batch's declared
	// dims on write, the query vector's length on scan.
	GotDims int

	// WantDims is the dimensionality the guard expected: the store's
	// configured expectation on write, the stored row's dimensions column
	// on scan.
	WantDims int
}

// Error names both dimensionalities and the rebuild remediation.
func (e *DimensionMismatchError) Error() string {
	return fmt.Sprintf("embedding dimension mismatch: got %d dimensions, want %d; embeddings were built with a different model — rebuild them with the configured model", e.GotDims, e.WantDims)
}

// ScoredMessage is one semantic-search hit from Scan: the embedded
// message's id with its cosine similarity to the query vector and the
// stored vector's provenance.
type ScoredMessage struct {
	// MessageID is the hit's key into messages — the rowid alias in
	// decimal text form, the same shape Put, PutBatch, Delete, and Get
	// key on.
	MessageID string `json:"message_id"`

	// Score is the cosine similarity between the stored vector and the
	// query vector. Both are L2-normalized — Put normalizes on write and
	// the caller normalizes the query — so the dot product is the cosine,
	// in [-1, 1]; higher means more similar.
	Score float64 `json:"score"`

	// Model is the embedding model that produced the stored vector.
	Model string `json:"model"`

	// Dims is the stored vector's dimensionality.
	Dims int `json:"dims"`
}

// EmbeddingsStore persists per-message embedding vectors and scores them
// against a query vector (FR-004). The interface abstracts the brute-force
// BLOB storage so a future index can replace the scan with no tool change:
// pkg/build writes through Put, PutBatch, and Delete — after the messages
// transaction commits, never sharing it — and pkg/mcpserver reads through
// Scan and Count over a read-only store. Every method honors ctx
// cancellation at statement execution.
type EmbeddingsStore interface {
	// Put stores one L2-normalized vector for the message id: the vector
	// is normalized before encoding, a zero-norm vector is skipped with
	// no row and no error, and the stored BLOB's length is dims*4. dims
	// MUST equal the store's guarded dimensionality and len(vec) MUST
	// equal dims; either mismatch is a DimensionMismatchError and nothing
	// persists.
	Put(ctx context.Context, id string, vec []float32, model string, dims int) error

	// PutBatch stores vectors for ids in one transaction,
	// all-or-nothing. ids and vecs MUST have matching lengths; each
	// vector's length MUST equal dims; dims MUST equal the store's
	// guarded dimensionality. Zero-norm and non-finite vectors are
	// skipped — no rows, no error — so a batch may store fewer rows than
	// it carries. An empty batch is a no-op.
	PutBatch(ctx context.Context, ids []string, vecs [][]float32, model string, dims int) error

	// Delete removes the vector for id. A missing id is not an error: the
	// writer's delete-then-put discipline calls Delete for whole sets of
	// removed ids, and re-deleting an absent row is the no-op that
	// discipline needs.
	Delete(ctx context.Context, id string) error

	// Get returns the stored vector for id with its model and
	// dimensionality, an error wrapping sql.ErrNoRows when id has no
	// vector, and an error wrapping ErrNoSuchTable on a database without
	// the embeddings table.
	Get(ctx context.Context, id string) ([]float32, string, int, error)

	// Scan returns the messages in allowlisted conversations whose stored
	// vectors score against queryVec, ranked by descending cosine
	// similarity. An empty allowlist, or one whose entries miss the
	// rawrecord-safe charset, fails closed: zero rows, no error. Scan
	// returns at most limit+1 rows — the page plus one probe row — so the
	// caller derives has_more from len(results) > limit; limit and offset
	// resolve through the package's shared paging contract. On a database
	// without the embeddings table Scan returns an error wrapping
	// ErrNoSuchTable.
	Scan(ctx context.Context, allowlist []string, queryVec []float32, limit, offset int) ([]ScoredMessage, error)

	// ScanFiltered is Scan with the serving path's optional message-row
	// filters — SearchOptions' conversation, author, and time bounds —
	// applied as SQL predicates on the scan's joined message row before
	// scoring, so the filtered candidate set and the offset/limit window
	// are the same set (post-filtering a windowed page would page over
	// rows the window never included). The filters render through the
	// shared messageFilterPredicates as bound parameters; a zero-value
	// opts applies no filter and is exactly Scan. An empty allowlist, or
	// one whose entries miss the rawrecord-safe charset, fails closed:
	// zero rows, no error. On a database without the embeddings table
	// ScanFiltered returns an error wrapping ErrNoSuchTable.
	ScanFiltered(ctx context.Context, allowlist []string, queryVec []float32, opts SearchOptions, limit, offset int) ([]ScoredMessage, error)

	// Count returns the total number of embedded messages — every row of
	// message_embeddings, not allowlist-filtered — the number the serving
	// path uses to tell "no embeddings at all" (the FR-011 unavailable
	// condition) from "none within this allowlist" (fail-closed zero
	// results). On a database without the table it returns an error
	// wrapping ErrNoSuchTable.
	Count(ctx context.Context) (int, error)
}

// BLOBEmbeddingsStore implements EmbeddingsStore over message_embeddings'
// plain BLOB column with brute-force cosine scoring (FR-004): every vector
// is a little-endian float32 BLOB — four bytes per element, byte length
// dims*4 — L2-normalized at Put, and Scan decodes each allowlisted row,
// dot-products it against the query vector with a float64 accumulator,
// and sorts. It layers over a Store rather than holding a raw database
// handle so the write path inherits Store's transactional discipline —
// closed-store and read-only checks, rollback, WAL-sidecar re-tightening
// — and the read path fails loudly on a store closed since construction,
// the same lifecycle View enforces.
type BLOBEmbeddingsStore struct {
	// store is the underlying archive store; the handle is resolved per
	// call, so a Close after construction fails the next call loudly
	// instead of touching a retired handle.
	store *Store

	// dims is the dimensionality the store guards on write: Put and
	// PutBatch refuse vectors whose declared dimensionality differs, so a
	// model change can never silently mix dimensionalities in one table.
	dims int
}

// The brute-force store satisfies the storage contract (FR-004); the
// assertion keeps the interface and its implementation from drifting.
var _ EmbeddingsStore = (*BLOBEmbeddingsStore)(nil)

// NewBLOBEmbeddingsStore returns a BLOBEmbeddingsStore over store guarding
// vectors of dims dimensions. dims MUST be in [1, 4096], mirroring the
// message_embeddings schema's CHECK, so a misconfigured dimensionality
// fails construction before any SQL runs; a closed store fails
// construction the same way View does. The returned store serves writable
// stores (pkg/build's writer) and read-only stores (pkg/mcpserver's
// reader); writes against a read-only store fail through the shared
// transaction path's read-only check.
func NewBLOBEmbeddingsStore(store *Store, dims int) (*BLOBEmbeddingsStore, error) {
	if store == nil || store.db == nil {
		return nil, fmt.Errorf("construct embeddings store: store is closed")
	}
	if dims < 1 || dims > maxEmbeddingDims {
		return nil, fmt.Errorf("construct embeddings store: dimensions %d out of range [1, %d]", dims, maxEmbeddingDims)
	}
	return &BLOBEmbeddingsStore{store: store, dims: dims}, nil
}

// embeddingUpsertSQL upserts one vector by message id, last-write-wins: a
// re-embedded message replaces its vector, model, dimensions, and write
// time wholesale, so backfills and model-change re-embeds never leave a
// stale vector behind. The writer contract's delete-then-put discipline
// handles removed ids; this handles re-put ids.
const embeddingUpsertSQL = `INSERT INTO message_embeddings (message_id, embedding, model, dimensions, updated_at)
VALUES (?, ?, ?, ?, ?)
ON CONFLICT (message_id) DO UPDATE SET
	embedding = excluded.embedding,
	model = excluded.model,
	dimensions = excluded.dimensions,
	updated_at = excluded.updated_at`

// embeddingDeleteSQL removes one vector by message id.
const embeddingDeleteSQL = `DELETE FROM message_embeddings WHERE message_id = ?`

// embeddingGetSQL reads one vector row by message id.
const embeddingGetSQL = `SELECT embedding, model, dimensions FROM message_embeddings WHERE message_id = ?`

// embeddingCountSQL counts every stored vector.
const embeddingCountSQL = `SELECT COUNT(*) FROM message_embeddings`

// scanEmbeddingsSelectSQL is the fixed head of every allowlist-chunk scan:
// the vector row joined to its message — message_id is messages.id in
// decimal text, and SQLite's cross-affinity comparison applies numeric
// affinity to the text operand (0002's header) — so the allowlist
// restriction and the shared deleted exclusion apply to the same joined
// row, exactly as every other message read composes them: a tombstoned
// message's vector is never a hit. The statement ends mid-clause;
// scanEmbeddingsSQL appends one ? placeholder per chunked allowlist entry
// and closes the IN.
const scanEmbeddingsSelectSQL = `SELECT message_embeddings.message_id, message_embeddings.embedding, message_embeddings.model, message_embeddings.dimensions
FROM message_embeddings
JOIN messages ON messages.id = message_embeddings.message_id
WHERE ` + deletedExclusionSQL + `
  AND messages.conversation_id IN (`

// Put stores one L2-normalized vector for the message id. The vector is
// normalized before encoding — both the embedding client and Put
// normalize, and re-normalizing a unit vector is a no-op — so the stored
// invariant, that the dot product of two stored vectors is their cosine,
// holds regardless of the caller; a zero-norm or non-finite vector carries
// no direction and is skipped with no row and no error. dims MUST equal
// the store's guarded dimensionality and len(vec) MUST equal dims (the
// stored BLOB's length is dims*4); either mismatch fails with a
// DimensionMismatchError and nothing persists. model is stored as
// provenance for model-drift detection. The write runs through Store's
// shared transactional path, in the batch's own transaction — never the
// messages transaction the writer commits first. ctx is honored at
// statement execution.
func (e *BLOBEmbeddingsStore) Put(ctx context.Context, id string, vec []float32, model string, dims int) error {
	return e.PutBatch(ctx, []string{id}, [][]float32{vec}, model, dims)
}

// PutBatch stores vectors for ids in one transaction, all-or-nothing:
// either every eligible vector in the batch is applied or none is. ids
// and vecs MUST have matching lengths; each vector's length MUST equal
// dims; and dims MUST equal the store's guarded dimensionality — the
// dimension guard — with a DimensionMismatchError failing the batch
// before any SQL runs, the same fail-the-whole-batch envelope PutMessages
// applies (store-schema FR-004). Each vector is L2-normalized before
// encoding; zero-norm and non-finite vectors are skipped — no row, no
// error — so a batch may store fewer rows than it carries. The ids are
// internal keys the writer derives from messages.id, not Slack
// identifiers from untrusted records, so they travel as bound parameters
// without the rawrecord-charset envelope the message write path applies;
// a junk key matches no messages row and Scan's join filters it out. ctx
// is honored at statement execution. An empty batch is a no-op.
func (e *BLOBEmbeddingsStore) PutBatch(ctx context.Context, ids []string, vecs [][]float32, model string, dims int) error {
	if len(ids) == 0 {
		return nil
	}
	if len(ids) != len(vecs) {
		return fmt.Errorf("put embeddings batch: %d ids with %d vectors: lengths MUST match", len(ids), len(vecs))
	}
	if dims != e.dims {
		return &DimensionMismatchError{GotDims: dims, WantDims: e.dims}
	}
	// Validate and encode the whole batch before the transaction opens, so
	// a malformed vector fails the batch before any SQL runs — the same
	// envelope PutMessages applies (store-schema FR-004).
	type storedVector struct {
		id   string
		blob []byte
	}
	stored := make([]storedVector, 0, len(ids))
	for i, vec := range vecs {
		if len(vec) != dims {
			return fmt.Errorf("put embeddings batch: vector %d has %d dimensions, want %d", i, len(vec), dims)
		}
		normalized, ok := l2Normalize(vec)
		if !ok {
			// A zero-norm or non-finite vector carries no direction: skip
			// it — no row, no error (the encoding rule's zero-norm skip).
			continue
		}
		stored = append(stored, storedVector{id: ids[i], blob: encodeEmbedding(normalized)})
	}
	if len(stored) == 0 {
		// Every vector was zero-norm or non-finite: nothing to persist,
		// and not an error.
		return nil
	}
	// One write time for the whole batch: updated_at is operational
	// provenance — when the vector was written — not a determinism input;
	// the embedding set (id to vector) is what rebuilds must reproduce
	// (FR-016).
	writtenAt := time.Now().UTC().Format(time.RFC3339)
	return e.store.runWriteTx("put embeddings batch", func(tx *sql.Tx) error {
		stmt, err := tx.PrepareContext(ctx, embeddingUpsertSQL)
		if err != nil {
			return fmt.Errorf("prepare embedding upsert: %w", err)
		}
		defer stmt.Close()
		for _, vector := range stored {
			if _, err := stmt.ExecContext(ctx, vector.id, vector.blob, model, dims, writtenAt); err != nil {
				return fmt.Errorf("store embedding for message %s: %w", vector.id, err)
			}
		}
		return nil
	})
}

// Delete removes the vector for id. A missing id is not an error — the
// writer's delete-then-put discipline calls Delete for whole sets of
// removed ids, and re-deleting an absent row is the no-op that discipline
// needs. The delete runs through Store's shared transactional write path,
// so a read-only or closed store fails before any SQL runs. ctx is
// honored at statement execution.
func (e *BLOBEmbeddingsStore) Delete(ctx context.Context, id string) error {
	return e.store.runWriteTx("delete embedding", func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, embeddingDeleteSQL, id); err != nil {
			return fmt.Errorf("delete embedding for message %s: %w", id, err)
		}
		return nil
	})
}

// Get returns the stored vector for id with its model and dimensionality.
// An absent id is an error wrapping sql.ErrNoRows — the sentinel the
// contract names for absence, testable with errors.Is. On a database
// without the embeddings table — a pre-embeddings database the
// version-skew rule admits — Get returns an error wrapping
// ErrNoSuchTable. A row whose BLOB does not hold a whole number of float32
// elements, or whose decoded length disagrees with its declared
// dimensions, is a corrupt row and fails the read with a decoding error.
// ctx is honored at statement execution.
func (e *BLOBEmbeddingsStore) Get(ctx context.Context, id string) ([]float32, string, int, error) {
	db, err := e.dbHandle("get embedding")
	if err != nil {
		return nil, "", 0, err
	}
	var (
		blob       []byte
		model      string
		dimensions int
	)
	if err := db.QueryRowContext(ctx, embeddingGetSQL, id).Scan(&blob, &model, &dimensions); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, "", 0, fmt.Errorf("get embedding for message %s: %w", id, err)
		}
		if isNoSuchTableError(err) {
			return nil, "", 0, fmt.Errorf("get embedding for message %s: %w: %w", id, ErrNoSuchTable, err)
		}
		return nil, "", 0, fmt.Errorf("get embedding for message %s: query: %w", id, err)
	}
	vec, err := decodeEmbedding(blob)
	if err != nil {
		return nil, "", 0, fmt.Errorf("get embedding for message %s: %w", id, err)
	}
	if len(vec) != dimensions {
		return nil, "", 0, fmt.Errorf("get embedding for message %s: BLOB holds %d dimensions, row declares %d", id, len(vec), dimensions)
	}
	return vec, model, dimensions, nil
}

// Scan returns the messages in allowlisted conversations whose stored
// vectors score against queryVec, with no row filters — the five-argument
// surface the embeddings contract pins (contracts/embeddings.md). Filtering
// callers use ScanFiltered; Scan is its zero-filter case, delegating with
// an empty SearchOptions so one scoring path serves both and the two
// cannot drift (SC-004).
func (e *BLOBEmbeddingsStore) Scan(ctx context.Context, allowlist []string, queryVec []float32, limit, offset int) ([]ScoredMessage, error) {
	return e.ScanFiltered(ctx, allowlist, queryVec, SearchOptions{}, limit, offset)
}

// ScanFiltered returns the messages in allowlisted conversations whose stored
// vectors score against queryVec, ranked by descending cosine similarity
// with a message-id ascending tie-break — a deterministic total order, so
// full and incremental rebuilds over the same raw/ tree rank identically
// (FR-005, US4's oracle). The allowlist is the fail-closed conversation
// set from store.View: entries travel as bound parameters, one ?
// placeholder per entry — never string concatenation (FR-008,
// spec-review finding 7) — chunked into groups of at most
// scanAllowlistChunk placeholders per statement whose results merge
// before scoring. An empty allowlist returns zero rows; so does one whose
// entries miss the rawrecord-safe charset — the View constructor and the
// access-config loader are the outer validation, and an entry that
// bypassed them fails closed to zero results rather than erroring. opts'
// optional message-row filters — conversation, author, and time bounds —
// apply as SQL predicates on the joined message row before scoring,
// through the shared messageFilterPredicates as bound parameters, so the
// filtered candidate set and the paging window are one set.
// Scoring guards every decoded row's length: a row whose stored
// dimensions differ from the query vector's length is a systematic
// mismatch — a query embedded with a different model than the stored
// vectors — and fails the scan with a DimensionMismatchError rather than
// silently skipping (spec-review finding 4), while an isolated corrupt
// row (a BLOB that is not a whole number of float32 elements, or that
// disagrees with its own declared dimensions) is skipped with a warning
// carrying only the numeric message id and the decode condition — no
// Slack content (FR-006) — and excluded from the results. Scan returns at
// most limit+1 rows — the page plus one probe row — so the caller derives
// has_more from len(results) > limit; limit and offset resolve through
// the shared paging contract (zero or negative limit to 50, above 200
// clamped to 200, negative offset to 0, offset above 10000 returning no
// rows). On a database without the embeddings table Scan returns an error
// wrapping ErrNoSuchTable — the FR-011 unavailable condition. ctx is
// honored at statement execution.
func (e *BLOBEmbeddingsStore) ScanFiltered(ctx context.Context, allowlist []string, queryVec []float32, opts SearchOptions, limit, offset int) ([]ScoredMessage, error) {
	if len(queryVec) == 0 {
		return nil, fmt.Errorf("scan embeddings: query vector is empty")
	}
	// Fail closed on any entry that bypassed the outer validation: zero
	// rows, no error — the same posture an empty allowlist already takes
	// (FR-008).
	for _, conversationID := range allowlist {
		if !idPattern.MatchString(conversationID) {
			return nil, nil
		}
	}
	limit, offset, runnable := normalizePaging(limit, offset)
	if !runnable {
		// The offset exceeds the paging contract's cap: no rows, no
		// error, and no unbounded scan.
		return nil, nil
	}
	db, err := e.dbHandle("scan embeddings")
	if err != nil {
		return nil, err
	}

	// Fetch every allowlisted row across the chunks, merging before
	// scoring (FR-008): the IN clause carries one bound placeholder per
	// entry, never concatenation.
	type embeddingRow struct {
		messageID  string
		blob       []byte
		model      string
		dimensions int
	}
	var fetched []embeddingRow
	for _, chunk := range chunkAllowlist(allowlist, scanAllowlistChunk) {
		query, args := scanEmbeddingsSQL(chunk, opts)
		rows, err := db.QueryContext(ctx, query, args...)
		if err != nil {
			if isNoSuchTableError(err) {
				return nil, fmt.Errorf("scan embeddings: %w: %w", ErrNoSuchTable, err)
			}
			return nil, fmt.Errorf("scan embeddings: query: %w", err)
		}
		for rows.Next() {
			var row embeddingRow
			if err := rows.Scan(&row.messageID, &row.blob, &row.model, &row.dimensions); err != nil {
				rows.Close()
				return nil, fmt.Errorf("scan embeddings: scan row: %w", err)
			}
			fetched = append(fetched, row)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan embeddings: iterate rows: %w", err)
		}
		if err := rows.Close(); err != nil {
			return nil, fmt.Errorf("scan embeddings: close rows: %w", err)
		}
	}

	// Decode, guard, and score. The dot product of two L2-normalized
	// vectors is their cosine, in [-1, 1] (the contract's performance
	// note names the float64 accumulator).
	var results []ScoredMessage
	for _, row := range fetched {
		vec, err := decodeEmbedding(row.blob)
		if err != nil {
			log.Warn("scan embeddings: skipping corrupt embedding row", "message_id", row.messageID, "reason", err.Error())
			continue
		}
		if len(vec) != row.dimensions {
			log.Warn("scan embeddings: skipping corrupt embedding row",
				"message_id", row.messageID,
				"reason", fmt.Sprintf("BLOB holds %d dimensions, row declares %d", len(vec), row.dimensions))
			continue
		}
		if len(vec) != len(queryVec) {
			// A systematic mismatch — the query was embedded with a
			// different model than the stored vectors — is a structured
			// error, never a silent skip (spec-review finding 4).
			return nil, &DimensionMismatchError{GotDims: len(queryVec), WantDims: row.dimensions}
		}
		results = append(results, ScoredMessage{
			MessageID: row.messageID,
			Score:     dotProduct(vec, queryVec),
			Model:     row.model,
			Dims:      row.dimensions,
		})
	}

	sort.Slice(results, func(i, j int) bool {
		if results[i].Score != results[j].Score {
			return results[i].Score > results[j].Score
		}
		return results[i].MessageID < results[j].MessageID
	})

	// Slice the page plus one probe row: the caller derives has_more from
	// len(results) > limit (the scan algorithm's step 6). An offset at or
	// past the end is an empty page.
	if offset >= len(results) {
		return nil, nil
	}
	end := offset + limit + 1
	if end > len(results) {
		end = len(results)
	}
	return results[offset:end], nil
}

// Count returns the total number of embedded messages — every row of
// message_embeddings, not allowlist-filtered: the number the serving path
// uses to tell "no embeddings at all" (the FR-011 unavailable condition)
// from "none within this allowlist" (fail-closed zero results), and the
// N-messages-N-vectors oracle the build tests count through. On a database
// without the table it returns an error wrapping ErrNoSuchTable. ctx is
// honored at statement execution.
func (e *BLOBEmbeddingsStore) Count(ctx context.Context) (int, error) {
	db, err := e.dbHandle("count embeddings")
	if err != nil {
		return 0, err
	}
	var count int
	if err := db.QueryRowContext(ctx, embeddingCountSQL).Scan(&count); err != nil {
		if isNoSuchTableError(err) {
			return 0, fmt.Errorf("count embeddings: %w: %w", ErrNoSuchTable, err)
		}
		return 0, fmt.Errorf("count embeddings: query: %w", err)
	}
	return count, nil
}

// StoredMessage is one message row in the form the embedding wiring
// consumes (009 FR-005): the numeric row id message_embeddings keys its
// vectors by (in decimal text form), the natural key, the post-redaction
// text, and the tombstone flag. The build's full and incremental paths read
// rows back after PutMessages commits — PutMessages assigns the rowid and
// does not return it, so the wiring resolves ids and text through this
// query rather than recomputing either — which also guarantees the embedded
// text is exactly the stored text the revision upsert settled on, never a
// superseded file variant's text.
type StoredMessage struct {
	// ID is the message's numeric row id — messages.id, the rowid alias —
	// whose decimal text form is the key the embeddings store's Put,
	// PutBatch, Delete, and Get take.
	ID int64

	// ConversationID and TS are the row's natural key, the same pair
	// PutMessages upserts on.
	ConversationID string
	TS             string

	// Text is the row's post-redaction text, or the empty string when the
	// source message carried none. It is pre-sanitization: the embedding
	// pass applies the shared pkg/sanitize normalization (009 FR-013).
	Text string

	// Deleted reports the tombstone flag. A deleted row is never embedded,
	// but it still counts as present in the table for the incremental
	// prune diff, which follows message presence, not file membership
	// (009 FR-005).
	Deleted bool
}

// storedMessagesSelectSQL reads one conversation's rows whose ts falls in a
// UTC day, top-level and thread replies alike, tombstoned rows included.
// The two ts placeholders are the day's half-open bounds in canonical
// seconds.microseconds text; lexicographic order is chronological order on
// the canonical form (design decision 5), so the range rides
// idx_messages_conversation_ts exactly as GetDayContext's does. Unlike the
// presentation queries, neither thread_ts nor the deleted exclusion
// composes here: the embedding wiring needs every row of the bucket to
// diff file membership against table presence.
const storedMessagesSelectSQL = `SELECT id, conversation_id, ts, text, deleted
FROM messages
WHERE conversation_id = ?
  AND ts >= ?
  AND ts < ?
ORDER BY ts ASC, id ASC`

// MessagesInDay returns every stored message row of conversationID whose ts
// falls on one UTC calendar day. The day-file layout guarantees one file
// per team, conversation, and day, so the day's file is the only writer of
// the bucket and the returned rows are exactly that file's current records
// plus stale rows from older versions of the file — the removed-message set
// the changed-file embedding path prunes vectors for (009 FR-005). The
// build reads through the writable Store it just wrote messages through; a
// closed store fails loudly, matching runWriteTx's closed-store rule.
// conversationID MUST match the rawrecord-safe charset and day the
// DateOnly shape; both are validated before any SQL runs, the same
// fail-early rule GetDayContext applies.
func (s *Store) MessagesInDay(conversationID, day string) ([]StoredMessage, error) {
	if !idPattern.MatchString(conversationID) {
		return nil, fmt.Errorf("messages in day: conversation %q does not match %s", conversationID, idCharset)
	}
	start, err := time.Parse(time.DateOnly, day)
	if err != nil {
		return nil, fmt.Errorf("messages in day: parse day %q as %s: %w", day, time.DateOnly, err)
	}
	if s == nil || s.db == nil {
		return nil, errors.New("messages in day: store is closed")
	}
	// The day's half-open bounds as canonical ts text, the same rendering
	// GetDayContext uses: AddDate crosses month and year ends correctly,
	// and the .000000 suffix keeps the bounds in the column's canonical
	// shape.
	dayStart := fmt.Sprintf("%d.000000", start.Unix())
	dayEnd := fmt.Sprintf("%d.000000", start.AddDate(0, 0, 1).Unix())
	rows, err := s.db.Query(storedMessagesSelectSQL, conversationID, dayStart, dayEnd)
	if err != nil {
		return nil, fmt.Errorf("messages in day: query %s %s: %w", conversationID, day, err)
	}
	defer rows.Close()
	var messages []StoredMessage
	for rows.Next() {
		var m StoredMessage
		var text sql.NullString
		if err := rows.Scan(&m.ID, &m.ConversationID, &m.TS, &text, &m.Deleted); err != nil {
			return nil, fmt.Errorf("messages in day: scan %s %s: %w", conversationID, day, err)
		}
		m.Text = text.String
		messages = append(messages, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("messages in day: iterate %s %s: %w", conversationID, day, err)
	}
	return messages, nil
}

// unembeddedMessagesSelectSQL is the backfill scan of 009 FR-005 (task
// T031): every live message row the embeddings table carries no vector for.
// The LEFT JOIN keys on the same cross-affinity comparison the scan's inner
// join uses — message_id is messages.id in decimal text, and SQLite applies
// numeric affinity to the text operand (0002's header) — so a row whose
// vector exists never matches the IS NULL test regardless of the text/integer
// spelling of its key. The deleted exclusion composes before the join's
// null test exactly as every message read composes it: a tombstoned row is
// never embedded, so it is never backfill work either. The id ordering makes
// the scan's output — and therefore the backfill pass's batching —
// deterministic.
const unembeddedMessagesSelectSQL = `SELECT messages.id, messages.conversation_id, messages.ts, messages.text, messages.deleted
FROM messages
LEFT JOIN message_embeddings ON message_embeddings.message_id = messages.id
WHERE ` + deletedExclusionSQL + `
  AND message_embeddings.message_id IS NULL
ORDER BY messages.id ASC`

// UnembeddedMessages returns every live message row that has no stored
// vector — the set the incremental build's backfill pass re-attempts when
// the build-state sidecar records a prior pass as incomplete (009 FR-005,
// research §6): a message whose embedding batch failed stays exactly here
// until a later build embeds it, regardless of which day file carries it.
// Rows come back in the EmbedMessage wiring's own currency — the numeric row
// id whose decimal text form keys the vector, the natural key, and the
// post-redaction text — resolved through the same read-back authority
// embedDayFile uses, so the backfill embeds exactly the stored text. A
// tombstoned row is never returned: deleted rows are never embedded, so a
// missing vector for one is not a gap to fill. Unlike the reader-facing
// queries this method serves the writer and resolves through dbHandle's
// fail-loud rule; on a database without the embeddings table it returns an
// error wrapping ErrNoSuchTable — a state the writable build path never
// reaches (Open migrates), so a caller hitting it has a wiring bug. ctx is
// honored at statement execution.
func (e *BLOBEmbeddingsStore) UnembeddedMessages(ctx context.Context) ([]StoredMessage, error) {
	db, err := e.dbHandle("unembedded messages")
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, unembeddedMessagesSelectSQL)
	if err != nil {
		if isNoSuchTableError(err) {
			return nil, fmt.Errorf("unembedded messages: %w: %w", ErrNoSuchTable, err)
		}
		return nil, fmt.Errorf("unembedded messages: query: %w", err)
	}
	defer rows.Close()
	var messages []StoredMessage
	for rows.Next() {
		var m StoredMessage
		var text sql.NullString
		if err := rows.Scan(&m.ID, &m.ConversationID, &m.TS, &text, &m.Deleted); err != nil {
			return nil, fmt.Errorf("unembedded messages: scan: %w", err)
		}
		m.Text = text.String
		messages = append(messages, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("unembedded messages: iterate: %w", err)
	}
	return messages, nil
}

// deleteEmbeddingsInDaySQL removes every vector whose message row belongs
// to one conversation-and-day bucket in a single statement. The subquery
// rides idx_messages_conversation_ts exactly as storedMessagesSelectSQL
// does, and the outer delete keys on the same cross-affinity comparison
// the scan's joins use — message_id is messages.id in decimal text, and
// SQLite applies numeric affinity to the text operand (0002's header).
const deleteEmbeddingsInDaySQL = `DELETE FROM message_embeddings
WHERE message_id IN (
	SELECT id FROM messages
	WHERE conversation_id = ?
	  AND ts >= ?
	  AND ts < ?
)`

// DeleteEmbeddingsInDay removes every stored vector whose message row
// belongs to conversationID's UTC calendar day — the whole-bucket wipe the
// disabled-path embedding maintenance of 009 FR-005 (task T030) runs per
// changed day file. The wipe deliberately lives on Store rather than
// BLOBEmbeddingsStore: the disabled configuration carries no
// dimensionality to construct a guarded store with, and the bucket's
// membership is a messages-table fact. The write runs through Store's
// shared transactional path, so a read-only or closed store fails before
// any SQL runs. conversationID MUST match the rawrecord-safe charset and
// day the DateOnly shape — both validated before any SQL runs, the same
// fail-early rule MessagesInDay applies. The returned count is the number
// of vectors removed. ctx is honored at statement execution.
func (s *Store) DeleteEmbeddingsInDay(ctx context.Context, conversationID, day string) (int64, error) {
	if !idPattern.MatchString(conversationID) {
		return 0, fmt.Errorf("delete embeddings in day: conversation %q does not match %s", conversationID, idCharset)
	}
	start, err := time.Parse(time.DateOnly, day)
	if err != nil {
		return 0, fmt.Errorf("delete embeddings in day: parse day %q as %s: %w", day, time.DateOnly, err)
	}
	// The day's half-open bounds as canonical ts text, the same rendering
	// MessagesInDay uses.
	dayStart := fmt.Sprintf("%d.000000", start.Unix())
	dayEnd := fmt.Sprintf("%d.000000", start.AddDate(0, 0, 1).Unix())
	var wiped int64
	if err := s.runWriteTx("delete embeddings in day", func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, deleteEmbeddingsInDaySQL, conversationID, dayStart, dayEnd)
		if err != nil {
			return fmt.Errorf("delete embeddings in day %s %s: %w", conversationID, day, err)
		}
		wiped, err = res.RowsAffected()
		if err != nil {
			return fmt.Errorf("delete embeddings in day %s %s: rows affected: %w", conversationID, day, err)
		}
		return nil
	}); err != nil {
		return 0, err
	}
	return wiped, nil
}

// deleteOrphanEmbeddingsSQL removes every vector whose message row is
// absent — the embeddings-side mirror of unembeddedMessagesSelectSQL's
// LEFT JOIN with the sides reversed: the vectors table drives, and a
// vector whose join finds no message row is presence-orphaned. The join
// uses the same cross-affinity key comparison the unembedded scan uses.
const deleteOrphanEmbeddingsSQL = `DELETE FROM message_embeddings
WHERE message_id IN (
	SELECT message_embeddings.message_id
	FROM message_embeddings
	LEFT JOIN messages ON messages.id = message_embeddings.message_id
	WHERE messages.id IS NULL
)`

// DeleteOrphanEmbeddings removes every stored vector whose message row no
// longer exists — the presence-based maintenance 009 contracts/embeddings.md
// pins as setting-independent: vector pruning follows message presence
// regardless of the embeddings-enabled setting. The normal build flow never
// creates such a vector — the messages table only grows under the build's
// upserts — so this is a consistency pass for restored or hand-mended
// databases, run by the incremental build whenever it applied changed day
// files (009 task T030). The write runs through Store's shared
// transactional path, so a read-only or closed store fails before any SQL
// runs. The returned count is the number of vectors removed. ctx is honored
// at statement execution.
func (s *Store) DeleteOrphanEmbeddings(ctx context.Context) (int64, error) {
	var swept int64
	if err := s.runWriteTx("delete orphaned embeddings", func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, deleteOrphanEmbeddingsSQL)
		if err != nil {
			return fmt.Errorf("delete orphaned embeddings: %w", err)
		}
		swept, err = res.RowsAffected()
		if err != nil {
			return fmt.Errorf("delete orphaned embeddings: rows affected: %w", err)
		}
		return nil
	}); err != nil {
		return 0, err
	}
	return swept, nil
}

// GetMessagesByIDs hydrates the message rows behind the semantic-search
// scan's scored hits. ids are messages.id values in decimal text — the
// same key ScoredMessage carries — read through the allowlist-gated View,
// so a hit whose conversation the view never authorized, or whose row was
// tombstoned or removed between scan and hydration, is simply absent from
// the map and the caller drops the hit: authorization and the deleted
// exclusion are re-asserted at hydration, never trusted from the scan
// (FR-008). ids travel as bound parameters, one ? placeholder per id,
// chunked into groups of at most scanAllowlistChunk per statement — the
// same statement shape the scan's own allowlist IN clause takes.
// messageRowScan's doc names this query: it prepends messages.id to the
// messageColumnsSQL projection and decodes each row through the shared
// post-scan promotion. An empty ids returns an empty map without a query.
func (v *View) GetMessagesByIDs(ids []string) (map[string]Message, error) {
	results := make(map[string]Message, len(ids))
	if len(ids) == 0 {
		return results, nil
	}
	db, err := v.readDB("get messages by ids")
	if err != nil {
		return nil, err
	}
	for _, chunk := range chunkAllowlist(ids, scanAllowlistChunk) {
		scope, scopeArgs := v.allowlistPredicate("messages.conversation_id")
		var query strings.Builder
		query.WriteString("SELECT messages.id, ")
		query.WriteString(messageColumnsSQL)
		query.WriteString("\nFROM messages\nWHERE ")
		query.WriteString(deletedExclusionSQL)
		query.WriteString("\n  AND ")
		query.WriteString(scope)
		query.WriteString("\n  AND messages.id IN (")
		args := make([]any, 0, len(scopeArgs)+len(chunk))
		args = append(args, scopeArgs...)
		for i, id := range chunk {
			if i > 0 {
				query.WriteString(", ")
			}
			query.WriteString("?")
			args = append(args, id)
		}
		query.WriteString(")")
		rows, err := db.Query(query.String(), args...)
		if err != nil {
			return nil, fmt.Errorf("get messages by ids: query: %w", err)
		}
		for rows.Next() {
			var id int64
			var scan messageRowScan
			if err := rows.Scan(append([]any{&id}, scan.dests()...)...); err != nil {
				rows.Close()
				return nil, fmt.Errorf("get messages by ids: scan row: %w", err)
			}
			if err := scan.finish(); err != nil {
				rows.Close()
				return nil, fmt.Errorf("get messages by ids: %w", err)
			}
			results[strconv.FormatInt(id, 10)] = scan.message
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, fmt.Errorf("get messages by ids: iterate rows: %w", err)
		}
		if err := rows.Close(); err != nil {
			return nil, fmt.Errorf("get messages by ids: close rows: %w", err)
		}
	}
	return results, nil
}

// dbHandle resolves the database handle an embeddings query runs against,
// failing when the underlying store has been closed since construction —
// the same closed-store rule View.readDB and runWriteTx enforce, so a
// store held across Close fails loudly at the query rather than
// dereferencing a retired handle.
func (e *BLOBEmbeddingsStore) dbHandle(op string) (*sql.DB, error) {
	if e == nil || e.store == nil || e.store.db == nil {
		return nil, fmt.Errorf("%s: store is closed", op)
	}
	return e.store.db, nil
}

// scanEmbeddingsSQL renders one chunk's scan statement:
// scanEmbeddingsSelectSQL with one ? placeholder per chunked allowlist
// entry, the IN closed, then SearchOptions' optional message-row filters
// through the shared messageFilterPredicates. Only placeholders are
// rendered; allowlist and filter values reach the statement exclusively
// as bound parameters, never as SQL text (FR-008, spec-review finding 7).
// The returned arguments match the rendered placeholders in order — the
// chunk's conversation IDs, then the filter values.
func scanEmbeddingsSQL(chunk []string, opts SearchOptions) (string, []any) {
	var query strings.Builder
	query.WriteString(scanEmbeddingsSelectSQL)
	args := make([]any, 0, len(chunk)+4)
	for i := range chunk {
		if i > 0 {
			query.WriteString(", ")
		}
		query.WriteString("?")
		args = append(args, chunk[i])
	}
	query.WriteString(")")
	filterSQL, filterArgs := messageFilterPredicates(opts)
	query.WriteString(filterSQL)
	args = append(args, filterArgs...)
	return query.String(), args
}

// chunkAllowlist splits ids into consecutive chunks of at most size.
// Chunk results merge at the caller, so chunking changes no semantics —
// only the number of placeholders any one statement carries (FR-008).
func chunkAllowlist(ids []string, size int) [][]string {
	if len(ids) == 0 {
		return nil
	}
	var chunks [][]string
	for start := 0; start < len(ids); start += size {
		end := start + size
		if end > len(ids) {
			end = len(ids)
		}
		chunks = append(chunks, ids[start:end])
	}
	return chunks
}

// encodeEmbedding renders vec as the little-endian float32 BLOB the schema
// stores: four bytes per element through math.Float32bits and
// binary.LittleEndian.PutUint32 (the contract's encoding rule). vec MUST
// already be normalized; the BLOB's byte length is len(vec)*4.
func encodeEmbedding(vec []float32) []byte {
	blob := make([]byte, len(vec)*4)
	for i, v := range vec {
		binary.LittleEndian.PutUint32(blob[i*4:], math.Float32bits(v))
	}
	return blob
}

// decodeEmbedding reverses encodeEmbedding: four little-endian bytes per
// float32 element. A BLOB whose length is not a multiple of four cannot
// hold whole float32 elements and is a corrupt row.
func decodeEmbedding(blob []byte) ([]float32, error) {
	if len(blob)%4 != 0 {
		return nil, fmt.Errorf("decode embedding: BLOB of %d bytes is not a whole number of float32 elements", len(blob))
	}
	vec := make([]float32, len(blob)/4)
	for i := range vec {
		vec[i] = math.Float32frombits(binary.LittleEndian.Uint32(blob[i*4:]))
	}
	return vec, nil
}

// l2Normalize returns vec scaled to unit L2 norm, computed with a float64
// accumulator — the precision the scoring contract names. A zero-norm or
// non-finite vector carries no direction — cosine against it is undefined
// — and reports ok=false so the caller skips storing it; the guard is
// after the fact, not a caller obligation, so the stored invariant holds
// regardless of who produced the vector.
func l2Normalize(vec []float32) ([]float32, bool) {
	var sum float64
	for _, v := range vec {
		sum += float64(v) * float64(v)
	}
	if math.IsInf(sum, 0) || math.IsNaN(sum) {
		return nil, false
	}
	norm := math.Sqrt(sum)
	if norm == 0 {
		return nil, false
	}
	normalized := make([]float32, len(vec))
	for i, v := range vec {
		normalized[i] = float32(float64(v) / norm)
	}
	return normalized, true
}

// dotProduct computes the dot product of two equal-length vectors with a
// float64 accumulator. Both operands are L2-normalized — Put normalizes
// on write and the caller normalizes the query — so the result is the
// cosine similarity, in [-1, 1].
func dotProduct(a, b []float32) float64 {
	var sum float64
	for i := range a {
		sum += float64(a[i]) * float64(b[i])
	}
	return sum
}

// isNoSuchTableError reports whether err is the driver's "no such table"
// error. modernc.org/sqlite exports no sentinel for it — SQLite reports
// the condition with the generic SQLITE_ERROR code and a "no such table:
// <name>" message — so the translation from driver error to the package's
// ErrNoSuchTable matches on the driver's own text. It is deliberately not
// table-name-specific: the scan joins message_embeddings to messages, and
// on a database that predates even migration 0001 either table may be the
// one the engine names; every such outcome means the embeddings feature
// cannot serve this database.
func isNoSuchTableError(err error) bool {
	if err == nil {
		return false
	}
	var sqliteErr *sqlite.Error
	if !errors.As(err, &sqliteErr) {
		return false
	}
	return strings.Contains(sqliteErr.Error(), "no such table:")
}
