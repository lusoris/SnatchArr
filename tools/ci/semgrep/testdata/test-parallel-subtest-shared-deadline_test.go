//go:build semgrep_fixture

package fixture

import (
	"context"
	"testing"
	"time"
)

func useSharedDeadline(context.Context) error { return nil }

// testParallelSubtestSharedDeadline holds the shapes the
// test-parallel-subtest-shared-deadline rule must refuse: a deadline context
// made before t.Run and used inside a subtest that calls t.Parallel. It must
// allow a deadline made inside the subtest, a parent deadline used by a
// subtest that runs in sequence, and a parent context without a deadline.
func testParallelSubtestSharedDeadline(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)

	for _, name := range []string{"a", "b"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			// ruleid: test-parallel-subtest-shared-deadline
			if err := useSharedDeadline(ctx); err != nil {
				t.Fatal(err)
			}
		})
	}

	t.Run("single", func(t *testing.T) {
		t.Parallel()
		// ruleid: test-parallel-subtest-shared-deadline
		_ = useSharedDeadline(ctx)
	})

	// ok: test-parallel-subtest-shared-deadline
	_ = useSharedDeadline(ctx)

	t.Run("sequential", func(t *testing.T) {
		// ok: test-parallel-subtest-shared-deadline
		_ = useSharedDeadline(ctx)
	})
}

func testParallelSubtestSharedDeadlineAt(t *testing.T) {
	var ctx context.Context
	var cancel context.CancelFunc
	ctx, cancel = context.WithDeadline(t.Context(), time.Unix(0, 0))
	defer cancel()

	t.Run("assigned", func(t *testing.T) {
		t.Parallel()
		// ruleid: test-parallel-subtest-shared-deadline
		_ = useSharedDeadline(ctx)
	})
}

func testParallelSubtestOwnDeadline(t *testing.T) {
	base := t.Context()

	t.Run("own", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		// ok: test-parallel-subtest-shared-deadline
		_ = useSharedDeadline(ctx)
	})

	t.Run("no deadline", func(t *testing.T) {
		t.Parallel()
		// ok: test-parallel-subtest-shared-deadline
		_ = useSharedDeadline(base)
	})
}

func testParallelSubtestShadowedDeadline(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	_ = useSharedDeadline(ctx)

	t.Run("shadow", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		// ok: test-parallel-subtest-shared-deadline
		_ = useSharedDeadline(ctx)
	})
}

func testParallelSubtestGroupDeadline(t *testing.T) {
	t.Run("group", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()

		t.Run("leaf", func(t *testing.T) {
			t.Parallel()
			// ruleid: test-parallel-subtest-shared-deadline
			_ = useSharedDeadline(ctx)
		})
	})
}
