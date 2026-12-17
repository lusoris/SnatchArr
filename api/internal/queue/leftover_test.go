// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package queue_test

import (
	"context"
	"log/slog"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jonboulle/clockwork"

	"github.com/lusoris/SnatchArr/api/internal/domain"
	"github.com/lusoris/SnatchArr/api/internal/queue"
)

// libraryBeatsLines holds, per *arr kind, the status line its import check writes
// when the library file is as good as or better than the finished download
// (UpgradeSpecification of each *arr, wording as of 2026-12-17). Lidarr and
// Readarr reject on quality only and have no custom-format line.
var libraryBeatsLines = []struct {
	name string
	kind domain.AppKind
	line string
}{
	{"sonarr/custom_format", domain.KindSonarr, "Not a Custom Format upgrade for existing episode file(s). New: [English] (1830) do not improve on Existing: [German] (10000)"},
	{"sonarr/quality", domain.KindSonarr, "Not an upgrade for existing episode file(s). Existing quality: Bluray-1080p. New Quality WEBDL-1080p."},
	{"radarr/custom_format", domain.KindRadarr, "Not a Custom Format upgrade for existing movie file(s). New: [x265] (5055) do not improve on Existing: [Remux] (20600)"},
	{"radarr/quality", domain.KindRadarr, "Not an upgrade for existing movie file. Existing quality: Remux-2160p. New Quality Bluray-2160p."},
	{"radarr/after_rename", domain.KindRadarr, "Not a Custom Format upgrade for existing movie file(s). AfterRename: [x265] (3305) do not improve on Existing: [x265] (5055) even though BeforeRename: [x265, Repack] (5060) did."},
	{"lidarr/track_quality", domain.KindLidarr, "Not an upgrade for existing track file(s). New Quality is MP3-320"},
	{"lidarr/album", domain.KindLidarr, "Not an upgrade for existing album file(s)"},
	{"readarr/book", domain.KindReadarr, "Not an upgrade for existing book file(s)"},
	{"whisparr_v2/custom_format", domain.KindWhisparrV2, "Not a Custom Format upgrade for existing episode file(s). New: [] (0) do not improve on Existing: [] (100)"},
	{"whisparr_v3/custom_format", domain.KindWhisparrV3, "Not a Custom Format upgrade for existing movie file(s). New: [] (0) do not improve on Existing: [] (100)"},
}

// finishedItem is a finished download the *arr refuses to import with line.
func finishedItem(line string) queue.Item {
	return queue.Item{
		ID:                    7,
		DownloadID:            "dl-finished",
		Added:                 fixedNow.Add(-1 * time.Hour),
		Status:                "completed",
		TrackedDownloadStatus: "warning",
		TrackedDownloadState:  "importPending",
		Protocol:              "usenet",
		Size:                  1_110_937_773,
		Monitored:             true,
		Title:                 "Some.Release-GROUP",
		StatusLines:           []string{"Some.Release-GROUP", line},
		ReasonLines:           []string{line},
	}
}

// sweepOnce runs one service sweep of a single instance over items and returns
// the removals sent to the *arr.
func sweepOnce(t *testing.T, kind domain.AppKind, s queue.Settings, items []queue.Item) []fakeRemoval {
	t.Helper()
	inst := queue.Instance{ID: uuid.New(), Name: string(kind), Kind: kind, BaseURL: "http://arr.local", APIKey: "k"}
	st := newFakeStore()
	st.settings[inst.ID] = s
	arr := newFakeArrClient()
	arr.items[string(kind)+":"+inst.BaseURL] = items
	clk := clockwork.NewFakeClockAt(fixedNow)
	svc := newTestService(st, &fakeInstanceSource{instances: []queue.Instance{inst}}, arr, clk, &fakeEventPublisher{}, &fakeMetricsRecorder{})
	if err := svc.SweepAll(t.Context()); err != nil {
		t.Fatalf("SweepAll() error: %v", err)
	}
	return arr.removals
}

// modeSettings enables every rule in mode with the rule's own default blocklist.
func modeSettings(mode queue.Mode) queue.Settings {
	s := queue.DefaultSettings()
	s.Enabled = true
	for r, rs := range s.Rules {
		rs.Mode = mode
		rs.Blocklist = nil
		s.Rules[r] = rs
	}
	return s
}

// TestLibraryBeatsDownload checks for every *arr kind that a finished download the
// library already beats is removed and blocklisted without a re-search in act mode,
// and left alone in observe mode.
func TestLibraryBeatsDownload(t *testing.T) {
	t.Parallel()
	for _, tt := range libraryBeatsLines {
		t.Run("positive/"+tt.name, func(t *testing.T) {
			t.Parallel()
			got := sweepOnce(t, tt.kind, modeSettings(queue.ModeAct), []queue.Item{finishedItem(tt.line)})
			want := fakeRemoval{kind: tt.kind, id: 7, blocklist: true, research: false}
			if len(got) != 1 || got[0] != want {
				t.Fatalf("removals = %+v, want exactly %+v", got, want)
			}
		})
		t.Run("negative/observe/"+tt.name, func(t *testing.T) {
			t.Parallel()
			if got := sweepOnce(t, tt.kind, modeSettings(queue.ModeObserve), []queue.Item{finishedItem(tt.line)}); len(got) != 0 {
				t.Fatalf("removals = %+v, want none in observe mode", got)
			}
		})
	}
}

// TestLibraryBeatsDownloadLeavesOthers checks finished downloads that must stay:
// one the *arr is about to import, one with a disk problem next to the verdict and
// one still inside the grace period.
func TestLibraryBeatsDownloadLeavesOthers(t *testing.T) {
	t.Parallel()
	const verdict = "Not an upgrade for existing episode file(s)"
	ready := finishedItem("")
	ready.TrackedDownloadStatus = "ok"
	ready.StatusLines, ready.ReasonLines = nil, nil
	upgrade := ready
	upgrade.CustomFormatScore = 101
	upgrade.ExistingScore = new(int32(100))
	diskFull := finishedItem(verdict)
	diskFull.ReasonLines = []string{verdict, "Not enough free space"}
	young := finishedItem(verdict)
	young.Added = fixedNow.Add(-15*time.Minute + time.Second)
	tests := []struct {
		name string
		item queue.Item
	}{
		{"negative/about_to_import", ready},
		{"negative/real_upgrade", upgrade},
		{"negative/disk_problem_wins", diskFull},
		{"boundary/one_second_inside_grace", young},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := sweepOnce(t, domain.KindSonarr, modeSettings(queue.ModeAct), []queue.Item{tt.item}); len(got) != 0 {
				t.Fatalf("removals = %+v, want none", got)
			}
		})
	}
}

// grabbingArr is a *arr that grabs the best release of one item that is not on its
// blocklist whenever it looks for one, and keeps the blocklist its queue API fills.
type grabbingArr struct {
	*fakeArrClient
	releases  []queue.Item
	blocklist map[string]bool
	current   *queue.Item
	grabs     []string
}

func (a *grabbingArr) search() {
	for _, r := range a.releases {
		if a.blocklist[r.Title] {
			continue
		}
		r.ID = int32(len(a.grabs) + 1)
		r.DownloadID = "dl-" + strconv.Itoa(len(a.grabs)+1)
		a.current = &r
		a.grabs = append(a.grabs, r.Title)
		return
	}
}

func (a *grabbingArr) Queue(context.Context, domain.AppKind, string, string, int, int) ([]queue.Item, error) {
	if a.current == nil {
		return nil, nil
	}
	return []queue.Item{*a.current}, nil
}

func (a *grabbingArr) RemoveQueueItem(_ context.Context, _ domain.AppKind, _, _ string, id int32, blocklist, _ bool) error {
	if a.current == nil || a.current.ID != id {
		return domain.ErrNotFound
	}
	if blocklist {
		a.blocklist[a.current.Title] = true
	}
	a.current = nil
	return nil
}

// TestLibraryBeatsDownloadRepeatGrab replays the loop of #1581: the *arr looks for
// the item again (RSS sync or search) after each removal. With the default settings the *arr
// grabs each release once and then finds nothing; with blocklist switched off it
// grabs the same release after every search.
func TestLibraryBeatsDownloadRepeatGrab(t *testing.T) {
	t.Parallel()
	byScore := finishedItem("")
	byScore.TrackedDownloadStatus, byScore.TrackedDownloadState = "ok", "downloading"
	byScore.StatusLines, byScore.ReasonLines = nil, nil
	byScore.CustomFormatScore = 5055
	byScore.ExistingScore = new(int32(5055))
	byLine := finishedItem("Not a Custom Format upgrade for existing movie file(s). New: [x265] (5055) do not improve on Existing: [x265] (5055)")
	tests := []struct {
		name      string
		rule      queue.Rule
		item      queue.Item
		blocklist *bool
		want      []string
	}{
		{"positive/not_an_upgrade_default", queue.RuleNotAnUpgrade, byScore, nil, []string{"A", "B"}},
		{"positive/import_not_wanted_default", queue.RuleImportNotWanted, byLine, nil, []string{"A", "B"}},
		{"negative/not_an_upgrade_blocklist_off", queue.RuleNotAnUpgrade, byScore, new(false), []string{"A", "A", "A", "A"}},
		{"negative/import_not_wanted_blocklist_off", queue.RuleImportNotWanted, byLine, new(false), []string{"A", "A", "A", "A"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			inst := queue.Instance{ID: uuid.New(), Name: "radarr", Kind: domain.KindRadarr, BaseURL: "http://arr.local", APIKey: "k"}
			s := modeSettings(queue.ModeAct)
			s.Rules[tt.rule] = queue.RuleSettings{Mode: queue.ModeAct, Threshold: 1, Blocklist: tt.blocklist}
			st := newFakeStore()
			st.settings[inst.ID] = s
			first, second := tt.item, tt.item
			first.Title, second.Title = "A", "B"
			arr := &grabbingArr{fakeArrClient: newFakeArrClient(), releases: []queue.Item{first, second}, blocklist: map[string]bool{}}
			svc := queue.NewService(st, &fakeInstanceSource{instances: []queue.Instance{inst}}, arr,
				clockwork.NewFakeClockAt(fixedNow), &fakeEventPublisher{}, &fakeMetricsRecorder{}, slog.New(slog.DiscardHandler))
			for range 4 {
				arr.search()
				if err := svc.SweepAll(t.Context()); err != nil {
					t.Fatalf("SweepAll() error: %v", err)
				}
				if arr.current != nil {
					t.Fatalf("release %q still in the queue after the sweep", arr.current.Title)
				}
			}
			if !slices.Equal(arr.grabs, tt.want) {
				t.Errorf("grabs = %v, want %v", arr.grabs, tt.want)
			}
		})
	}
}
