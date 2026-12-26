// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package domain_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/lusoris/SnatchArr/api/internal/domain"
)

func TestSettingsValidate(t *testing.T) {
	t.Parallel()
	preset := domain.MediaFirstPreset()
	ok := domain.Settings{
		HistoryRetentionDays:   90,
		UserAgent:              "SnatchArr/1.0",
		GlobalHourlyCap:        0,
		SearchPriorityPreset:   preset,
		DownloadPriorityPreset: preset,
	}
	if err := ok.Validate(); err != nil {
		t.Fatalf("valid settings rejected: %v", err)
	}
	missingKind := domain.MediaFirstPreset()
	delete(missingKind, domain.KindSonarr)
	bad := []domain.Settings{
		{HistoryRetentionDays: 0, UserAgent: "x", SearchPriorityPreset: preset, DownloadPriorityPreset: preset},
		{HistoryRetentionDays: 4000, UserAgent: "x", SearchPriorityPreset: preset, DownloadPriorityPreset: preset},
		{HistoryRetentionDays: 1, UserAgent: "a\nb", SearchPriorityPreset: preset, DownloadPriorityPreset: preset},
		{HistoryRetentionDays: 1, UserAgent: "x", GlobalHourlyCap: -1, SearchPriorityPreset: preset, DownloadPriorityPreset: preset},
		{HistoryRetentionDays: 1, UserAgent: "x", GlobalHourlyCap: domain.GlobalHourlyCapLimit + 1, SearchPriorityPreset: preset, DownloadPriorityPreset: preset},
		{HistoryRetentionDays: 90, UserAgent: "x", SearchPriorityPreset: missingKind, DownloadPriorityPreset: preset},
		{HistoryRetentionDays: 90, UserAgent: "x", SearchPriorityPreset: preset, DownloadPriorityPreset: missingKind},
	}
	for i, s := range bad {
		if err := s.Validate(); !errors.Is(err, domain.ErrInvalid) {
			t.Errorf("case %d: expected ErrInvalid, got %v", i, err)
		}
	}

	withWriteTools := domain.Settings{
		HistoryRetentionDays:   90,
		UserAgent:              "SnatchArr/1.0",
		SearchPriorityPreset:   preset,
		DownloadPriorityPreset: preset,
		LLMWriteTools:          []string{domain.LLMWriteToolTriggerRun, domain.LLMWriteToolDeleteInstance},
	}
	if err := withWriteTools.Validate(); err != nil {
		t.Fatalf("valid llm_write_tools rejected: %v", err)
	}
	allWriteTools := domain.Settings{
		HistoryRetentionDays:   90,
		UserAgent:              "SnatchArr/1.0",
		SearchPriorityPreset:   preset,
		DownloadPriorityPreset: preset,
		LLMWriteTools: []string{
			domain.LLMWriteToolTriggerRun,
			domain.LLMWriteToolUpdatePolicy,
			domain.LLMWriteToolCancelRun,
			domain.LLMWriteToolDeleteInstance,
			domain.LLMWriteToolCreateInstance,
			domain.LLMWriteToolTestInstanceInput,
			domain.LLMWriteToolUpdateInstance,
			domain.LLMWriteToolTestInstance,
			domain.LLMWriteToolUpdateQueuePolicy,
			domain.LLMWriteToolPreviewRun,
			domain.LLMWriteToolDeleteInstanceEvents,
			domain.LLMWriteToolResetState,
			domain.LLMWriteToolCreateSchedule,
			domain.LLMWriteToolUpdateSchedule,
			domain.LLMWriteToolDeleteSchedule,
			domain.LLMWriteToolImportConfigarr,
			domain.LLMWriteToolUpdateSettings,
			domain.LLMWriteToolCreateDownloadClient,
			domain.LLMWriteToolTestDownloadClientInput,
			domain.LLMWriteToolUpdateDownloadClient,
			domain.LLMWriteToolDeleteDownloadClient,
			domain.LLMWriteToolTestDownloadClient,
			domain.LLMWriteToolDiscoverDownloadClients,
			domain.LLMWriteToolCreateSeerrLink,
			domain.LLMWriteToolTestSeerrLinkInput,
			domain.LLMWriteToolSnatchSeerrRequest,
			domain.LLMWriteToolUpdateSeerrLink,
			domain.LLMWriteToolDeleteSeerrLink,
			domain.LLMWriteToolTestSeerrLink,
			domain.LLMWriteToolSyncSeerrLink,
			domain.LLMWriteToolImportSeerrInstances,
			domain.LLMWriteToolCreateProwlarrLink,
			domain.LLMWriteToolTestProwlarrLinkInput,
			domain.LLMWriteToolUpdateProwlarrLink,
			domain.LLMWriteToolDeleteProwlarrLink,
			domain.LLMWriteToolTestProwlarrLink,
			domain.LLMWriteToolCreateNotificationChannel,
			domain.LLMWriteToolUpdateNotificationChannel,
			domain.LLMWriteToolDeleteNotificationChannel,
			domain.LLMWriteToolTestNotificationChannel,
			domain.LLMWriteToolCreateNotificationRule,
			domain.LLMWriteToolUpdateNotificationRule,
			domain.LLMWriteToolDeleteNotificationRule,
		},
	}
	if err := allWriteTools.Validate(); err != nil {
		t.Fatalf("all 43 llm_write_tools rejected: %v", err)
	}
	badWriteTools := []domain.Settings{
		{HistoryRetentionDays: 90, UserAgent: "x", SearchPriorityPreset: preset, DownloadPriorityPreset: preset, LLMWriteTools: []string{"not_a_tool"}},
		{HistoryRetentionDays: 90, UserAgent: "x", SearchPriorityPreset: preset, DownloadPriorityPreset: preset, LLMWriteTools: []string{domain.LLMWriteToolTriggerRun, domain.LLMWriteToolTriggerRun}},
	}
	for i, s := range badWriteTools {
		if err := s.Validate(); !errors.Is(err, domain.ErrBadRequest) {
			t.Errorf("badWriteTools %d: expected ErrBadRequest, got %v", i, err)
		}
	}
}

func TestBrandMarkAndSfwModeValidate(t *testing.T) {
	t.Parallel()
	preset := domain.MediaFirstPreset()
	marks := []domain.BrandMark{domain.BrandMarkVulva, domain.BrandMarkPenis, domain.BrandMarkHand}
	modes := []domain.SfwMode{domain.SfwModeAuto, domain.SfwModeOn, domain.SfwModeOff}
	for _, bm := range marks {
		for _, sm := range modes {
			s := domain.Settings{
				HistoryRetentionDays:   90,
				UserAgent:              "SnatchArr/1.0",
				SearchPriorityPreset:   preset,
				DownloadPriorityPreset: preset,
				BrandMark:              bm,
				SfwMode:                sm,
			}
			if err := s.Validate(); err != nil {
				t.Fatalf("Validate(%q, %q) = %v, want nil", bm, sm, err)
			}
		}
	}
	bad := []domain.Settings{
		{HistoryRetentionDays: 90, UserAgent: "x", SearchPriorityPreset: preset, DownloadPriorityPreset: preset, BrandMark: "bogus"},
		{HistoryRetentionDays: 90, UserAgent: "x", SearchPriorityPreset: preset, DownloadPriorityPreset: preset, SfwMode: "bogus"},
	}
	for i, s := range bad {
		if err := s.Validate(); !errors.Is(err, domain.ErrInvalid) {
			t.Errorf("bad[%d]: expected ErrInvalid, got %v", i, err)
		}
	}
}

func TestUserPreferencesValidate(t *testing.T) {
	t.Parallel()
	vulva := domain.BrandMarkVulva
	hand := domain.BrandMarkHand
	on := domain.SfwModeOn
	badMark := domain.BrandMark("invalid")
	badMode := domain.SfwMode("invalid")

	cases := []struct {
		name    string
		in      domain.UserPreferences
		wantErr error
	}{
		{name: "both nil", in: domain.UserPreferences{}, wantErr: nil},
		{name: "brand_mark set", in: domain.UserPreferences{BrandMark: &vulva}, wantErr: nil},
		{name: "sfw_mode set", in: domain.UserPreferences{SfwMode: &on}, wantErr: nil},
		{name: "both set", in: domain.UserPreferences{BrandMark: &hand, SfwMode: &on}, wantErr: nil},
		{name: "invalid brand_mark", in: domain.UserPreferences{BrandMark: &badMark}, wantErr: domain.ErrInvalid},
		{name: "invalid sfw_mode", in: domain.UserPreferences{SfwMode: &badMode}, wantErr: domain.ErrInvalid},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := tc.in.Validate()
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("Validate() = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

func TestSettingsUserAgent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, value string
		invalid     bool
	}{
		{"empty", "", false},
		{"boundary", strings.Repeat("a", 200), false},
		{"boundary after trim", " " + strings.Repeat("a", 200) + "\n", false},
		{"too long", strings.Repeat("a", 201), true},
		{"newline", "a\nb", true},
		{"trailing newline", "Foo/1\n", false},
		{"tab", "Foo/1\tbar", false},
		{"non-ascii", "Foo/1 café", false},
		{"vertical tab", "Foo/1\vbar", true},
		{"nul", "Foo/1\x00bar", true},
		{"escape", "Foo/1\x1bbar", true},
		{"del", "Foo/1\x7fbar", true},
		{"unit separator", "Foo/1\x1fbar", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := domain.Settings{HistoryRetentionDays: 90, UserAgent: tc.value, SearchPriorityPreset: domain.MediaFirstPreset(), DownloadPriorityPreset: domain.MediaFirstPreset()}
			if err := s.Validate(); (err != nil) != tc.invalid {
				t.Errorf("Validate = %v, invalid=%v", err, tc.invalid)
			}
		})
	}
}

func TestSettingsUserAgentMatchesHTTPHeaderRules(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(srv.Close)
	client := srv.Client()
	if !oracleAccepts(t, client, srv.URL, "Snatch\tArr") {
		t.Fatalf("net/http rejected tab (U+0009)")
	}
	if oracleAccepts(t, client, srv.URL, "Snatch\vArr") {
		t.Fatalf("net/http accepted vertical tab (U+000B)")
	}
	if oracleAccepts(t, client, srv.URL, "Snatch\x7fArr") {
		t.Fatalf("net/http accepted DEL (U+007F)")
	}
	for r := rune(0); r <= 0x7f; r++ {
		ua := "Snatch" + string(r) + "Arr"
		oracleAccepted := oracleAccepts(t, client, srv.URL, ua)
		settingsAccepted := settingsAccept(ua)
		if oracleAccepted != settingsAccepted {
			t.Errorf("rune %U: net/http accepted=%t, Settings.Validate accepted=%t", r, oracleAccepted, settingsAccepted)
		}
	}
}

func oracleAccepts(t *testing.T, client *http.Client, url, ua string) bool {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return false
	}
	req.Header.Set("User-Agent", ua)
	resp, err := client.Do(req)
	if resp != nil {
		_ = resp.Body.Close()
	}
	return err == nil
}

func settingsAccept(ua string) bool {
	preset := domain.MediaFirstPreset()
	s := domain.Settings{
		HistoryRetentionDays:   90,
		UserAgent:              ua,
		SearchPriorityPreset:   preset,
		DownloadPriorityPreset: preset,
	}
	return s.Validate() == nil
}
