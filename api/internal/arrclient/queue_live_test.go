// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package arrclient_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/lusoris/SnatchArr/api/internal/arrclient"
	"github.com/lusoris/SnatchArr/api/internal/domain"
	"github.com/lusoris/SnatchArr/api/internal/queue"
)

// stalledLiveEnv names the file tools/e2e/forceimport_live.sh writes for the stalled
// removal stage: the real Sonarr and Radarr and the torrent each holds in its queue whose
// data the download client never finds (qBittorrent or Transmission, per the harness run).
// The file holds no API key; liveKey reads it from the environment.
const stalledLiveEnv = "SNATCHARR_STALLED_LIVE"

// liveStalled is one stalled torrent on a real *arr. SkipRemoval and NoBlocklist are the
// harness's planted cases, applied to the queue settings: a rule in observe mode never
// sends the removal and must leave the item queued, and a removal without the blocklist
// flag must leave the release off the *arr blocklist.
type liveStalled struct {
	Kind        domain.AppKind `json:"kind"`
	URL         string         `json:"url"`
	DownloadID  string         `json:"download_id"`
	SkipRemoval bool           `json:"skip_removal"`
	NoBlocklist bool           `json:"no_blocklist"`
}

// stalledGap is the wait between the two sweeps: the stalled rule strikes only when the
// second sweep finds no progress since the first.
const stalledGap = 5 * time.Second

// TestLiveStalledRemoval drives the production removal path of rule stalled against real
// Sonarr and Radarr through queue.Service.SweepAll: queue read, strike and removal with the
// rule's flags, two sweeps in act mode, read-back. The harness then checks that the download
// client dropped the torrent and the *arr blocklisted the release. It runs in
// `make arr-forceimport-live`, which fails when this test skipped.
func TestLiveStalledRemoval(t *testing.T) {
	t.Parallel()
	path := os.Getenv(stalledLiveEnv)
	if path == "" {
		t.Skip(stalledLiveEnv + " is not set; run make arr-forceimport-live")
	}
	raw, err := os.ReadFile(path) //nolint:gosec // G304 -- the harness names its own file.
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var cases []liveStalled
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	seen := map[domain.AppKind]bool{}
	p := arrclient.NewGoenvoyProber(arrclient.Options{Timeout: 30 * time.Second})
	for _, c := range cases {
		seen[c.Kind] = true
		t.Run(string(c.Kind), func(t *testing.T) {
			t.Parallel()
			checkLiveStalled(t, p, c)
		})
	}
	for _, kind := range []domain.AppKind{domain.KindSonarr, domain.KindRadarr} {
		if !seen[kind] {
			t.Errorf("%s: no stalled download in %s", kind, path)
		}
	}
}

// stalledSettings returns the queue settings of the case: rule stalled in act mode with
// one strike and the blocklist flag. The plants move into the settings: skip_removal puts
// the rule in observe mode, no_blocklist clears the flag.
func stalledSettings(c liveStalled) queue.Settings {
	block := !c.NoBlocklist
	mode := queue.ModeAct
	if c.SkipRemoval {
		mode = queue.ModeObserve
	}
	s := queue.DefaultSettings()
	s.Enabled, s.Grace = true, 0
	s.Rules[queue.RuleStalled] = queue.RuleSettings{Mode: mode, Threshold: 1, Blocklist: &block}
	return s
}

// liveSweep is the queue service under test with the fakes around it.
type liveSweep struct {
	svc     *queue.Service
	store   *memStore
	metrics *recMetrics
	events  *recEvents
	arr     *recArr
}

// newLiveSweep builds a queue.Service over arr (the recording wrapper of the production
// client) with one instance of kind at url, an in-memory store serving cfg and the real clock.
func newLiveSweep(t *testing.T, arr *recArr, kind domain.AppKind, url string, cfg queue.Settings) liveSweep {
	t.Helper()
	inst := queue.Instance{
		ID:      uuid.New(),
		Name:    string(kind),
		Kind:    kind,
		BaseURL: url,
		APIKey:  liveKey(t, kind),
	}
	ls := liveSweep{store: newMemStore(cfg), metrics: &recMetrics{}, events: &recEvents{}, arr: arr}
	ls.svc = queue.NewService(ls.store, oneInstance{inst: inst}, ls.arr, liveClock(), ls.events, ls.metrics, slog.New(slog.DiscardHandler))
	return ls
}

// checkLiveStalled sweeps the case's stalled download twice through queue.Service and reads the queue back.
func checkLiveStalled(t *testing.T, p *arrclient.GoenvoyProber, c liveStalled) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	li := liveImport{Kind: c.Kind, URL: c.URL, APIKey: liveKey(t, c.Kind), DownloadID: c.DownloadID}
	stalledItem(ctx, t, p, li)
	ls := newLiveSweep(t, &recArr{ArrClient: p}, c.Kind, c.URL, stalledSettings(c))
	sweepStalled(ctx, t, ls, c)
	waitRemoved(ctx, t, p, li)
}

// sweepStalled runs the two sweeps of the production strike flow: the first only records
// the baseline, the second finds no progress and removes the item through the service
// with the rule's flags (observe mode: strikes without a removal).
func sweepStalled(ctx context.Context, t *testing.T, ls liveSweep, c liveStalled) {
	t.Helper()
	if err := ls.svc.SweepAll(ctx); err != nil {
		t.Fatalf("stalled download %s: first sweep: %v", c.DownloadID, err)
	}
	n, _, _ := ls.arr.sent()
	if n != 0 || ls.metrics.removed(queue.RuleStalled, "ok") != 0 || ls.store.strikeCount() != 1 {
		t.Fatalf("stalled download %s: first sweep must only record the baseline, got %d removals, %d strikes",
			c.DownloadID, n, ls.store.strikeCount())
	}
	select {
	case <-ctx.Done():
		t.Fatalf("stalled download %s: %v", c.DownloadID, ctx.Err())
	case <-time.After(stalledGap):
	}
	if err := ls.svc.SweepAll(ctx); err != nil {
		t.Fatalf("stalled download %s: second sweep: %v", c.DownloadID, err)
	}
	checkStalledRemoval(t, ls, c)
}

// checkStalledRemoval requires what the second sweep must have done: one removal by rule
// stalled with the blocklist flag and no re-search, or none in the observe plant.
func checkStalledRemoval(t *testing.T, ls liveSweep, c liveStalled) {
	t.Helper()
	n, blocklist, research := ls.arr.sent()
	if c.SkipRemoval {
		if n != 0 {
			t.Fatalf("stalled download %s: observe mode sent %d removals", c.DownloadID, n)
		}
		return
	}
	if n != 1 || ls.metrics.removed(queue.RuleStalled, "ok") != 1 || blocklist == c.NoBlocklist || research {
		t.Fatalf("stalled download %s: want one removal by rule stalled with blocklist=%t, got %d (ok %d), blocklist %t, research %t",
			c.DownloadID, !c.NoBlocklist, n, ls.metrics.removed(queue.RuleStalled, "ok"), blocklist, research)
	}
}

// stalledItem reads the queue item of the download and requires it to be a stalled torrent:
// downloading, with data left. A download missing from the queue or already past
// downloading is not stalled.
func stalledItem(ctx context.Context, t *testing.T, p *arrclient.GoenvoyProber, c liveImport) queue.Item {
	t.Helper()
	items := liveItems(ctx, t, p, c)
	if len(items) != 1 {
		t.Fatalf("stalled download %s is not stalled: %d queue items", c.DownloadID, len(items))
	}
	it := items[0]
	if !strings.EqualFold(it.Protocol, "torrent") || !strings.EqualFold(it.TrackedDownloadState, "downloading") || it.SizeLeft <= 0 {
		t.Fatalf("stalled download %s is not stalled: protocol %q, state %q, size left %d",
			c.DownloadID, it.Protocol, it.TrackedDownloadState, it.SizeLeft)
	}
	return it
}

// waitRemoved reads the queue back until the download has left it.
func waitRemoved(ctx context.Context, t *testing.T, p *arrclient.GoenvoyProber, c liveImport) {
	t.Helper()
	const polls, every = 20, 2 * time.Second
	for range polls {
		if len(liveItems(ctx, t, p, c)) == 0 {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("stalled download %s: %v", c.DownloadID, ctx.Err())
		case <-time.After(every):
		}
	}
	t.Fatalf("stalled download %s was not removed from the queue within %s", c.DownloadID, polls*every)
}
