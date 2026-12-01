// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package dlclients

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/golusoris/golusoris/core/clock"

	"github.com/lusoris/SnatchArr/api/internal/buildinfo"
	"github.com/lusoris/SnatchArr/api/internal/domain"
	"github.com/lusoris/SnatchArr/api/internal/useragent"
)

// gatedReader answers the settings read with value once release is closed, or fails when the
// read context ends first.
type gatedReader struct {
	value   string
	release chan struct{}
}

func (r *gatedReader) Get(ctx context.Context) (domain.Settings, error) {
	select {
	case <-r.release:
		return domain.Settings{UserAgent: r.value}, nil
	case <-ctx.Done():
		return domain.Settings{}, ctx.Err()
	}
}

func TestCurrentUserAgentWaitCap(t *testing.T) {
	t.Parallel()
	info := buildinfo.Info{Version: "7"}
	cases := []struct {
		name     string
		source   bool
		released bool
		opEnded  bool
		want     string
	}{
		{name: "positive answered read returns the setting", source: true, released: true, want: "custom/ua"},
		{name: "negative cold read returns the build identity within the cap", source: true, want: useragent.Default(info)},
		{name: "negative no source keeps the fixed identity", want: useragent.Default(info)},
		{name: "boundary ended operation returns the build identity at once", source: true, opEnded: true, want: useragent.Default(info)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := newWaitGoenvoy(t, info, tc.source, tc.released)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			if tc.opEnded {
				cancel()
			}
			start := time.Now()
			got := g.currentUserAgent(ctx)
			elapsed := time.Since(start)
			if got != tc.want {
				t.Errorf("currentUserAgent = %q, want %q", got, tc.want)
			}
			if elapsed > 2*userAgentWait {
				t.Errorf("currentUserAgent took %s, want at most %s", elapsed, 2*userAgentWait)
			}
			if deadline, ok := ctx.Deadline(); ok && !tc.opEnded && time.Until(deadline) < 7*time.Second {
				t.Errorf("operation budget left %s, want at least 7s", time.Until(deadline))
			}
		})
	}
}

// newWaitGoenvoy builds adapters whose identity comes from a Source over a gatedReader; an
// unreleased reader is released at test end so its detached read finishes.
func newWaitGoenvoy(t *testing.T, info buildinfo.Info, withSource, released bool) *Goenvoy {
	t.Helper()
	if !withSource {
		return NewGoenvoyWithSource(clock.NewFake(), info, nil)
	}
	r := &gatedReader{value: "custom/ua", release: make(chan struct{})}
	if released {
		close(r.release)
	} else {
		t.Cleanup(func() { close(r.release) })
	}
	src := useragent.New(r, info, clock.NewFake(), slog.New(slog.DiscardHandler))
	return NewGoenvoyWithSource(clock.NewFake(), info, src)
}
