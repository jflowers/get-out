package ingest

import "sync"

// locks is the receiver's per-day-file lock registry: it maps each
// archive-relative day-file path (raw/{team}/{conversation}/{yyyy}/{mm}/{dd}.jsonl)
// to the mutex that serializes that file's dedup scan, append, and fsync
// (data-model.md §7, FR-009). Locking is per file, not process-wide:
// concurrent requests touching disjoint day files proceed in parallel
// while requests touching the same file serialize — a single global
// mutex would satisfy append-only but block disjoint files, which FR-009
// forbids. The mutexes are in-process only and are never persisted;
// crash recovery relies on the torn-write invariant, not lock files.
//
// The zero value is ready to use. A locks value MUST NOT be copied after
// first use — sync.Map does not tolerate copying.
type locks struct {
	m sync.Map // map[string]*sync.Mutex keyed by archive-relative day-file path
}

// get returns the mutex guarding the day file at the archive-relative
// path, storing a new mutex on first use. Concurrent calls for the same
// path always return the same mutex: LoadOrStore keeps whichever
// goroutine's mutex was stored first and hands it back to the racing
// losers, so a lost allocation is discarded rather than yielding two
// locks for one file (FR-009).
func (l *locks) get(path string) *sync.Mutex {
	// Fast path: an uncontended Load avoids allocating a fresh mutex on
	// every append to an already-registered day file.
	if mu, ok := l.m.Load(path); ok {
		return mu.(*sync.Mutex)
	}
	mu, _ := l.m.LoadOrStore(path, &sync.Mutex{})
	return mu.(*sync.Mutex)
}
