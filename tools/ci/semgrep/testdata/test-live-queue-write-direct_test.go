//go:build semgrep_fixture

package fixture

import (
	"context"
	"testing"
)

// client is a sink with the two queue writes.
type client struct{}

// RemoveQueueItem is a stub write.
func (client) RemoveQueueItem(context.Context, int32) error { return nil }

// ForceImport is a stub write.
func (client) ForceImport(context.Context, string) (int, error) { return 0, nil }

// sweeper is a stub queue service.
type sweeper struct{}

// SweepAll is a stub sweep.
func (sweeper) SweepAll(context.Context) error { return nil }

// recClient wraps the client the way the recording wrapper of the live tests does.
type recClient struct{ inner client }

// RemoveQueueItem forwards the removal: a wrapper method is no finding.
func (r *recClient) RemoveQueueItem(ctx context.Context, id int32) error {
	// ok: test-live-queue-write-direct
	return r.inner.RemoveQueueItem(ctx, id)
}

// ForceImport forwards the import: a wrapper method is no finding.
func (r *recClient) ForceImport(ctx context.Context, id string) (int, error) {
	// ok: test-live-queue-write-direct
	return r.inner.ForceImport(ctx, id)
}

// TestLiveX removes a queue item itself.
func TestLiveX(t *testing.T) {
	c := client{}
	// ruleid: test-live-queue-write-direct
	_ = c.RemoveQueueItem(t.Context(), 1)
}

// checkLiveX imports itself.
func checkLiveX(t *testing.T, c client) int {
	// ruleid: test-live-queue-write-direct
	n, _ := c.ForceImport(t.Context(), "dl")
	return n
}

// TestLiveY imports inside a subtest closure.
func TestLiveY(t *testing.T) {
	c := client{}
	t.Run("sub", func(t *testing.T) {
		// ruleid: test-live-queue-write-direct
		_, _ = c.ForceImport(t.Context(), "dl")
	})
}

// TestForceImport is a unit test of the client: no finding.
func TestForceImport(t *testing.T) {
	c := client{}
	// ok: test-live-queue-write-direct
	_, _ = c.ForceImport(t.Context(), "dl")
}

// TestLiveSweep drives the service: no finding.
func TestLiveSweep(t *testing.T) {
	// ok: test-live-queue-write-direct
	_ = sweeper{}.SweepAll(t.Context())
}

// TestDeliverQueue holds "liver" in lower case only: no finding.
func TestDeliverQueue(t *testing.T) {
	c := client{}
	// ok: test-live-queue-write-direct
	_ = c.RemoveQueueItem(t.Context(), 2)
}
