// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package dlclients_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/golusoris/golusoris/core/clock"

	"github.com/lusoris/SnatchArr/api/internal/buildinfo"
	"github.com/lusoris/SnatchArr/api/internal/dlclients"
	"github.com/lusoris/SnatchArr/api/internal/domain"
	"github.com/lusoris/SnatchArr/api/internal/testkit/refuse"
	"github.com/lusoris/SnatchArr/api/internal/useragent"
)

func observe(t *testing.T, kind domain.DownloadClientKind, baseURL, username, secret string) dlclients.Snapshot {
	t.Helper()
	g := dlclients.NewGoenvoyWithSource(clock.NewFake(), buildinfo.Info{Version: "test"}, nil)
	c := domain.DownloadClient{Kind: kind, Name: "c", BaseURL: baseURL, Username: username, Enabled: true}
	return g.Snapshot(context.Background(), c, secret)
}

func writeJSON(t *testing.T, w http.ResponseWriter, v any) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(v); err != nil {
		t.Errorf("encode: %v", err)
	}
}

func rpcMethod(t *testing.T, r *http.Request) string {
	t.Helper()
	var body struct {
		Method string `json:"method"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		t.Errorf("decode rpc: %v", err)
	}
	return body.Method
}

func TestQBittorrentSnapshot(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v2/auth/login", func(w http.ResponseWriter, r *http.Request) {
		if r.FormValue("username") != "admin" || r.FormValue("password") != "pw" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		http.SetCookie(w, &http.Cookie{Name: "SID", Value: "s"})
		_, _ = io.WriteString(w, "Ok.")
	})
	mux.HandleFunc("GET /api/v2/app/version", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "v5.0.1") })
	mux.HandleFunc("GET /api/v2/torrents/info", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(t, w, []map[string]any{
			{"state": "downloading", "dlspeed": 1000, "upspeed": 10},
			{"state": "queuedDL"},
			{"state": "stalledUP", "upspeed": 5},
			{"state": "pausedDL"},
		})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	s := observe(t, domain.ClientQBittorrent, srv.URL, "admin", "pw")
	if !s.Reachable || s.Active != 1 || s.Queued != 1 || s.DownloadRate != 1000 || s.UploadRate != 15 || s.Version != "v5.0.1" {
		t.Fatalf("got %+v", s)
	}
	if bad := observe(t, domain.ClientQBittorrent, srv.URL, "admin", "wrong"); bad.Reachable || bad.Error == "" {
		t.Fatalf("bad credentials must be unreachable: %+v", bad)
	}
}

func TestTransmissionSnapshot(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /transmission/rpc", func(w http.ResponseWriter, r *http.Request) {
		if u, p, ok := r.BasicAuth(); !ok || u != "tr" || p != "pw" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Header.Get("X-Transmission-Session-Id") == "" {
			w.Header().Set("X-Transmission-Session-Id", "sess")
			w.WriteHeader(http.StatusConflict)
			return
		}
		switch rpcMethod(t, r) {
		case "session-get":
			writeJSON(t, w, map[string]any{"result": "success", "arguments": map[string]any{"version": "4.0.5"}})
		case "torrent-get":
			writeJSON(t, w, map[string]any{"result": "success", "arguments": map[string]any{"torrents": []map[string]any{
				{"id": 1, "status": 4, "rateDownload": 2000, "rateUpload": 100},
				{"id": 2, "status": 3},
				{"id": 3, "status": 6, "rateUpload": 50},
			}}})
		default:
			writeJSON(t, w, map[string]any{"result": "unknown method"})
		}
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	for _, base := range []string{srv.URL, srv.URL + "/transmission", srv.URL + "/transmission/rpc"} {
		s := observe(t, domain.ClientTransmission, base, "tr", "pw")
		if !s.Reachable || s.Active != 1 || s.Queued != 1 || s.DownloadRate != 2000 || s.UploadRate != 150 || s.Version != "4.0.5" {
			t.Fatalf("%s: got %+v", base, s)
		}
	}
}

func TestDelugeSnapshot(t *testing.T) {
	t.Parallel()
	srv := delugeServer(t, true, deluge2)
	defer srv.Close()

	// goenvoy asks Deluge 2 with daemon.get_version since golusoris/goenvoy#101 was fixed.
	s := observe(t, domain.ClientDeluge, srv.URL, "", "pw")
	if !s.Reachable || s.Active != 1 || s.Queued != 1 || s.DownloadRate != 300 || s.UploadRate != 50 || s.Version != "2.2.0" {
		t.Fatalf("got %+v", s)
	}
}

// A web UI without a daemon answers daemon.info with "Unknown method"; the snapshot names the
// cause instead (found against a real Deluge 2.2.0, tools/e2e/dlclients_live.sh).
func TestDelugeSnapshotWithoutDaemon(t *testing.T) {
	t.Parallel()
	srv := delugeServer(t, false, deluge2)
	defer srv.Close()

	s := observe(t, domain.ClientDeluge, srv.URL, "", "pw")
	if s.Reachable || s.Error != dlclients.ErrDelugeNoDaemon.Error() {
		t.Fatalf("got %+v; want unreachable with %q", s, dlclients.ErrDelugeNoDaemon)
	}
}

// A Deluge 1 daemon reports its version through daemon.info.
func TestDelugeSnapshotDeluge1Fallback(t *testing.T) {
	t.Parallel()
	srv := delugeServer(t, true, deluge1)
	defer srv.Close()

	s := observe(t, domain.ClientDeluge, srv.URL, "", "pw")
	if !s.Reachable || s.Active != 1 || s.Queued != 1 || s.DownloadRate != 300 || s.UploadRate != 50 || s.Version != "1.3.15" {
		t.Fatalf("got %+v", s)
	}
}

// An unknown Deluge daemon generation reports no version through either method.
func TestDelugeSnapshotWithoutVersion(t *testing.T) {
	t.Parallel()
	srv := delugeServer(t, true, delugeNoVersion)
	defer srv.Close()

	s := observe(t, domain.ClientDeluge, srv.URL, "", "pw")
	if !s.Reachable || s.Active != 1 || s.Queued != 1 || s.DownloadRate != 300 || s.UploadRate != 50 || s.Version != "" || s.Error != "" {
		t.Fatalf("got %+v", s)
	}
}

type delugeDaemonKind uint8

const (
	deluge2 delugeDaemonKind = iota
	deluge1
	delugeNoVersion
)

func delugeServer(t *testing.T, connected bool, kind delugeDaemonKind) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /json", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Method string `json:"method"`
			Params []any  `json:"params"`
			ID     int    `json:"id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode: %v", err)
		}
		reply := func(result any) { writeJSON(t, w, map[string]any{"result": result, "error": nil, "id": body.ID}) }
		switch body.Method {
		case "auth.login":
			reply(len(body.Params) == 1 && body.Params[0] == "pw")
			return
		case "web.connected":
			reply(connected)
			return
		case "daemon.get_version":
			if kind == deluge2 {
				reply("2.2.0")
				return
			}
		case "daemon.info":
			if kind == deluge1 {
				reply("1.3.15")
				return
			}
		case "core.get_torrents_status":
			reply(map[string]any{
				"a": map[string]any{"state": "Downloading", "download_payload_rate": 300, "upload_payload_rate": 30},
				"b": map[string]any{"state": "Queued"},
				"c": map[string]any{"state": "Seeding", "upload_payload_rate": 20},
			})
			return
		}
		writeJSON(t, w, map[string]any{"result": nil, "error": map[string]any{"code": 2, "message": "Unknown method"}, "id": body.ID})
	})
	return httptest.NewServer(mux)
}

func TestSABnzbdSnapshot(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("apikey") != "key" {
			writeJSON(t, w, map[string]any{"status": false, "error": "API Key Incorrect"})
			return
		}
		switch r.URL.Query().Get("mode") {
		case "version":
			writeJSON(t, w, map[string]any{"version": "4.3.2"})
		case "queue":
			writeJSON(t, w, map[string]any{"queue": map[string]any{
				"paused": true, "paused_all": false, "speed": "1.5 M",
				"slots": []map[string]any{{"status": "Downloading"}, {"status": "Queued"}, {"status": "Queued"}},
			}})
		}
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	s := observe(t, domain.ClientSABnzbd, srv.URL, "", "key")
	if !s.Reachable || !s.Paused || s.Active != 1 || s.Queued != 2 || s.DownloadRate != 1_572_864 || s.Version != "4.3.2" {
		t.Fatalf("got %+v", s)
	}
	if bad := observe(t, domain.ClientSABnzbd, srv.URL, "", "nope"); bad.Reachable {
		t.Fatalf("bad api key must be unreachable: %+v", bad)
	}
}

func TestNZBGetSnapshot(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /jsonrpc", func(w http.ResponseWriter, r *http.Request) {
		if u, p, ok := r.BasicAuth(); !ok || u != "nzb" || p != "pw" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch rpcMethod(t, r) {
		case "version":
			writeJSON(t, w, map[string]any{"result": "24.3"})
		case "status":
			writeJSON(t, w, map[string]any{"result": map[string]any{"DownloadPaused": false, "DownloadRate": 4096}})
		case "listgroups":
			writeJSON(t, w, map[string]any{"result": []map[string]any{
				{"Status": "DOWNLOADING", "ActiveDownloads": 1}, {"Status": "QUEUED"}, {"Status": "PAUSED"},
			}})
		}
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	s := observe(t, domain.ClientNZBGet, srv.URL, "nzb", "pw")
	if !s.Reachable || s.Paused || s.Active != 1 || s.Queued != 1 || s.DownloadRate != 4096 || s.Version != "24.3" {
		t.Fatalf("got %+v", s)
	}
}

// TestUnreachableClientIsASnapshotNotAnError keeps the refused port reserved while
// checking that every download client returns an unreachable snapshot.
func TestUnreachableClientIsASnapshotNotAnError(t *testing.T) {
	t.Parallel()
	url := refuse.Listener(t)
	for _, kind := range domain.AllDownloadClientKinds {
		s := observe(t, kind, url, "u", "p")
		if s.Reachable || s.Error == "" || s.Kind != kind {
			t.Fatalf("%s: got %+v", kind, s)
		}
	}
}

// Since goenvoy's download-client modules v2 a constructor refuses an address that is not
// http(s) with a host. The service stores normalised addresses only, so a refused one comes
// from a row written past it; it must still end as a snapshot that names the cause.
func TestSnapshot_AddressTheClientRefuses(t *testing.T) {
	t.Parallel()
	closed := refuse.Listener(t)
	cases := []struct {
		name        string
		baseURL     string
		wantRefused bool
	}{
		// Positive: a well-formed address passes the constructor and fails at the request.
		{name: "http with a host", baseURL: closed},
		// Negative.
		{name: "another scheme", baseURL: "ftp://downloads.invalid", wantRefused: true},
		// Boundary.
		{name: "a scheme without a host", baseURL: "http://", wantRefused: true},
		{name: "a trailing slash", baseURL: closed + "/"},
	}
	for _, tc := range cases {
		for _, kind := range domain.AllDownloadClientKinds {
			t.Run(tc.name+"/"+string(kind), func(t *testing.T) {
				t.Parallel()
				s := observe(t, kind, tc.baseURL, "u", "p")
				if s.Reachable || s.Error == "" {
					t.Fatalf("got %+v, want an unreachable snapshot with its cause", s)
				}
				prefix := string(kind) + " client: "
				if refused := strings.HasPrefix(s.Error, prefix); refused != tc.wantRefused {
					t.Errorf("error = %q, want the prefix %q = %v", s.Error, prefix, tc.wantRefused)
				}
			})
		}
	}
}

func TestParseSABSpeed(t *testing.T) {
	t.Parallel()
	cases := map[string]int64{
		"1.5 M": 1_572_864, "512 K": 524_288, "2 G": 2_147_483_648, "300": 300, "0 ": 0, "": 0, "abc": 0, "-1 M": 0,
	}
	for in, want := range cases {
		if got := dlclients.ParseSABSpeed(in); got != want {
			t.Errorf("ParseSABSpeed(%q) = %d, want %d", in, got, want)
		}
	}
}

type settingsReader struct{ value string }

func (r *settingsReader) Get(context.Context) (domain.Settings, error) {
	return domain.Settings{UserAgent: r.value}, nil
}

func TestQbitUserAgentChange(t *testing.T) {
	t.Parallel()
	received := make(chan string, 8)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received <- r.Header.Get("User-Agent")
		if r.URL.Path == "/api/v2/app/version" {
			_, _ = w.Write([]byte("v5.2.1"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[]`))
	}))
	defer srv.Close()
	r := &settingsReader{value: "first"}
	clk := clock.NewFake()
	info := buildinfo.Info{Version: "2.3.4"}
	source := useragent.New(r, info, clk, slog.New(slog.DiscardHandler))
	g := dlclients.NewGoenvoyWithSource(clk, info, source)
	for _, value := range []string{"first", "changed"} {
		r.value = value
		source.Invalidate()
		got := g.Snapshot(t.Context(), domain.DownloadClient{Kind: domain.ClientQBittorrent, BaseURL: srv.URL}, "")
		if !got.Reachable {
			t.Fatal(got.Error)
		}
		for range 2 {
			if ua := <-received; ua != value {
				t.Errorf("User-Agent = %q, want %q", ua, value)
			}
		}
	}

	staticOnly := dlclients.NewGoenvoyWithSource(clk, info, nil)
	got := staticOnly.Snapshot(t.Context(), domain.DownloadClient{Kind: domain.ClientQBittorrent, BaseURL: srv.URL}, "")
	if !got.Reachable {
		t.Fatal(got.Error)
	}
	wantStatic := useragent.Default(info)
	for range 2 {
		if ua := <-received; ua != wantStatic {
			t.Errorf("static User-Agent = %q, want %q", ua, wantStatic)
		}
	}
}
