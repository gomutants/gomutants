package coverage

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

// File deliberately named so it sorts before testmap_integration_test.go
// in alphabetical filename order. Go's test runner registers tests in
// that order, so this fast deadline test runs first; with -failfast (which
// gomutants always passes), a runaway-loop mutation on addBlocks's inner
// line counter trips here in milliseconds.

// TestTestMapAddBlocksLineLoopBounded exercises the inner line-stepping
// loop directly with a tight deadline.
func TestTestMapAddBlocksLineLoopBounded(t *testing.T) {
	tm := newTestMap(false)
	blocks := []Block{
		{File: "a.go", StartLine: 1, EndLine: 3, Count: 1},
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		tm.addBlocks(TestRef{Pkg: "p", Name: "TestX"}, blocks)
	}()
	select {
	case <-done:
	case <-time.After(100 * time.Millisecond):
		t.Fatal("addBlocks did not return within 100ms — line-counter mutation likely makes the loop unbounded")
	}

	for _, line := range []int{1, 2, 3} {
		pos := LinePos{File: "a.go", Line: line}
		if tm.index[pos] == nil {
			t.Errorf("line %d not indexed (pos %+v)", line, pos)
		}
	}
}

// TestRunParallelHonorsCancelAndZeroWorkers verifies runParallel returns early
// when ctx is cancelled, handles empty input, and clamps workers < 1 to 1.
func TestRunParallelHonorsCancelAndZeroWorkers(t *testing.T) {
	var calls atomic.Int32
	runParallel(context.Background(), 2, []int(nil), func(int, int) { calls.Add(1) })
	if calls.Load() != 0 {
		t.Fatalf("empty items invoked fn %d times, want 0", calls.Load())
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	runParallel(ctx, 2, []int{1, 2, 3}, func(int, int) { calls.Add(1) })
	if calls.Load() != 0 {
		t.Fatalf("cancelled ctx invoked fn %d times, want 0", calls.Load())
	}

	runParallel(context.Background(), 0, []int{10, 20}, func(id, _ int) {
		if id != 0 {
			t.Errorf("workers=0 assigned workerID %d, want 0", id)
		}
		time.Sleep(10 * time.Millisecond)
		calls.Add(1)
	})
	if calls.Load() != 2 {
		t.Fatalf("workers=0 processed %d items, want 2", calls.Load())
	}
}
