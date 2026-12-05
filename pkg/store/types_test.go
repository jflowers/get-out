package store

import "testing"

// TestNormalizePaging_ResolvesTheSharedPagingContract pins the paging
// contract every paged query routes through (store-queries FR-001 and
// FR-005): the limit default and clamp, the offset floor, and the offset
// cap beyond which a query yields no rows rather than scanning unbounded.
func TestNormalizePaging_ResolvesTheSharedPagingContract(t *testing.T) {
	tests := []struct {
		name       string
		limit      int
		offset     int
		wantLimit  int
		wantOffset int
		wantRun    bool
	}{
		{
			name:       "zero limit resolves to the default of 50",
			limit:      0,
			offset:     0,
			wantLimit:  defaultPagingLimit,
			wantOffset: 0,
			wantRun:    true,
		},
		{
			name:       "negative limit resolves to the default of 50",
			limit:      -5,
			offset:     0,
			wantLimit:  defaultPagingLimit,
			wantOffset: 0,
			wantRun:    true,
		},
		{
			name:       "explicit limit below the maximum passes through",
			limit:      25,
			offset:     0,
			wantLimit:  25,
			wantOffset: 0,
			wantRun:    true,
		},
		{
			name:       "limit at the maximum of 200 is unchanged",
			limit:      200,
			offset:     0,
			wantLimit:  200,
			wantOffset: 0,
			wantRun:    true,
		},
		{
			name:       "limit above the maximum clamps to 200",
			limit:      10000,
			offset:     0,
			wantLimit:  200,
			wantOffset: 0,
			wantRun:    true,
		},
		{
			name:       "negative offset resolves to zero",
			limit:      50,
			offset:     -5,
			wantLimit:  50,
			wantOffset: 0,
			wantRun:    true,
		},
		{
			name:       "offset at the maximum of 10000 still runs",
			limit:      50,
			offset:     10000,
			wantLimit:  50,
			wantOffset: 10000,
			wantRun:    true,
		},
		{
			name:       "offset above the maximum yields no rows",
			limit:      50,
			offset:     10001,
			wantLimit:  50,
			wantOffset: 10001,
			wantRun:    false,
		},
		{
			name:       "defaulted limit and refused offset compose",
			limit:      0,
			offset:     10001,
			wantLimit:  defaultPagingLimit,
			wantOffset: 10001,
			wantRun:    false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotLimit, gotOffset, gotRun := normalizePaging(tt.limit, tt.offset)
			if gotLimit != tt.wantLimit {
				t.Errorf("normalizePaging(%d, %d) limit = %d, want %d", tt.limit, tt.offset, gotLimit, tt.wantLimit)
			}
			if gotOffset != tt.wantOffset {
				t.Errorf("normalizePaging(%d, %d) offset = %d, want %d", tt.limit, tt.offset, gotOffset, tt.wantOffset)
			}
			if gotRun != tt.wantRun {
				t.Errorf("normalizePaging(%d, %d) runnable = %v, want %v", tt.limit, tt.offset, gotRun, tt.wantRun)
			}
		})
	}
}
