// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package httpapi

import (
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// documentedRefusal matches the status code the Settings.user_agent description names for a refused value.
var documentedRefusal = regexp.MustCompile(`refuses .* with (\d{3})\b`)

// userAgentDocumentedStatus reads the status that the published Settings.user_agent description names for a value
// the server refuses.
func userAgentDocumentedStatus(t *testing.T) int {
	t.Helper()
	data, err := os.ReadFile(filepath.Clean("../../openapi/openapi.yaml")) // #nosec G304 -- static repo path
	if err != nil {
		t.Fatalf("read openapi.yaml: %v", err)
	}
	var spec map[string]any
	if err = yaml.Unmarshal(data, &spec); err != nil {
		t.Fatalf("parse openapi.yaml: %v", err)
	}
	node := any(spec)
	for _, key := range []string{"components", "schemas", "Settings", "properties", "user_agent", "description"} {
		m, ok := node.(map[string]any)
		if !ok {
			t.Fatalf("openapi.yaml: no mapping holds %q", key)
		}
		node = m[key]
	}
	desc, _ := node.(string)
	match := documentedRefusal.FindStringSubmatch(desc)
	if match == nil {
		t.Fatalf("Settings.user_agent description names no status for a refused value: %q", desc)
	}
	status, err := strconv.Atoi(match[1])
	if err != nil {
		t.Fatalf("documented status %q: %v", match[1], err)
	}
	return status
}

// TestSettingsUserAgentRefusalMatchesDocumentedStatus checks that PUT /settings answers a user_agent holding a header
// control character with the status the published schema description names. The description said 400 while
// domain.ErrInvalid maps to 422 (CodeRabbit on PR #1487).
func TestSettingsUserAgentRefusalMatchesDocumentedStatus(t *testing.T) {
	t.Parallel()
	documented := userAgentDocumentedStatus(t)
	f := newRouterFixture(t)
	setupFixtureStubs(f)
	_ = completeInitialSetup(t, f)
	csrf := getAdminCsrfToken(t, f)
	url := f.srv.URL + PathPrefix + "/settings"
	res := doHTTP(t, f.client, http.MethodGet, url, "", nil)
	if res.statusCode != http.StatusOK {
		t.Fatalf("get settings status = %d, want 200; body: %s", res.statusCode, string(res.body))
	}
	var current map[string]any
	if err := json.Unmarshal(res.body, &current); err != nil {
		t.Fatalf("decode settings: %v", err)
	}
	cases := []struct {
		name string
		ua   string
		want int
	}{
		{"negative vertical tab", "A\vB", documented},
		{"negative DEL", "A\x7fB", documented},
		{"negative NUL", "A\x00B", documented},
		{"positive inner tab kept", "A\tB", http.StatusOK},
		{"boundary 200 bytes", strings.Repeat("a", 200), http.StatusOK},
	}
	for _, tc := range cases {
		body := maps.Clone(current)
		body["user_agent"] = tc.ua
		res := doHTTP(t, f.client, http.MethodPut, url, csrf, body)
		if res.statusCode != tc.want {
			t.Errorf("%s: status = %d, want %d; body: %s", tc.name, res.statusCode, tc.want, string(res.body))
			continue
		}
		if tc.want != http.StatusOK {
			lpAssertProblem(t, res, tc.want)
		}
	}
}
