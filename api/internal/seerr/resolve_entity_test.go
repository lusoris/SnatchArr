// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package seerr

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/lusoris/SnatchArr/api/internal/arrclient"
	"github.com/lusoris/SnatchArr/api/internal/domain"
	"github.com/lusoris/SnatchArr/api/internal/seerrclient"
)

// TestResolveEntityTvdbByKind runs the real resolveEntity with the production prober against a
// local arr with overlapping TPDB and TVDB identifiers (42): WhisparrV2
// must not be asked at all, Sonarr must be asked once by tvdbId.

//nolint:paralleltest // Run one HTTP fixture at a time to bound concurrent listeners.
func TestResolveEntityTvdbByKind(t *testing.T) {
	const id, tvdb = int64(77), 42
	cases := []struct {
		name     string
		kind     domain.AppKind
		wantHits int32
		want     *int64
	}{
		{"whisparr v2 is never looked up", domain.KindWhisparrV2, 0, nil},
		{"sonarr is looked up by tvdb id", domain.KindSonarr, 1, new(id)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var hits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				if r.URL.Path != "/api/v3/series" || r.URL.Query().Get("tvdbId") != "42" || r.Header.Get("X-Api-Key") != "k" {
					t.Errorf("request = %s, API key = %q", r.URL.String(), r.Header.Get("X-Api-Key"))
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`[{"id":77,"tvdbId":42,"tmdbId":42}]`))
			}))
			t.Cleanup(srv.Close)

			var req seerrclient.Request
			if err := json.Unmarshal([]byte(`{"id":9,"media":{"tvdbId":42}}`), &req); err != nil {
				t.Fatal(err)
			}
			inst := uuid.New()
			sc := &syncContext{credentials: map[uuid.UUID]instanceCreds{inst: {kind: tc.kind, baseURL: srv.URL, apiKey: "k"}}}
			s := &Service{resolver: arrclient.NewGoenvoyProber(arrclient.Options{Timeout: 5 * time.Second}), logger: slog.Default()}

			got := s.resolveEntity(t.Context(), sc, &inst, domain.SeerrTV, req)
			if n := hits.Load(); n != tc.wantHits {
				t.Errorf("HTTP requests = %d, want %d", n, tc.wantHits)
			}
			if (got == nil) != (tc.want == nil) || (got != nil && *got != *tc.want) {
				t.Errorf("entity = %v, want %v", got, tc.want)
			}
		})
	}
}
