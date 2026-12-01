// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package workergrpc

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/lusoris/SnatchArr/api/internal/buildinfo"
	"github.com/lusoris/SnatchArr/api/internal/domain"
	snatcharrv1 "github.com/lusoris/SnatchArr/api/internal/gen/snatcharr/v1"
	"github.com/lusoris/SnatchArr/api/internal/useragent"
)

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

// leaseUserAgent queues one Sonarr run, leases it and returns the User-Agent of the lease.
func leaseUserAgent(t *testing.T, f completeFixture) string {
	t.Helper()
	instID := seedInstanceOfKind(t, f, domain.KindSonarr, "sonarr-ua", nil)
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
	return lease.GetRun().GetUserAgent()
}
