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

const hitBody = `[{"id":123}]`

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

// resolveCase is one row of the shared regression matrix.
// Defaults: HTTP 200 with a single id-123 hit, no error, no request expected.
type resolveCase struct {
	name      string
	kind      domain.AppKind
	tmdb      int
	tvdb      int
	status    int
	body      string
	wantID    int64
	wantFound bool
	wantErr   error
	wantHits  int32
	minHits   bool
	wantReq   string
}

func newCase(name string, kind domain.AppKind, tmdb, tvdb int) resolveCase {
	return resolveCase{name: name, kind: kind, tmdb: tmdb, tvdb: tvdb, status: http.StatusOK, body: hitBody}
}

func (c resolveCase) reply(status int, body string) resolveCase {
	c.status, c.body = status, body
	return c
}

// sent sets the exact number of expected HTTP requests.
func (c resolveCase) sent(n int32) resolveCase {
	c.wantHits = n
	return c
}

// atLeast expects n or more HTTP requests (client may retry).
func (c resolveCase) atLeast(n int32) resolveCase {
	c.wantHits, c.minHits = n, true
	return c
}

// finds expects a positive identity, one request, and the given path+query.
func (c resolveCase) finds(req string) resolveCase {
	c.wantID, c.wantFound, c.wantHits, c.wantReq = 123, true, 1, req
	return c
}

func (c resolveCase) errs(err error) resolveCase {
	c.wantErr = err
	return c
}

func resolveCases() []resolveCase {
	const (
		series = "/api/v3/series?tvdbId=123"
		movie  = "/api/v3/movie?tmdbId=123"
	)
	return []resolveCase{
		// Namespace matrix: which kinds reach the network and with which filter.
		newCase("sonarr tvdb", domain.KindSonarr, 0, 123).finds(series),
		newCase("sonarr ignores tmdb", domain.KindSonarr, 555, 123).finds(series),
		newCase("radarr tmdb", domain.KindRadarr, 123, 0).finds(movie),
		newCase("whisparr v3 tmdb", domain.KindWhisparrV3, 123, 0).finds(movie),
		// Planted equal-number negatives: the server WOULD return id 123 for tvdbId=123.
		newCase("whisparr v2 tvdb only equal number", domain.KindWhisparrV2, 0, 123),
		newCase("whisparr v2 tvdb and tmdb equal number", domain.KindWhisparrV2, 123, 123),
		// Unsupported kinds: ErrInvalid, no network.
		newCase("unsupported lidarr", domain.KindLidarr, 123, 123).errs(domain.ErrInvalid),
		newCase("unsupported readarr", domain.KindReadarr, 123, 123).errs(domain.ErrInvalid),
		newCase("unsupported stash", domain.KindStash, 123, 123).errs(domain.ErrInvalid),
		newCase("unsupported bogus", domain.AppKind("bogus"), 123, 123).errs(domain.ErrInvalid),
		// Missing ids: ErrInvalid, no network.
		newCase(string(domain.KindSonarr)+" missing tvdb id", domain.KindSonarr, 123, 0).errs(domain.ErrInvalid),
		newCase(string(domain.KindWhisparrV2)+" missing tvdb id", domain.KindWhisparrV2, 123, 0).errs(domain.ErrInvalid),
		newCase("radarr missing tmdb id", domain.KindRadarr, 0, 123).errs(domain.ErrInvalid),
		// Empty result and HTTP failure stay unchanged.
		newCase("sonarr empty list", domain.KindSonarr, 0, 123).reply(http.StatusOK, `[]`).sent(1),
		newCase("sonarr http failure", domain.KindSonarr, 0, 123).
			reply(http.StatusUnauthorized, `{}`).errs(domain.ErrUnreachable).atLeast(1),
	}
}

func assertHits(t *testing.T, tc resolveCase, got int32) {
	t.Helper()
	if tc.minHits && got < tc.wantHits {
		t.Errorf("requests = %d, want at least %d", got, tc.wantHits)
	}
	if !tc.minHits && got != tc.wantHits {
		t.Errorf("requests = %d, want %d", got, tc.wantHits)
	}
}

func assertRequest(t *testing.T, tc resolveCase, last *atomic.Value) {
	t.Helper()
	if tc.wantReq == "" {
		return
	}
	if got, _ := last.Load().(string); got != tc.wantReq {
		t.Errorf("request = %q, want %q", got, tc.wantReq)
	}
}

// TestEntityByExternalIDMatrix checks identity, namespace filter, error contract and exact request counts.

//nolint:paralleltest // Run one HTTP fixture at a time to bound concurrent listeners.
func TestEntityByExternalIDMatrix(t *testing.T) {
	for _, tc := range resolveCases() {
		t.Run(tc.name, func(t *testing.T) {
			var hits atomic.Int32
			var last atomic.Value
			srv := resolveServer(t, tc.status, tc.body, &hits, &last)
			p := arrclient.NewGoenvoyProber(arrclient.Options{Timeout: 2 * time.Second})

			id, found, err := p.EntityByExternalID(t.Context(), tc.kind, srv.URL, "test-key", tc.tmdb, tc.tvdb)

			if !errors.Is(err, tc.wantErr) {
				t.Errorf("err = %v, want %v", err, tc.wantErr)
			}
			if id != tc.wantID || found != tc.wantFound {
				t.Errorf("id, found = %d, %v; want %d, %v", id, found, tc.wantID, tc.wantFound)
			}
			assertHits(t, tc, hits.Load())
			assertRequest(t, tc, &last)
		})
	}
}
