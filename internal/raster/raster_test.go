package raster

import (
	"sync/atomic"
	"testing"
)

func TestParallelRowsCoversEveryRowOnce(t *testing.T) {
	for _, h := range []int{0, 1, 7, 100, 1001} {
		seen := make([]int32, h)
		ParallelRows(h, func(y0, y1 int) {
			for y := y0; y < y1; y++ {
				atomic.AddInt32(&seen[y], 1)
			}
		})
		for y, n := range seen {
			if n != 1 {
				t.Fatalf("h=%d: row %d visited %d times", h, y, n)
			}
		}
	}
}
