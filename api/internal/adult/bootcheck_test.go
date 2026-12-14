// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package adult_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/lusoris/SnatchArr/api/internal/adult"
	"github.com/lusoris/SnatchArr/api/internal/domain"
)

type mockBootModuleChecker struct {
	enabled bool
	cfg     string
	err     error
}

func (m *mockBootModuleChecker) IsEnabled(_ context.Context, _ string) (bool, error) {
	if m.err != nil {
		return false, m.err
	}
	return m.enabled, nil
}

func (m *mockBootModuleChecker) Get(_ context.Context, id string) (domain.Module, error) {
	if m.err != nil {
		return domain.Module{}, m.err
	}
	return domain.Module{
		ID:      id,
		Enabled: m.enabled,
		Config:  json.RawMessage(m.cfg),
	}, nil
}

func TestCheckBoot(t *testing.T) {
	t.Parallel()

	tmp := t.TempDir()
	existingDir := filepath.Join(tmp, "existing-imagesets")
	if err := os.MkdirAll(existingDir, 0o750); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	testFile := filepath.Join(tmp, "a-regular-file.txt")
	if err := os.WriteFile(testFile, []byte("hello"), 0o600); err != nil {
		t.Fatalf("writeFile: %v", err)
	}

	missingDir := filepath.Join(tmp, "does-not-exist")
	thumbDir := filepath.Join(tmp, "thumbs")

	logger := slog.New(slog.DiscardHandler)
	ctx := context.Background()

	t.Run("missing dir -> error", func(t *testing.T) {
		t.Parallel()
		checker := &mockBootModuleChecker{
			enabled: true,
			cfg:     fmt.Sprintf(`{"image_set_dir":%q,"thumbnail_cache_dir":%q}`, missingDir, thumbDir),
		}
		err := adult.CheckBoot(ctx, checker, logger)
		if err == nil {
			t.Fatal("CheckBoot() want error for missing dir, got nil")
		}
	})

	t.Run("file instead of dir -> error", func(t *testing.T) {
		t.Parallel()
		checker := &mockBootModuleChecker{
			enabled: true,
			cfg:     fmt.Sprintf(`{"image_set_dir":%q,"thumbnail_cache_dir":%q}`, testFile, thumbDir),
		}
		err := adult.CheckBoot(ctx, checker, logger)
		if err == nil {
			t.Fatal("CheckBoot() want error for file instead of dir, got nil")
		}
		if !errors.Is(err, domain.ErrInvalid) {
			t.Fatalf("CheckBoot() error = %v, want ErrInvalid", err)
		}
	})

	t.Run("existing dir -> nil", func(t *testing.T) {
		t.Parallel()
		customThumb := filepath.Join(tmp, "custom-thumbs")
		checker := &mockBootModuleChecker{
			enabled: true,
			cfg:     fmt.Sprintf(`{"image_set_dir":%q,"thumbnail_cache_dir":%q}`, existingDir, customThumb),
		}
		err := adult.CheckBoot(ctx, checker, logger)
		if err != nil {
			t.Fatalf("CheckBoot() want nil, got: %v", err)
		}
		fi, err := os.Stat(customThumb)
		if err != nil || !fi.IsDir() {
			t.Fatalf("CheckBoot() did not create thumbnail dir %q: %v", customThumb, err)
		}
	})

	t.Run("module disabled + missing dir -> nil", func(t *testing.T) {
		t.Parallel()
		checker := &mockBootModuleChecker{
			enabled: false,
			cfg:     fmt.Sprintf(`{"image_set_dir":%q,"thumbnail_cache_dir":%q}`, missingDir, thumbDir),
		}
		err := adult.CheckBoot(ctx, checker, logger)
		if err != nil {
			t.Fatalf("CheckBoot() want nil for disabled module, got: %v", err)
		}
	})

	t.Run("enabled module + existing dir -> .stashignore present", func(t *testing.T) {
		t.Parallel()
		imgDir := filepath.Join(t.TempDir(), "imagesets")
		if err := os.MkdirAll(imgDir, 0o750); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		customThumb := filepath.Join(t.TempDir(), "thumbs")
		checker := &mockBootModuleChecker{
			enabled: true,
			cfg:     fmt.Sprintf(`{"image_set_dir":%q,"thumbnail_cache_dir":%q}`, imgDir, customThumb),
		}
		err := adult.CheckBoot(ctx, checker, logger)
		if err != nil {
			t.Fatalf("CheckBoot() want nil, got: %v", err)
		}
		ignorePath := filepath.Join(imgDir, ".stashignore")
		fi, err := os.Stat(ignorePath)
		if err != nil {
			t.Fatalf("CheckBoot() did not create .stashignore %q: %v", ignorePath, err)
		}
		if fi.IsDir() {
			t.Fatalf("CheckBoot() .stashignore %q is a directory", ignorePath)
		}
	})
}

// deadlineChecker records the deadline of the context its first module read receives.
type deadlineChecker struct {
	mockBootModuleChecker
	deadline    time.Time
	hasDeadline bool
	calls       int
}

func (d *deadlineChecker) IsEnabled(ctx context.Context, id string) (bool, error) {
	d.calls++
	if d.calls == 1 {
		d.deadline, d.hasDeadline = ctx.Deadline()
	}
	if err := ctx.Err(); err != nil {
		return false, fmt.Errorf("deadline checker: %w", err)
	}
	return d.mockBootModuleChecker.IsEnabled(ctx, id)
}

// TestCheckBootKeepsTheCallerDeadline pins #1499 for the adult boot hook: the
// module reads run under the caller's context, so the fx start deadline bounds
// them, not a shorter fixed one.
func TestCheckBootKeepsTheCallerDeadline(t *testing.T) {
	t.Parallel()
	logger := slog.New(slog.DiscardHandler)
	cases := []struct {
		name   string
		bound  time.Duration
		cancel bool
	}{
		{name: "start deadline of 15 s reaches the module read", bound: 15 * time.Second},
		{name: "6 s deadline, past the old fixed 5 s, reaches the module read", bound: 6 * time.Second},
		{name: "canceled start context fails the boot check", bound: 15 * time.Second, cancel: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(t.Context(), tc.bound)
			defer cancel()
			if tc.cancel {
				cancel()
			}
			checker := &deadlineChecker{enabled: false}
			err := adult.CheckBoot(ctx, checker, logger)
			want, _ := ctx.Deadline()
			if !checker.hasDeadline || !checker.deadline.Equal(want) {
				t.Fatalf("module read deadline = %v (set %v), want the caller's %v", checker.deadline, checker.hasDeadline, want)
			}
			if tc.cancel != (err != nil) || tc.cancel && !errors.Is(err, context.Canceled) {
				t.Fatalf("CheckBoot() error = %v, want canceled %v", err, tc.cancel)
			}
		})
	}
}
