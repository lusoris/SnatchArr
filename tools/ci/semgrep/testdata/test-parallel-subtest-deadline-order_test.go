//go:build semgrep_fixture

package fixture

import (
	"context"
	"testing"
	"time"
)

func useOrderedDeadline(context.Context) error { return nil }

// testParallelSubtestLateDeadline: the parent assigns the captured deadline
// context after t.Run; the parallel subtest resumes after the parent returns
// and the deadline has been running since the assignment.
func testParallelSubtestLateDeadline(t *testing.T) {
	var ctx context.Context
	var cancel context.CancelFunc

	t.Run("late", func(t *testing.T) {
		t.Parallel()
		// ruleid: test-parallel-subtest-deadline-order
		_ = useOrderedDeadline(ctx)
	})

	ctx, cancel = context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)
	// ok: test-parallel-subtest-deadline-order
	_ = useOrderedDeadline(ctx)
}

func testParallelSubtestLateDeclaredDeadline(t *testing.T) {
	var ctx context.Context

	t.Run("late declared", func(t *testing.T) {
		t.Parallel()
		// ruleid: test-parallel-subtest-deadline-order
		_ = useOrderedDeadline(ctx)
	})

	ctx, cancel := context.WithDeadline(t.Context(), time.Unix(0, 0))
	t.Cleanup(cancel)
}

// testParallelSubtestNestedDeadline: a parallel subtest makes a deadline
// after its own t.Parallel(); its own uses are fine, but a nested parallel
// subtest waits for it to return while that deadline runs.
func testParallelSubtestNestedDeadline(t *testing.T) {
	t.Run("outer", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		// ok: test-parallel-subtest-deadline-order
		_ = useOrderedDeadline(ctx)

		t.Run("leaf", func(t *testing.T) {
			t.Parallel()
			// ruleid: test-parallel-subtest-deadline-order
			_ = useOrderedDeadline(ctx)
		})

		t.Run("own leaf", func(t *testing.T) {
			t.Parallel()
			leaf, stop := context.WithTimeout(t.Context(), 30*time.Second)
			defer stop()
			// ok: test-parallel-subtest-deadline-order
			_ = useOrderedDeadline(leaf)
		})
	})
}

// testParallelSubtestNestedAssignedDeadline: the nested shape with an
// assignment to a context declared before the subtest's own t.Parallel().
func testParallelSubtestNestedAssignedDeadline(t *testing.T) {
	t.Run("outer", func(t *testing.T) {
		var ctx context.Context
		var cancel context.CancelFunc
		t.Parallel()
		ctx, cancel = context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()

		t.Run("leaf", func(t *testing.T) {
			t.Parallel()
			// ruleid: test-parallel-subtest-deadline-order
			_ = useOrderedDeadline(ctx)
		})
	})
}

// testParallelSubtestOrderedSequential: a deadline assigned after a
// sequential subtest is not shared with a waiting subtest.
func testParallelSubtestOrderedSequential(t *testing.T) {
	var ctx context.Context

	t.Run("sequential", func(t *testing.T) {
		// ok: test-parallel-subtest-deadline-order
		_ = useOrderedDeadline(ctx)
	})

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	_ = useOrderedDeadline(ctx)
}

// testParallelSubtestSiblingShadow: a deadline declared with := inside a
// later sibling subtest is a new variable of that subtest, not a late
// assignment of the captured one.
func testParallelSubtestSiblingShadow(t *testing.T) {
	ctx := t.Context()

	t.Run("first", func(t *testing.T) {
		t.Parallel()
		// ok: test-parallel-subtest-deadline-order
		_ = useOrderedDeadline(ctx)
	})

	t.Run("second", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		// ok: test-parallel-subtest-deadline-order
		_ = useOrderedDeadline(ctx)
	})
}
