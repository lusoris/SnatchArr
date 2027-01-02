// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package workergrpc

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.uber.org/fx"
	"go.uber.org/fx/fxtest"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/golusoris/golusoris/core/clock"

	"github.com/lusoris/SnatchArr/api/internal/buildinfo"
	"github.com/lusoris/SnatchArr/api/internal/config"
	"github.com/lusoris/SnatchArr/api/internal/domain"
	snatcharrv1 "github.com/lusoris/SnatchArr/api/internal/gen/snatcharr/v1"
	"github.com/lusoris/SnatchArr/api/internal/settings"
	"github.com/lusoris/SnatchArr/api/internal/snatch"
	"github.com/lusoris/SnatchArr/api/internal/useragent"
)

// The production module must construct and start without an optional User-Agent provider.
func TestModuleWithoutUserAgentProviderLeasesDefault(t *testing.T) {
	t.Parallel()
	f := newPriorityFixture(t)
	info := buildinfo.Info{Version: "4.2.0"}
	var srv *Server
	app := fxtest.New(t,
		workerModuleSupplies(f, info),
		fx.Provide(func() clock.Clock { return f.clk }, settings.New),
		Module,
		fx.Populate(&srv),
	)
	app.RequireStart()
	t.Cleanup(app.RequireStop)
	instID := seedInstanceOfKind(t, f, domain.KindSonarr, "sonarr-graph-ua", nil)
	got, _ := leaseInstanceUserAgent(t, completeFixture{srv: srv, st: f.st, clk: f.clk}, instID)
	if want := useragent.Default(info); got != want {
		t.Errorf("lease User-Agent = %q, want %q", got, want)
	}
}

// TestModuleWiresUserAgentProviderLeasesOverride checks the production modules as one graph.
func TestModuleWiresUserAgentProviderLeasesOverride(t *testing.T) {
	t.Parallel()
	f := newPriorityFixture(t)
	info := buildinfo.Info{Version: "4.2.0"}
	var srv *Server
	var svc *settings.Service
	app := fxtest.New(t,
		workerModuleSupplies(f, info),
		fx.Provide(func() clock.Clock { return f.clk }),
		settings.Module, useragent.Module, Module,
		fx.Populate(&srv, &svc),
	)
	app.RequireStart()
	t.Cleanup(app.RequireStop)
	updateUserAgentSetting(t, svc, userAgentSettingCase{name: "override", apply: true, value: "custom/module-lease"})
	instID := seedInstanceOfKind(t, f, domain.KindSonarr, "sonarr-module-ua", nil)
	got, _ := leaseInstanceUserAgent(t, completeFixture{srv: srv, st: f.st, clk: f.clk}, instID)
	if got != "custom/module-lease" {
		t.Fatalf("lease User-Agent = %q, want custom/module-lease", got)
	}
}

// TestLeaseRunUserAgent checks the User-Agent a worker receives with a lease end to end: the run
// is queued in Postgres and leased through LeaseRun.
func TestLeaseRunUserAgent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		provider useragent.Provider
		info     buildinfo.Info
		want     string
	}{
		{name: "positive provider value reaches the lease", provider: &stubUserAgent{value: "custom/lease"}, want: "custom/lease"},
		{
			name: "negative no provider sends the versioned identity",
			info: buildinfo.Info{Version: "4"}, want: useragent.Default(buildinfo.Info{Version: "4"}),
		},
		{name: "boundary empty build info sends the dev identity", want: useragent.Default(buildinfo.Info{})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newPriorityFixture(t)
			f.srv.userAgentProvider = tc.provider
			f.srv.info = tc.info
			got := leaseUserAgent(t, f)
			if got != tc.want {
				t.Errorf("lease User-Agent = %q, want %q", got, tc.want)
			}
			if tc.provider == nil && tc.info.Version == "" && !strings.HasPrefix(got, "SnatchArr/dev ") {
				t.Errorf("lease User-Agent = %q, want the SnatchArr/dev identity", got)
			}
		})
	}
}

// TestLeaseRunUserAgentFollowsSetting changes the user_agent setting through settings.Service wired to
// useragent.Source by the production fx modules and checks that the next lease carries the resolved value.
// The fake clock never moves, so only the invalidation on Update can make a new value show inside the
// Source's 30 s cache.
func TestLeaseRunUserAgentFollowsSetting(t *testing.T) {
	t.Parallel()
	f := newPriorityFixture(t)
	info := buildinfo.Info{Version: "4"}
	svc := wireUserAgentSetting(t, f, info)
	instID := seedInstanceOfKind(t, f, domain.KindSonarr, "sonarr-ua", nil)
	def := useragent.Default(info)
	for _, tc := range []userAgentSettingCase{
		{name: "boundary start empty setting sends the versioned identity", want: def},
		{name: "positive changed setting reaches the next lease", apply: true, value: "custom/changed-ua", want: "custom/changed-ua"},
		{
			name: "negative rejected setting keeps the last value", apply: true, value: "bad\nvalue",
			wantErr: domain.ErrInvalid, want: "custom/changed-ua",
		},
		{name: "boundary blank setting falls back to the versioned identity", apply: true, value: "   ", want: def},
	} {
		tc.check(t, f, svc, instID)
	}
}

// userAgentSettingCase is one setting change followed by one lease.
type userAgentSettingCase struct {
	name    string
	apply   bool
	value   string
	wantErr error
	want    string
}

// check applies the case's setting change, leases one run, compares its User-Agent and completes the run.
func (tc userAgentSettingCase) check(t *testing.T, f completeFixture, svc *settings.Service, instID uuid.UUID) {
	t.Helper()
	if tc.apply {
		updateUserAgentSetting(t, svc, tc)
	}
	got, runID := leaseInstanceUserAgent(t, f, instID)
	if got != tc.want {
		t.Errorf("%s: lease User-Agent = %q, want %q", tc.name, got, tc.want)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if _, err := f.srv.runs.Complete(ctx, runID, "w-1", domain.RunDone, 0, "", nil); err != nil {
		t.Fatalf("%s: Complete leased run: %v", tc.name, err)
	}
}

// updateUserAgentSetting reads the settings, sets the case's user_agent and checks the Update result.
func updateUserAgentSetting(t *testing.T, svc *settings.Service, tc userAgentSettingCase) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cur, err := svc.Get(ctx)
	if err != nil {
		t.Fatalf("%s: settings Get: %v", tc.name, err)
	}
	cur.UserAgent = tc.value
	_, err = svc.Update(ctx, cur)
	switch {
	case tc.wantErr == nil && err != nil:
		t.Fatalf("%s: settings Update(user_agent=%q): %v, want success", tc.name, tc.value, err)
	case tc.wantErr != nil && !errors.Is(err, tc.wantErr):
		t.Fatalf("%s: settings Update(user_agent=%q) error = %v, want %v", tc.name, tc.value, err, tc.wantErr)
	}
}

// wireUserAgentSetting builds settings.Module and useragent.Module over the fixture store and clock, points the
// server's provider at the resulting Source and returns the settings service.
func wireUserAgentSetting(t *testing.T, f completeFixture, info buildinfo.Info) *settings.Service {
	t.Helper()
	var (
		svc *settings.Service
		src *useragent.Source
	)
	app := fxtest.New(t,
		fx.Supply(f.st, info, slog.New(slog.DiscardHandler)),
		fx.Provide(func() clock.Clock { return f.clk }),
		settings.Module,
		useragent.Module,
		fx.Populate(&svc, &src),
	)
	app.RequireStart()
	t.Cleanup(app.RequireStop)
	f.srv.userAgentProvider = src
	return svc
}

// workerModuleSupplies returns the dependency values shared by worker module integration tests.
func workerModuleSupplies(f completeFixture, info buildinfo.Info) fx.Option {
	return fx.Supply(f.srv.runs, f.srv.workers, f.srv.memory, f.srv.rec, f.srv.instances,
		f.srv.policies, f.srv.seerr, f.srv.m, f.st, info, config.Options{},
		slog.New(slog.DiscardHandler),
		// The server never listens, so it needs no certificate.
		grpc.NewServer(grpc.Creds(insecure.NewCredentials())),
		new(snatch.Budget), new(snatch.Planner))
}

// leaseUserAgent queues one Sonarr run, leases it and returns the User-Agent of the lease.
func leaseUserAgent(t *testing.T, f completeFixture) string {
	t.Helper()
	instID := seedInstanceOfKind(t, f, domain.KindSonarr, "sonarr-ua", nil)
	got, _ := leaseInstanceUserAgent(t, f, instID)
	return got
}

// leaseInstanceUserAgent queues one run for instID, leases it and returns the lease User-Agent and run id.
func leaseInstanceUserAgent(t *testing.T, f completeFixture, instID uuid.UUID) (string, uuid.UUID) {
	t.Helper()
	run := enqueuePriorityRun(t, f, instID)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	lease, err := f.srv.LeaseRun(ctx, &snatcharrv1.LeaseRunRequest{WorkerId: "w-1"})
	if err != nil || lease.GetRun() == nil {
		t.Fatalf("LeaseRun: run=%v, err=%v", lease.GetRun(), err)
	}
	if got := lease.GetRun().GetRunId(); got != run.ID.String() {
		t.Fatalf("leased run = %s, want %s", got, run.ID)
	}
	return lease.GetRun().GetUserAgent(), run.ID
}
