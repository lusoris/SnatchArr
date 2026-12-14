//go:build semgrep_fixture

package fixture

import (
	"context"
	"testing"
	"time"
)

// testSubsecondRunDeadline holds the calls the test-subsecond-run-deadline
// rule must refuse sub-second, negative, and zero deadlines over t.Context().
// It must allow deadlines of one second or more.
func testSubsecondRunDeadline(t *testing.T) {
	// ruleid: test-subsecond-run-deadline
	_, _ = context.WithTimeout(t.Context(), 50*time.Millisecond)

	// ruleid: test-subsecond-run-deadline
	_, _ = context.WithTimeout(t.Context(), 500*time.Microsecond)

	// ruleid: test-subsecond-run-deadline
	_, _ = context.WithTimeout(t.Context(), 100*time.Nanosecond)

	// ruleid: test-subsecond-run-deadline
	_, _ = context.WithTimeout(t.Context(), time.Millisecond*50)

	// ruleid: test-subsecond-run-deadline
	_, _ = context.WithTimeout(t.Context(), time.Second/2)

	// ruleid: test-subsecond-run-deadline
	_, _ = context.WithTimeout(t.Context(), time.Second/-2)

	// ruleid: test-subsecond-run-deadline
	_, _ = context.WithTimeout(t.Context(), time.Second/-1)

	// ruleid: test-subsecond-run-deadline
	_, _ = context.WithTimeout(t.Context(), time.Second/1000000001)

	// ruleid: test-subsecond-run-deadline
	_, _ = context.WithTimeout(t.Context(), -1*time.Second)

	// ruleid: test-subsecond-run-deadline
	_, _ = context.WithTimeout(t.Context(), 0*time.Second)

	// ruleid: test-subsecond-run-deadline
	_, _ = context.WithTimeout(t.Context(), time.Second*-3)

	// ok: test-subsecond-run-deadline
	_, _ = context.WithTimeout(t.Context(), 10*time.Second)

	// ok: test-subsecond-run-deadline
	_, _ = context.WithTimeout(t.Context(), 1000000*time.Microsecond)

	// ok: test-subsecond-run-deadline
	_, _ = context.WithTimeout(t.Context(), 2000000000*time.Nanosecond)

	// ok: test-subsecond-run-deadline
	_, _ = context.WithTimeout(t.Context(), time.Second/1)

	// ok: test-subsecond-run-deadline
	_, _ = context.WithTimeout(t.Context(), 1000*time.Millisecond)

	// ok: test-subsecond-run-deadline
	_, _ = context.WithTimeout(t.Context(), 5*time.Second)

	// ok: test-subsecond-run-deadline
	_, _ = context.WithTimeout(t.Context(), 1*time.Second)

	// ok: test-subsecond-run-deadline
	_, _ = context.WithTimeout(t.Context(), time.Second*10)
}

// testZeroAndUnaryNegativeRunDeadlines covers bare zero, typed zero, and
// unary-negative deadline expressions over t.Context(), plus a multi-second
// typed-duration product.
func testZeroAndUnaryNegativeRunDeadlines(t *testing.T) {
	// ruleid: test-subsecond-run-deadline
	_, _ = context.WithTimeout(t.Context(), 0)

	// ruleid: test-subsecond-run-deadline
	_, _ = context.WithTimeout(t.Context(), -time.Second)

	// ruleid: test-subsecond-run-deadline
	_, _ = context.WithTimeout(t.Context(), -time.Millisecond)

	// ruleid: test-subsecond-run-deadline
	_, _ = context.WithTimeout(t.Context(), time.Duration(0))

	// ruleid: test-subsecond-run-deadline
	_, _ = context.WithTimeout(t.Context(), -(2 * time.Second))

	// ruleid: test-subsecond-run-deadline
	_, _ = context.WithTimeout(t.Context(), -(-2 * time.Second))

	// ok: test-subsecond-run-deadline
	_, _ = context.WithTimeout(t.Context(), time.Duration(5)*time.Second)
}
