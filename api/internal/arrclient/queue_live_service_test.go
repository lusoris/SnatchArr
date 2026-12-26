// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package arrclient_test

import (
	"context"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jonboulle/clockwork"

	"github.com/lusoris/SnatchArr/api/internal/domain"
	"github.com/lusoris/SnatchArr/api/internal/events"
	"github.com/lusoris/SnatchArr/api/internal/queue"
)

// liveKeyEnv names the environment variable that holds the API key of a kind: the harness
// reads each key from the app's config.xml and passes it only through the environment, so
// no file it writes holds an *arr key.
var liveKeyEnv = map[domain.AppKind]string{
	domain.KindSonarr: "SNATCHARR_LIVE_KEY_SONARR",
	domain.KindRadarr: "SNATCHARR_LIVE_KEY_RADARR",
}

// liveKey returns the API key of the real *arr of a kind and fails the test when the
// harness did not set it.
func liveKey(t *testing.T, kind domain.AppKind) string {
	t.Helper()
	name, ok := liveKeyEnv[kind]
	if !ok {
		t.Fatalf("no API key variable for kind %q", kind)
	}
	key := os.Getenv(name)
	if key == "" {
		t.Fatalf("%s is empty; run make arr-forceimport-live", name)
	}
	return key
}

// liveClock is the real wall clock of golusoris core/clock (a clockwork clock), the one
// time source of the live tests.
func liveClock() clockwork.Clock { return clockwork.NewRealClock() }

// memStore is an in-memory queue.StoreInterface: fixed settings, strikes kept per download
// ID the way queue.Store.Record keeps them (every decision with a download ID persists its
// next state; a removed download is forgotten).
type memStore struct {
	mu       sync.Mutex
	settings queue.Settings
	strikes  map[string]queue.Strike
}

var _ queue.StoreInterface = (*memStore)(nil)

// newMemStore returns a memStore that serves cfg as the instance's settings.
func newMemStore(cfg queue.Settings) *memStore {
	return &memStore{settings: cfg, strikes: map[string]queue.Strike{}}
}

// Settings returns the fixed settings.
func (m *memStore) Settings(context.Context, uuid.UUID) (queue.Settings, error) {
	return m.settings, nil
}

// Strikes returns a copy of the stored strikes.
func (m *memStore) Strikes(context.Context, uuid.UUID) (map[string]queue.Strike, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make(map[string]queue.Strike, len(m.strikes))
	maps.Copy(out, m.strikes)
	return out, nil
}

// Record keeps the next strike state of every decision that names a download.
func (m *memStore) Record(_ context.Context, _ uuid.UUID, ds []queue.Decision) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, d := range ds {
		if d.DownloadID != "" {
			m.strikes[d.DownloadID] = d.Next
		}
	}
	return nil
}

// Forget drops the strike of a removed download.
func (m *memStore) Forget(_ context.Context, _ uuid.UUID, downloadID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.strikes, downloadID)
	return nil
}

// strikeCount returns the number of downloads with a stored strike state.
func (m *memStore) strikeCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.strikes)
}

// OutputCursor has no cursor: the live sweep checks no output paths.
func (*memStore) OutputCursor(context.Context, uuid.UUID) (string, error) { return "", nil }

// SetOutputCursor discards the cursor.
func (*memStore) SetOutputCursor(context.Context, uuid.UUID, string, time.Time) error { return nil }

// Purge expires nothing.
func (*memStore) Purge(context.Context, int) (int64, error) { return 0, nil }

// DownloadPriorityPreset returns the default preset.
func (*memStore) DownloadPriorityPreset(context.Context) (domain.PriorityPreset, error) {
	return domain.MediaFirstPreset(), nil
}

// oneInstance is a queue.InstanceSource with a single enabled instance.
type oneInstance struct{ inst queue.Instance }

// ListEnabledInstances returns the one instance.
func (o oneInstance) ListEnabledInstances(context.Context) ([]queue.Instance, error) {
	return []queue.Instance{o.inst}, nil
}

// EnabledInstance returns the one instance.
func (o oneInstance) EnabledInstance(context.Context, uuid.UUID) (queue.Instance, error) {
	return o.inst, nil
}

// recEvents keeps the events the service publishes.
type recEvents struct {
	mu     sync.Mutex
	frames []events.Frame
}

// Publish keeps the frame.
func (r *recEvents) Publish(_ context.Context, f events.Frame) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.frames = append(r.frames, f)
}

// importedBy reports whether the service published an import event whose detail names rule.
func (r *recEvents) importedBy(rule queue.Rule) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, f := range r.frames {
		if f.Type == "queue_item_imported" && strings.HasSuffix(f.Detail, " by rule "+string(rule)) {
			return true
		}
	}
	return false
}

// recMetrics is a queue.MetricsRecorder that counts removals by rule and result, and imports by result.
type recMetrics struct {
	mu       sync.Mutex
	removals map[string]int
	imports  map[string]int
}

var _ queue.MetricsRecorder = (*recMetrics)(nil)

// QueueRemoval counts one removal by rule and result.
func (r *recMetrics) QueueRemoval(_, rule, result string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.removals == nil {
		r.removals = map[string]int{}
	}
	r.removals[rule+"/"+result]++
}

// removed returns how many removals by rule finished with result.
func (r *recMetrics) removed(rule queue.Rule, result string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.removals[string(rule)+"/"+result]
}

// QueueStruck ignores the metric.
func (*recMetrics) QueueStruck(string, string, string) {}

// QueueSkipped ignores the metric.
func (*recMetrics) QueueSkipped(string, string) {}

// QueueImport counts one import outcome by result.
func (r *recMetrics) QueueImport(_, result string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.imports == nil {
		r.imports = map[string]int{}
	}
	r.imports[result]++
}

// imported returns how many import outcomes finished with result.
func (r *recMetrics) imported(result string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.imports[result]
}

// QueueOutputCheckInit ignores the metric.
func (*recMetrics) QueueOutputCheckInit(string, []string) {}

// QueueOutputCheck ignores the metric.
func (*recMetrics) QueueOutputCheck(string, string) {}

// QueueOutputNotVisibleAt ignores the metric.
func (*recMetrics) QueueOutputNotVisibleAt(string, time.Time) {}

// sentImport is one force import the service sent and what the *arr answered.
type sentImport struct {
	downloadID string
	mode       queue.ImportMode
	files      int
	err        error
}

// recArr wraps the production client and records the removals and imports the service
// sends, so the test can check what handleRemoval and handleImport forwarded. extraLine,
// when set, is added to the status lines of every queue item of download extraFor: the
// planted case of a second status line, applied where the service reads the queue.
type recArr struct {
	queue.ArrClient
	extraLine string
	extraFor  string
	mu        sync.Mutex
	removals  int
	blocklist bool
	research  bool
	imports   []sentImport
}

// Queue reads the real queue and adds the planted status line.
func (a *recArr) Queue(ctx context.Context, kind domain.AppKind, baseURL, apiKey string, maxPages, pageSize int) ([]queue.Item, error) {
	items, err := a.ArrClient.Queue(ctx, kind, baseURL, apiKey, maxPages, pageSize)
	if a.extraLine == "" {
		return items, err
	}
	for i := range items {
		if strings.EqualFold(items[i].DownloadID, a.extraFor) {
			items[i].StatusLines = append(items[i].StatusLines, a.extraLine)
		}
	}
	return items, err
}

// RemoveQueueItem records the flags and forwards the removal to the real *arr.
func (a *recArr) RemoveQueueItem(ctx context.Context, kind domain.AppKind, baseURL, apiKey string, id int32, blocklist, research bool) error {
	a.mu.Lock()
	a.removals++
	a.blocklist, a.research = blocklist, research
	a.mu.Unlock()
	return a.ArrClient.RemoveQueueItem(ctx, kind, baseURL, apiKey, id, blocklist, research)
}

// ForceImport forwards the import to the real *arr and records it with the answer.
func (a *recArr) ForceImport(ctx context.Context, kind domain.AppKind, baseURL, apiKey, downloadID string, mode queue.ImportMode) (int, error) {
	n, err := a.ArrClient.ForceImport(ctx, kind, baseURL, apiKey, downloadID, mode)
	a.mu.Lock()
	a.imports = append(a.imports, sentImport{downloadID: downloadID, mode: mode, files: n, err: err})
	a.mu.Unlock()
	return n, err
}

// sent returns the removal count and the flags of the last removal.
func (a *recArr) sent() (n int, blocklist, research bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.removals, a.blocklist, a.research
}

// importsSent returns a copy of the imports the service sent.
func (a *recArr) importsSent() []sentImport {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.imports)
}
