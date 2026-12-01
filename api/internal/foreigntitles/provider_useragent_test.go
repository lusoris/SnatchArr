// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package foreigntitles

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"golang.org/x/time/rate"

	"github.com/golusoris/golusoris/cache/memory"
	"github.com/golusoris/golusoris/core/clock"

	"github.com/lusoris/SnatchArr/api/internal/buildinfo"
	"github.com/lusoris/SnatchArr/api/internal/config"
	"github.com/lusoris/SnatchArr/api/internal/domain"
	tvdbprovider "github.com/lusoris/SnatchArr/api/internal/metadata/tvdb"
	"github.com/lusoris/SnatchArr/api/internal/useragent"
)

// fixedAgent is a resolver that always answers with one value.
type fixedAgent string

func (a fixedAgent) Current(context.Context) string { return string(a) }

// TestNewProviderUserAgent checks the wiring of newProvider: TVDB receives the editable setting
// when the shared resolver is present and the build identity when it is not.
func TestNewProviderUserAgent(t *testing.T) {
	t.Parallel()
	info := buildinfo.Info{Version: "5.6.7"}
	for _, tc := range []struct {
		name   string
		source useragent.Provider
		want   string
	}{
		{name: "positive resolver value reaches TVDB", source: fixedAgent("Edited/1.0"), want: "Edited/1.0"},
		{name: "negative no resolver sends the build identity", want: useragent.Default(info)},
		{name: "boundary 200 character setting", source: fixedAgent(strings.Repeat("u", 200)), want: strings.Repeat("u", 200)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tvdbAgent(t, info, tc.source); got != tc.want {
				t.Errorf("TVDB User-Agent = %q, want %q", got, tc.want)
			}
		})
	}
}

// tvdbAgent builds the provider with the newProvider options against a stub TVDB that refuses
// every request, and returns the User-Agent of the first request.
func tvdbAgent(t *testing.T, info buildinfo.Info, source useragent.Provider) string {
	t.Helper()
	agents := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		select {
		case agents <- req.Header.Get("User-Agent"):
		default:
		}
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(srv.Close)
	l1, err := memory.NewForTest(1024, 0)
	if err != nil {
		t.Fatalf("memory.NewForTest() error = %v", err)
	}
	var cfg config.Options
	cfg.Metadata.TVDB.APIKey = "wiring-test-key"
	d := providerDeps{Cfg: cfg, L1: l1, Clock: clock.NewFake(), Logger: slog.New(slog.DiscardHandler), Info: info, UserAgent: source}
	p, err := buildProvider(d, tvdbprovider.WithBaseURL(srv.URL), tvdbprovider.WithRate(rate.Inf, 1))
	if err != nil {
		t.Fatalf("buildProvider() error = %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	_, _ = p.TitlesFor(ctx, tvdbprovider.Ref{Kind: domain.KindSonarr, TVDBID: 81189}, "de")
	select {
	case got := <-agents:
		return got
	default:
	}
	t.Fatal("no TVDB request seen")
	return ""
}
