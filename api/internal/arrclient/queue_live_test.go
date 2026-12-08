// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package arrclient_test

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/lusoris/SnatchArr/api/internal/arrclient"
	"github.com/lusoris/SnatchArr/api/internal/domain"
	"github.com/lusoris/SnatchArr/api/internal/queue"
)

// stalledLiveEnv names the file tools/e2e/forceimport_live.sh writes for the stalled
// removal stage: the real Sonarr and Radarr and the torrent each holds in its queue whose
// data qBittorrent never finds.
const stalledLiveEnv = "SNATCHARR_STALLED_LIVE"

// liveStalled is one stalled torrent on a real *arr. SkipRemoval and NoBlocklist are the
// harness's planted cases: a removal never sent must leave the item queued, and a removal
// without the blocklist flag must leave the release off the *arr blocklist.
type liveStalled struct {
	Kind        domain.AppKind `json:"kind"`
	URL         string         `json:"url"`
	APIKey      string         `json:"api_key"`
	DownloadID  string         `json:"download_id"`
	SkipRemoval bool           `json:"skip_removal"`
	NoBlocklist bool           `json:"no_blocklist"`
}

// stalledGap is the wait between the two sweeps: the stalled rule strikes only when the
// second sweep finds no progress since the first.
const stalledGap = 5 * time.Second

// TestLiveStalledRemoval drives the production removal path of rule stalled against real
// Sonarr and Radarr: queue read, two sweeps in act mode, RemoveQueueItem with the
// decision's flags as the service sends them, read-back. The harness then checks that
// qBittorrent dropped the torrent and the *arr blocklisted the release. It runs in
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

func checkLiveStalled(t *testing.T, p *arrclient.GoenvoyProber, c liveStalled) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	li := liveImport{Kind: c.Kind, URL: c.URL, APIKey: c.APIKey, DownloadID: c.DownloadID}
	d := sweepStalled(ctx, t, p, li)
	if !c.SkipRemoval {
		// The flags the service passes in handleRemoval; the noblock plant drops the blocklist.
		err := p.RemoveQueueItem(ctx, c.Kind, c.URL, c.APIKey, d.ItemID, d.Blocklist && !c.NoBlocklist, d.Research)
		if err != nil {
			t.Fatalf("remove %s: %v", c.DownloadID, err)
		}
	}
	waitRemoved(ctx, t, p, li)
}

// sweepStalled runs the two sweeps of the production strike flow in act mode: the first
// records the baseline, the second finds no progress and decides the removal.
func sweepStalled(ctx context.Context, t *testing.T, p *arrclient.GoenvoyProber, c liveImport) queue.Decision {
	t.Helper()
	block := true
	s := queue.DefaultSettings()
	s.Enabled, s.Grace = true, 0
	s.Rules[queue.RuleStalled] = queue.RuleSettings{Mode: queue.ModeAct, Threshold: 1, Blocklist: &block}

	first := stalledItem(ctx, t, p, c)
	ds := queue.Sweep(s, []queue.Item{first}, nil, time.Now())
	if len(ds) != 1 || ds[0].Rule != "" || ds[0].Remove {
		t.Fatalf("stalled download %s: first sweep must only record the baseline, got %+v", c.DownloadID, ds)
	}
	prev := map[string]queue.Strike{first.DownloadID: ds[0].Next}
	select {
	case <-ctx.Done():
		t.Fatalf("stalled download %s: %v", c.DownloadID, ctx.Err())
	case <-time.After(stalledGap):
	}
	second := stalledItem(ctx, t, p, c)
	ds = queue.Sweep(s, []queue.Item{second}, prev, time.Now())
	if len(ds) != 1 || !wantsStalledRemoval(ds[0]) {
		t.Fatalf("stalled download %s: want rule stalled removing with blocklist, got %+v", c.DownloadID, ds)
	}
	return ds[0]
}

// wantsStalledRemoval reports a removal by rule stalled with the blocklist and no re-search.
func wantsStalledRemoval(d queue.Decision) bool {
	return d.Rule == queue.RuleStalled && d.Remove && d.Blocklist && !d.Research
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
