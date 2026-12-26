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

// forceImportLiveEnv names the file tools/e2e/forceimport_live.sh writes: the real Sonarr
// and Radarr it started and the ID-matched download it left in each queue.
const forceImportLiveEnv = "SNATCHARR_FORCEIMPORT_LIVE"

// liveImport is one ID-matched download on a real *arr. Files is the number of files the
// import must send. ExtraLine and SkipImport are the harness's planted cases: an extra
// status line must keep the item out of id_matched, and an import never sent must leave
// the item in the queue. APIKey is not in the harness file: liveKey reads it from the
// environment.
type liveImport struct {
	Kind       domain.AppKind `json:"kind"`
	URL        string         `json:"url"`
	APIKey     string         `json:"-"`
	DownloadID string         `json:"download_id"`
	Files      int            `json:"files"`
	ExtraLine  string         `json:"extra_line"`
	SkipImport bool           `json:"skip_import"`
}

// TestLiveForceImport drives the production write path of rule id_matched (ADR-0013)
// against real Sonarr and Radarr through queue.Service.SweepAll: queue read, sweep in act
// mode, ManualImport with the arguments the service chose, read-back.
// It runs in `make arr-forceimport-live`, which starts the apps and fails when this test
// skipped.
func TestLiveForceImport(t *testing.T) {
	t.Parallel()
	path := os.Getenv(forceImportLiveEnv)
	if path == "" {
		t.Skip(forceImportLiveEnv + " is not set; run make arr-forceimport-live")
	}
	raw, err := os.ReadFile(path) //nolint:gosec // G304 -- the harness names its own file.
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var cases []liveImport
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	seen := map[domain.AppKind]bool{}
	p := arrclient.NewGoenvoyProber(arrclient.Options{Timeout: 30 * time.Second})
	for _, c := range cases {
		seen[c.Kind] = true
		t.Run(string(c.Kind), func(t *testing.T) {
			t.Parallel()
			checkLiveImport(t, p, c)
		})
	}
	for _, kind := range []domain.AppKind{domain.KindSonarr, domain.KindRadarr} {
		if !seen[kind] {
			t.Errorf("%s: no ID-matched download in %s", kind, path)
		}
	}
}

// importSettings returns the queue settings of the case: rule id_matched in act mode with
// one strike. The skip plant moves into the settings: skip_import puts the rule in observe
// mode, so the service never sends the import.
func importSettings(c liveImport) queue.Settings {
	mode := queue.ModeAct
	if c.SkipImport {
		mode = queue.ModeObserve
	}
	s := queue.DefaultSettings()
	s.Enabled, s.Grace = true, 0
	s.Rules[queue.RuleIDMatched] = queue.RuleSettings{Mode: mode, Threshold: 1, Blocklist: nil}
	return s
}

// checkLiveImport reads the queue, sweeps once through queue.Service.SweepAll in act mode,
// checks the import the service sent and reads the queue back.
func checkLiveImport(t *testing.T, p *arrclient.GoenvoyProber, c liveImport) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	c.APIKey = liveKey(t, c.Kind)
	items := liveItems(ctx, t, p, c)
	if len(items) == 0 {
		t.Fatalf("download %s is not in the queue", c.DownloadID)
	}
	arr := &recArr{ArrClient: p, extraLine: c.ExtraLine, extraFor: c.DownloadID}
	ls := newLiveSweep(t, arr, c.Kind, c.URL, importSettings(c))
	if err := ls.svc.SweepAll(ctx); err != nil {
		t.Fatalf("download %s: sweep: %v", c.DownloadID, err)
	}
	checkImportSent(t, ls, c, items[0])
	waitImported(ctx, t, p, c)
}

// checkImportSent requires what the sweep must have sent: exactly one import by rule
// id_matched, in clean mode, of the downloadId as the queue gave it (the *arr matches it
// case-sensitively and lists the hash in upper case), with c.Files files accepted. In the
// skip plant the rule observes: no import, one would-import.
func checkImportSent(t *testing.T, ls liveSweep, c liveImport, it queue.Item) {
	t.Helper()
	sent := ls.arr.importsSent()
	if c.SkipImport {
		if len(sent) != 0 || ls.metrics.imported("would_import") != 1 {
			t.Fatalf("download %s: observe mode sent %d imports and %d would-imports, want 0 and 1",
				c.DownloadID, len(sent), ls.metrics.imported("would_import"))
		}
		return
	}
	if len(sent) == 0 {
		t.Fatalf("download %s is not id-matched: the sweep sent no import, status lines %q, extra line %q",
			c.DownloadID, it.StatusLines, c.ExtraLine)
	}
	got := sent[0]
	if got.err != nil {
		t.Fatalf("force import %s: %v", got.downloadID, got.err)
	}
	if len(sent) != 1 || got.downloadID != it.DownloadID || got.mode != queue.ImportModeClean {
		t.Fatalf("download %s: want one %s import of %q, got %+v", c.DownloadID, queue.ImportModeClean, it.DownloadID, sent)
	}
	if !ls.events.importedBy(queue.RuleIDMatched) {
		t.Fatalf("download %s: no import event by rule %s", c.DownloadID, queue.RuleIDMatched)
	}
	if got.files != c.Files {
		t.Errorf("force import sent %d files, want %d", got.files, c.Files)
	}
}

// waitImported reads the queue back until the download has left it: the command runs
// asynchronously, so only the read-back proves the import.
func waitImported(ctx context.Context, t *testing.T, p *arrclient.GoenvoyProber, c liveImport) {
	t.Helper()
	const polls, every = 40, 3 * time.Second
	for range polls {
		if len(liveItems(ctx, t, p, c)) == 0 {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("download %s: %v", c.DownloadID, ctx.Err())
		case <-time.After(every):
		}
	}
	t.Fatalf("download %s is still in the queue %s after the import", c.DownloadID, polls*every)
}

// liveItems returns the queue items of the case's download.
func liveItems(ctx context.Context, t *testing.T, p *arrclient.GoenvoyProber, c liveImport) []queue.Item {
	t.Helper()
	all, err := p.Queue(ctx, c.Kind, c.URL, c.APIKey, 5, 50)
	if err != nil {
		t.Fatalf("read queue: %v", err)
	}
	var out []queue.Item
	for _, it := range all {
		if strings.EqualFold(it.DownloadID, c.DownloadID) {
			out = append(out, it)
		}
	}
	return out
}
