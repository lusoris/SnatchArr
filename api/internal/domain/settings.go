// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package domain

import (
	"fmt"
	"strings"
	"time"
)

// GlobalHourlyCapLimit bounds the shared stamina.
const GlobalHourlyCapLimit = 5000

// LLMWriteTool constants name the MCP write tools that an administrator may opt in to.
const (
	LLMWriteToolTriggerRun                = "snatcharr_trigger_run"
	LLMWriteToolUpdatePolicy              = "snatcharr_update_policy"
	LLMWriteToolCancelRun                 = "snatcharr_cancel_run"
	LLMWriteToolDeleteInstance            = "snatcharr_delete_instance"
	LLMWriteToolCreateInstance            = "snatcharr_create_instance"
	LLMWriteToolTestInstanceInput         = "snatcharr_test_instance_input"
	LLMWriteToolUpdateInstance            = "snatcharr_update_instance"
	LLMWriteToolTestInstance              = "snatcharr_test_instance"
	LLMWriteToolUpdateQueuePolicy         = "snatcharr_update_queue_policy"
	LLMWriteToolPreviewRun                = "snatcharr_preview_run"
	LLMWriteToolDeleteInstanceEvents      = "snatcharr_delete_instance_events"
	LLMWriteToolResetState                = "snatcharr_reset_state"
	LLMWriteToolCreateSchedule            = "snatcharr_create_schedule"
	LLMWriteToolUpdateSchedule            = "snatcharr_update_schedule"
	LLMWriteToolDeleteSchedule            = "snatcharr_delete_schedule"
	LLMWriteToolImportConfigarr           = "snatcharr_import_configarr"
	LLMWriteToolUpdateSettings            = "snatcharr_update_settings"
	LLMWriteToolCreateDownloadClient      = "snatcharr_create_download_client"
	LLMWriteToolTestDownloadClientInput   = "snatcharr_test_download_client_input"
	LLMWriteToolUpdateDownloadClient      = "snatcharr_update_download_client"
	LLMWriteToolDeleteDownloadClient      = "snatcharr_delete_download_client"
	LLMWriteToolTestDownloadClient        = "snatcharr_test_download_client"
	LLMWriteToolDiscoverDownloadClients   = "snatcharr_discover_download_clients"
	LLMWriteToolCreateSeerrLink           = "snatcharr_create_seerr_link"
	LLMWriteToolTestSeerrLinkInput        = "snatcharr_test_seerr_link_input"
	LLMWriteToolSnatchSeerrRequest        = "snatcharr_snatch_seerr_request"
	LLMWriteToolUpdateSeerrLink           = "snatcharr_update_seerr_link"
	LLMWriteToolDeleteSeerrLink           = "snatcharr_delete_seerr_link"
	LLMWriteToolTestSeerrLink             = "snatcharr_test_seerr_link"
	LLMWriteToolSyncSeerrLink             = "snatcharr_sync_seerr_link"
	LLMWriteToolImportSeerrInstances      = "snatcharr_import_seerr_instances"
	LLMWriteToolCreateProwlarrLink        = "snatcharr_create_prowlarr_link"
	LLMWriteToolTestProwlarrLinkInput     = "snatcharr_test_prowlarr_link_input"
	LLMWriteToolUpdateProwlarrLink        = "snatcharr_update_prowlarr_link"
	LLMWriteToolDeleteProwlarrLink        = "snatcharr_delete_prowlarr_link"
	LLMWriteToolTestProwlarrLink          = "snatcharr_test_prowlarr_link"
	LLMWriteToolCreateNotificationChannel = "snatcharr_create_notification_channel"
	LLMWriteToolUpdateNotificationChannel = "snatcharr_update_notification_channel"
	LLMWriteToolDeleteNotificationChannel = "snatcharr_delete_notification_channel"
	LLMWriteToolTestNotificationChannel   = "snatcharr_test_notification_channel"
	LLMWriteToolCreateNotificationRule    = "snatcharr_create_notification_rule"
	LLMWriteToolUpdateNotificationRule    = "snatcharr_update_notification_rule"
	LLMWriteToolDeleteNotificationRule    = "snatcharr_delete_notification_rule"
)

var validLLMWriteTools = map[string]struct{}{
	LLMWriteToolTriggerRun:                {},
	LLMWriteToolUpdatePolicy:              {},
	LLMWriteToolCancelRun:                 {},
	LLMWriteToolDeleteInstance:            {},
	LLMWriteToolCreateInstance:            {},
	LLMWriteToolTestInstanceInput:         {},
	LLMWriteToolUpdateInstance:            {},
	LLMWriteToolTestInstance:              {},
	LLMWriteToolUpdateQueuePolicy:         {},
	LLMWriteToolPreviewRun:                {},
	LLMWriteToolDeleteInstanceEvents:      {},
	LLMWriteToolResetState:                {},
	LLMWriteToolCreateSchedule:            {},
	LLMWriteToolUpdateSchedule:            {},
	LLMWriteToolDeleteSchedule:            {},
	LLMWriteToolImportConfigarr:           {},
	LLMWriteToolUpdateSettings:            {},
	LLMWriteToolCreateDownloadClient:      {},
	LLMWriteToolTestDownloadClientInput:   {},
	LLMWriteToolUpdateDownloadClient:      {},
	LLMWriteToolDeleteDownloadClient:      {},
	LLMWriteToolTestDownloadClient:        {},
	LLMWriteToolDiscoverDownloadClients:   {},
	LLMWriteToolCreateSeerrLink:           {},
	LLMWriteToolTestSeerrLinkInput:        {},
	LLMWriteToolSnatchSeerrRequest:        {},
	LLMWriteToolUpdateSeerrLink:           {},
	LLMWriteToolDeleteSeerrLink:           {},
	LLMWriteToolTestSeerrLink:             {},
	LLMWriteToolSyncSeerrLink:             {},
	LLMWriteToolImportSeerrInstances:      {},
	LLMWriteToolCreateProwlarrLink:        {},
	LLMWriteToolTestProwlarrLinkInput:     {},
	LLMWriteToolUpdateProwlarrLink:        {},
	LLMWriteToolDeleteProwlarrLink:        {},
	LLMWriteToolTestProwlarrLink:          {},
	LLMWriteToolCreateNotificationChannel: {},
	LLMWriteToolUpdateNotificationChannel: {},
	LLMWriteToolDeleteNotificationChannel: {},
	LLMWriteToolTestNotificationChannel:   {},
	LLMWriteToolCreateNotificationRule:    {},
	LLMWriteToolUpdateNotificationRule:    {},
	LLMWriteToolDeleteNotificationRule:    {},
}

// BrandMark identifies the header and sidebar brand mark artwork.
type BrandMark string

// BrandMark values supported by the installation and per-user preferences.
const (
	BrandMarkVulva   BrandMark = "vulva"
	BrandMarkPenis   BrandMark = "penis"
	BrandMarkHand    BrandMark = "hand"
	DefaultBrandMark BrandMark = BrandMarkVulva
)

// Validate checks that the brand mark is one of the supported values.
func (b BrandMark) Validate() error {
	switch b {
	case BrandMarkVulva, BrandMarkPenis, BrandMarkHand:
		return nil
	default:
		return fmt.Errorf("%w: invalid brand_mark %q", ErrInvalid, b)
	}
}

// SfwMode controls whether neutral SFW branding is used automatically, always, or never.
type SfwMode string

// SfwMode values supported by the installation and per-user preferences.
const (
	SfwModeAuto    SfwMode = "auto"
	SfwModeOn      SfwMode = "on"
	SfwModeOff     SfwMode = "off"
	DefaultSfwMode SfwMode = SfwModeAuto
)

// Validate checks that the SFW mode is one of the supported values.
func (m SfwMode) Validate() error {
	switch m {
	case SfwModeAuto, SfwModeOn, SfwModeOff:
		return nil
	default:
		return fmt.Errorf("%w: invalid sfw_mode %q", ErrInvalid, m)
	}
}

// UserPreferences holds a user's optional overrides for installation-wide visual preferences.
// A nil pointer means the user follows the installation default.
type UserPreferences struct {
	BrandMark *BrandMark
	SfwMode   *SfwMode
	UpdatedAt time.Time
}

// Validate checks that any non-nil preference override is a valid enum value.
func (p UserPreferences) Validate() error {
	if p.BrandMark != nil {
		if err := p.BrandMark.Validate(); err != nil {
			return err
		}
	}
	if p.SfwMode != nil {
		if err := p.SfwMode.Validate(); err != nil {
			return err
		}
	}
	return nil
}

// Settings is the singleton service configuration users edit at runtime.
type Settings struct {
	HistoryRetentionDays int
	UserAgent            string
	// GlobalHourlyCap is stamina shared by every instance (0 = off), for setups where
	// several *arr apps hit the same indexers.
	GlobalHourlyCap        int
	SearchPriorityPreset   PriorityPreset
	DownloadPriorityPreset PriorityPreset
	LLMEnabled             bool
	LLMWriteTools          []string
	BrandMark              BrandMark
	SfwMode                SfwMode
	UpdatedAt              time.Time
}

// ValidateLLMWriteTools checks that every write tool is known and appears at most once.
func ValidateLLMWriteTools(tools []string) ([]string, error) {
	if len(tools) == 0 {
		return []string{}, nil
	}
	seen := make(map[string]struct{}, len(tools))
	out := make([]string, 0, len(tools))
	for _, t := range tools {
		if _, ok := validLLMWriteTools[t]; !ok {
			return nil, fmt.Errorf("%w: unknown llm_write_tools value %q", ErrBadRequest, t)
		}
		if _, dup := seen[t]; dup {
			return nil, fmt.Errorf("%w: duplicate llm_write_tools value %q", ErrBadRequest, t)
		}
		seen[t] = struct{}{}
		out = append(out, t)
	}
	return out, nil
}

// Validate enforces the ranges the UI advertises.
func (s Settings) Validate() error {
	if s.HistoryRetentionDays < 1 || s.HistoryRetentionDays > 3650 {
		return fmt.Errorf("%w: history_retention_days must be between 1 and 3650", ErrInvalid)
	}
	if !ValidUserAgent(s.UserAgent) {
		return fmt.Errorf("%w: user_agent must be at most %d bytes after trimming and contain only HTTP field-value bytes before trimming", ErrInvalid, UserAgentMaxBytes)
	}
	if s.GlobalHourlyCap < 0 || s.GlobalHourlyCap > GlobalHourlyCapLimit {
		return fmt.Errorf("%w: global_hourly_cap must be between 0 and %d", ErrInvalid, GlobalHourlyCapLimit)
	}
	return s.validateSelections()
}

// UserAgentMaxBytes is the longest user_agent override, in UTF-8 bytes, after trimming.
const UserAgentMaxBytes = 200

// ValidUserAgent checks submitted header bytes before trimming and the override's
// UTF-8 byte limit after trimming. An empty value selects the built-in identity.
func ValidUserAgent(value string) bool {
	return ValidHeaderValue(value) && len(strings.TrimSpace(value)) <= UserAgentMaxBytes
}

// ValidHeaderValue applies RFC 9110 section 5.5: HTAB, SP, VCHAR and obs-text
// are allowed in field content; every other control byte and DEL is refused.
func ValidHeaderValue(value string) bool {
	for i := range len(value) {
		if b := value[i]; b != '\t' && (b < ' ' || b == 0x7f) {
			return false
		}
	}
	return true
}

// validateSelections checks the priority presets and the opted-in LLM write tools.
func (s Settings) validateSelections() error {
	if err := s.SearchPriorityPreset.Validate(); err != nil {
		return fmt.Errorf("search_priority_preset: %w", err)
	}
	if err := s.DownloadPriorityPreset.Validate(); err != nil {
		return fmt.Errorf("download_priority_preset: %w", err)
	}
	if _, err := ValidateLLMWriteTools(s.LLMWriteTools); err != nil {
		return err
	}
	if s.BrandMark != "" {
		if err := s.BrandMark.Validate(); err != nil {
			return err
		}
	}
	if s.SfwMode != "" {
		if err := s.SfwMode.Validate(); err != nil {
			return err
		}
	}
	return nil
}
