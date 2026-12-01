// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package arrclient_test

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/golusoris/golusoris/core/clock"

	"github.com/lusoris/SnatchArr/api/internal/arrclient"
	"github.com/lusoris/SnatchArr/api/internal/buildinfo"
	"github.com/lusoris/SnatchArr/api/internal/domain"
	"github.com/lusoris/SnatchArr/api/internal/useragent"
)

const stashVersionBody = `{"data":{"version":{"version":"0.31.0","hash":"abc1234","build_type":"OFFICIAL"}}}`

// uaStash answers the Stash version query for key and reports the User-Agent of the first
// request after each read of the returned channel.
func uaStash(t *testing.T, key string) (*httptest.Server, <-chan string) {
	t.Helper()
	agents := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path != "/graphql" || req.Method != http.MethodPost {
			http.NotFound(w, req)
			return
		}
		if req.Header.Get("Apikey") != key {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		select {
		case agents <- req.Header.Get("User-Agent"):
		default:
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(stashVersionBody))
	}))
	t.Cleanup(srv.Close)
	return srv, agents
}

// TestProbeStashUserAgent checks that the Stash probe sends the editable User-Agent setting and
// follows a change once the cache is invalidated.
func TestProbeStashUserAgent(t *testing.T) {
	t.Parallel()
	info := buildinfo.Info{Version: "9.8.7"}
	r := &uaReader{value: "initial"}
	source := useragent.New(r, info, clock.NewFake(), slog.New(slog.DiscardHandler))
	p := arrclient.NewGoenvoyProber(arrclient.Options{Timeout: 2 * time.Second, UserAgentSource: source})
	srv, agents := uaStash(t, "stash-key")
	for _, tc := range []struct{ name, value, want string }{
		{"positive setting value", "StashUA/1.0", "StashUA/1.0"},
		{"positive changed setting", "StashUA/2.0", "StashUA/2.0"},
		{"negative empty setting falls back", "", useragent.Default(info)},
		{"boundary 200 characters", strings.Repeat("s", 200), strings.Repeat("s", 200)},
	} {
		r.value = tc.value
		source.Invalidate()
		if got := probeStashAgent(t, p, srv.URL, agents); got != tc.want {
			t.Errorf("%s: User-Agent = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// probeStashAgent probes Stash once and returns the User-Agent the server saw.
func probeStashAgent(t *testing.T, p *arrclient.GoenvoyProber, baseURL string, agents <-chan string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	res, err := p.Probe(ctx, domain.KindStash, baseURL, "stash-key")
	if err != nil || res.AppName != "Stash" {
		t.Fatalf("Probe: app=%q, err=%v", res.AppName, err)
	}
	select {
	case got := <-agents:
		return got
	case <-ctx.Done():
	}
	t.Fatal("no Stash request seen before the deadline")
	return ""
}
