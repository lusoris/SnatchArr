// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package workergrpc

import (
	"context"
	"strings"
	"testing"

	"go.uber.org/fx"
	"go.uber.org/fx/fxtest"

	"github.com/lusoris/SnatchArr/api/internal/buildinfo"
	"github.com/lusoris/SnatchArr/api/internal/useragent"
)

// TestOptionsWithoutUserAgentProvider checks the fx dependency is optional.
func TestOptionsWithoutUserAgentProvider(t *testing.T) {
	t.Parallel()
	info := buildinfo.Info{Version: "3"}
	var srv *Server
	app := fxtest.New(t,
		fx.Supply(info),
		fx.Provide(func(opts Options) *Server {
			return &Server{userAgentProvider: opts.UserAgent, info: opts.Info}
		}),
		fx.Populate(&srv),
	)
	app.RequireStart()
	t.Cleanup(app.RequireStop)
	if got, want := srv.userAgent(t.Context()), useragent.Default(info); got != want {
		t.Errorf("User-Agent without provider = %q, want %q", got, want)
	}
}

type stubUserAgent struct {
	ctx   context.Context
	value string
}

type userAgentContextKey struct{}

func (s *stubUserAgent) Current(ctx context.Context) string {
	s.ctx = ctx
	return s.value
}

func TestServerUserAgent(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		provider useragent.Provider
		info     buildinfo.Info
		want     string
		contains string
	}{
		{
			name:     "provider override",
			provider: &stubUserAgent{value: "custom/override"},
			want:     "custom/override",
		},
		{
			name:     "versioned fallback",
			info:     buildinfo.Info{Version: "3"},
			want:     useragent.Default(buildinfo.Info{Version: "3"}),
			contains: "SnatchArr/3",
		},
		{
			name:     "development fallback",
			want:     useragent.Default(buildinfo.Info{}),
			contains: "SnatchArr/dev",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.WithValue(context.Background(), userAgentContextKey{}, "caller")
			srv := &Server{userAgentProvider: tt.provider, info: tt.info}
			if got := srv.userAgent(ctx); got != tt.want {
				t.Fatalf("userAgent() = %q, want %q", got, tt.want)
			}
			if !strings.Contains(tt.want, tt.contains) {
				t.Errorf("fallback = %q, want it to contain %q", tt.want, tt.contains)
			}
			if tt.provider != nil {
				got := tt.provider.(*stubUserAgent)
				if got.ctx != ctx {
					t.Errorf("provider context = %v, want caller context", got.ctx)
				}
			}
		})
	}
}
