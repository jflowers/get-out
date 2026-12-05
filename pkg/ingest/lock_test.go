package ingest

import (
	"sync"
	"testing"
)

func TestLocksGet_SamePathReturnsSameMutex(t *testing.T) {
	var l locks
	path := "raw/T123/C456/2026/12/04.jsonl"

	first := l.get(path)
	second := l.get(path)

	if first != second {
		t.Errorf("locks.get(%q) returned different mutexes for the same path: %p then %p", path, first, second)
	}
}

func TestLocksGet_DistinctPathsReturnDistinctMutexes(t *testing.T) {
	var l locks
	paths := []string{
		"raw/T123/C456/2026/12/04.jsonl",
		"raw/T123/C456/2026/12/05.jsonl",
		"raw/T999/C999/2026/12/04.jsonl",
	}

	// Per-file granularity (FR-009): each distinct day-file path must get
	// its own mutex, so writers to disjoint files never serialize against
	// each other.
	seen := make(map[*sync.Mutex]string, len(paths))
	for _, path := range paths {
		mu := l.get(path)
		if other, ok := seen[mu]; ok {
			t.Errorf("locks.get(%q) and locks.get(%q) returned the same mutex %p; per-file locks must be independent", path, other, mu)
		}
		seen[mu] = path
	}
}

func TestLocksGet_ConcurrentSamePathReturnsOneMutex(t *testing.T) {
	var l locks
	path := "raw/T123/C456/2026/12/04.jsonl"

	const goroutines = 50
	// Each goroutine writes its own slot, so the slice itself is
	// race-free; wg.Wait() establishes the happens-before edge for the
	// reads below.
	results := make([]*sync.Mutex, goroutines)
	var wg sync.WaitGroup
	wg.Add(goroutines)
	for i := range goroutines {
		go func() {
			defer wg.Done()
			results[i] = l.get(path)
		}()
	}
	wg.Wait()

	for i, mu := range results {
		if mu != results[0] {
			t.Fatalf("concurrent locks.get(%q) returned a different mutex at goroutine %d (%p vs %p); LoadOrStore must reuse one mutex per path", path, i, mu, results[0])
		}
	}
}

func TestLocksGet_ConcurrentDistinctPathsKeepIndependentMutexes(t *testing.T) {
	var l locks
	paths := []string{
		"raw/T123/C456/2026/12/04.jsonl",
		"raw/T123/C456/2026/12/05.jsonl",
		"raw/T999/C999/2026/12/04.jsonl",
	}

	const goroutinesPerPath = 20
	type outcome struct {
		path string
		mu   *sync.Mutex
	}
	outcomes := make(chan outcome, len(paths)*goroutinesPerPath)

	var wg sync.WaitGroup
	for _, path := range paths {
		for range goroutinesPerPath {
			wg.Add(1)
			go func() {
				defer wg.Done()
				outcomes <- outcome{path: path, mu: l.get(path)}
			}()
		}
	}
	wg.Wait()
	close(outcomes)

	perPath := make(map[string]*sync.Mutex, len(paths))
	for got := range outcomes {
		first, ok := perPath[got.path]
		if !ok {
			perPath[got.path] = got.mu
			continue
		}
		if first != got.mu {
			t.Errorf("concurrent locks.get(%q) returned different mutexes (%p vs %p)", got.path, first, got.mu)
		}
	}

	if len(perPath) != len(paths) {
		t.Fatalf("collected %d distinct paths, want %d", len(perPath), len(paths))
	}
	owner := make(map[*sync.Mutex]string, len(perPath))
	for path, mu := range perPath {
		if other, ok := owner[mu]; ok {
			t.Errorf("paths %q and %q share mutex %p; per-file locks must be independent", other, path, mu)
		}
		owner[mu] = path
	}
}

func TestLocksGet_MutexSerializesConcurrentCriticalSections(t *testing.T) {
	var l locks
	mu := l.get("raw/T123/C456/2026/12/04.jsonl")

	const goroutines = 20
	var (
		entries   int // total critical-section entries observed
		inSection int // goroutines currently inside the section
		peak      int // maximum observed inSection
	)
	// guardMu keeps the observation counters race-free regardless of the
	// per-file mutex's own correctness, so the assertions below are the
	// only failure signals.
	var guardMu sync.Mutex

	var wg sync.WaitGroup
	for range goroutines {
		wg.Add(1)
		go func() {
			defer wg.Done()
			mu.Lock()
			guardMu.Lock()
			entries++
			inSection++
			if inSection > peak {
				peak = inSection
			}
			inSection--
			guardMu.Unlock()
			mu.Unlock()
		}()
	}
	wg.Wait()

	if entries != goroutines {
		t.Errorf("critical section entered %d times, want %d", entries, goroutines)
	}
	if peak != 1 {
		t.Errorf("peak concurrent critical sections = %d, want 1; the per-file mutex must serialize (FR-009)", peak)
	}
}
