// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package arrclient_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lusoris/SnatchArr/api/internal/arrclient"
	"github.com/lusoris/SnatchArr/api/internal/domain"
)

var _ arrclient.Resolver = (*arrclient.GoenvoyProber)(nil)

// resolveServer counts every request and answers a lookup with the given status and body.
func resolveServer(t *testing.T, status int, body string, hits *atomic.Int32, last *atomic.Value) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		hits.Add(1)
		last.Store(req.URL.Path + "?" + req.URL.RawQuery)
		if req.Header.Get("X-Api-Key") != "test-key" {
			t.Errorf("API key = %q", req.Header.Get("X-Api-Key"))
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// TestEntityByExternalIDNamespaceMatrix checks which kinds reach the network and with which filter.
func TestEntityByExternalIDNamespaceMatrix(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		kind      domain.AppKind
		tmdb      int
		tvdb      int
		wantID    int64
		wantFound bool
		wantHits  int32
		wantReq   string
	}{
		{"sonarr tvdb", domain.KindSonarr, 0, 123, 123, true, 1, "/api/v3/series?tvdbId=123"},
		{"sonarr ignores tmdb", domain.KindSonarr, 555, 123, 123, true, 1, "/api/v3/series?tvdbId=123"},
		{"radarr tmdb", domain.KindRadarr, 123, 0, 123, true, 1, "/api/v3/movie?tmdbId=123"},
		{"whisparr v3 tmdb", domain.KindWhisparrV3, 123, 0, 123, true, 1, "/api/v3/movie?tmdbId=123"},
		// Planted equal-number negatives: the server WOULD return id 123 for tvdbId=123.
		{"whisparr v2 tvdb only equal number", domain.KindWhisparrV2, 0, 123, 0, false, 0, ""},
		{"whisparr v2 tvdb and tmdb equal number", domain.KindWhisparrV2, 123, 123, 0, false, 0, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var hits atomic.Int32
			var last atomic.Value
			srv := resolveServer(t, http.StatusOK, `[{"id":123}]`, &hits, &last)
			p := arrclient.NewGoenvoyProber(arrclient.Options{Timeout: 2 * time.Second})
			id, found, err := p.EntityByExternalID(t.Context(), tc.kind, srv.URL, "test-key", tc.tmdb, tc.tvdb)
			if err != nil {
				t.Fatalf("err = %v", err)
			}
			if id != tc.wantID || found != tc.wantFound {
				t.Errorf("id, found = %d, %v; want %d, %v", id, found, tc.wantID, tc.wantFound)
			}
			if got := hits.Load(); got != tc.wantHits {
				t.Errorf("requests = %d, want %d", got, tc.wantHits)
			}
			if tc.wantHits > 0 {
				if got, _ := last.Load().(string); got != tc.wantReq {
					t.Errorf("request = %q, want %q", got, tc.wantReq)
				}
			}
		})
	}
}

// TestEntityByExternalIDKeepsErrors keeps unsupported kinds, missing ids, empty results and HTTP failures unchanged.
func TestEntityByExternalIDKeepsErrors(t *testing.T) {
	t.Parallel()
	for _, kind := range []domain.AppKind{domain.KindLidarr, domain.KindReadarr, domain.KindStash, domain.AppKind("bogus")} {
		t.Run("unsupported "+string(kind), func(t *testing.T) {
			t.Parallel()
			var hits atomic.Int32
			var last atomic.Value
			srv := resolveServer(t, http.StatusOK, `[{"id":123}]`, &hits, &last)
			p := arrclient.NewGoenvoyProber(arrclient.Options{Timeout: 2 * time.Second})
			_, found, err := p.EntityByExternalID(t.Context(), kind, srv.URL, "test-key", 123, 123)
			if !errors.Is(err, domain.ErrInvalid) || found {
				t.Errorf("found, err = %v, %v; want ErrInvalid", found, err)
			}
			if got := hits.Load(); got != 0 {
				t.Errorf("requests = %d, want 0", got)
			}
		})
	}

	for _, kind := range []domain.AppKind{domain.KindSonarr, domain.KindWhisparrV2} {
		t.Run(string(kind)+" missing tvdb id", func(t *testing.T) {
			t.Parallel()
			var hits atomic.Int32
			var last atomic.Value
			srv := resolveServer(t, http.StatusOK, `[{"id":123}]`, &hits, &last)
			p := arrclient.NewGoenvoyProber(arrclient.Options{Timeout: 2 * time.Second})
			_, _, err := p.EntityByExternalID(t.Context(), kind, srv.URL, "test-key", 123, 0)
			if !errors.Is(err, domain.ErrInvalid) {
				t.Errorf("err = %v, want ErrInvalid", err)
			}
			if got := hits.Load(); got != 0 {
				t.Errorf("requests = %d, want 0", got)
			}
		})
	}

	t.Run("radarr missing tmdb id", func(t *testing.T) {
		t.Parallel()
		var hits atomic.Int32
		var last atomic.Value
		srv := resolveServer(t, http.StatusOK, `[{"id":123}]`, &hits, &last)
		p := arrclient.NewGoenvoyProber(arrclient.Options{Timeout: 2 * time.Second})
		_, _, err := p.EntityByExternalID(t.Context(), domain.KindRadarr, srv.URL, "test-key", 0, 123)
		if !errors.Is(err, domain.ErrInvalid) {
			t.Errorf("err = %v, want ErrInvalid", err)
		}
		if got := hits.Load(); got != 0 {
			t.Errorf("requests = %d, want 0", got)
		}
	})

	t.Run("sonarr empty list", func(t *testing.T) {
		t.Parallel()
		var hits atomic.Int32
		var last atomic.Value
		srv := resolveServer(t, http.StatusOK, `[]`, &hits, &last)
		p := arrclient.NewGoenvoyProber(arrclient.Options{Timeout: 2 * time.Second})
		id, found, err := p.EntityByExternalID(t.Context(), domain.KindSonarr, srv.URL, "test-key", 0, 123)
		if err != nil || found || id != 0 {
			t.Errorf("id, found, err = %d, %v, %v; want 0, false, nil", id, found, err)
		}
		if got := hits.Load(); got != 1 {
			t.Errorf("requests = %d, want 1", got)
		}
	})

	t.Run("sonarr http failure", func(t *testing.T) {
		t.Parallel()
		var hits atomic.Int32
		var last atomic.Value
		srv := resolveServer(t, http.StatusUnauthorized, `{}`, &hits, &last)
		p := arrclient.NewGoenvoyProber(arrclient.Options{Timeout: 2 * time.Second})
		_, found, err := p.EntityByExternalID(t.Context(), domain.KindSonarr, srv.URL, "test-key", 0, 123)
		if !errors.Is(err, domain.ErrUnreachable) || found {
			t.Errorf("found, err = %v, %v; want ErrUnreachable", found, err)
		}
		if hits.Load() == 0 {
			t.Error("expected at least one request")
		}
	})
}
