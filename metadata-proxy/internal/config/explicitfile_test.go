// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package config_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"go.uber.org/fx"

	gconfig "github.com/golusoris/golusoris/core/config"

	"github.com/lusoris/SnatchArr/metadata-proxy/internal/config"
)

type contentCheckCase struct {
	name          string
	ext           string
	explicitBytes []byte
	useSymlink    bool
	useNamedPipe  bool
	stallReadCall int32
	statTimeout   time.Duration
	afterDecorate func(t *testing.T, path string, before os.FileInfo)
	wantMode      config.Mode
	wantErr       error
	wantExtraErr  error
	wantAnyErr    bool
	maxElapsed    time.Duration
}

func TestExplicitFileContentAndRegularCheck(t *testing.T) {
	cases := []contentCheckCase{
		{
			name:          "positive: unchanged explicit YAML file accepted",
			ext:           ".yaml",
			explicitBytes: []byte(explicitEnforceYAML),
			wantMode:      config.ModeEnforce,
		},
		{
			name:          "positive: unchanged explicit JSON file accepted",
			ext:           ".json",
			explicitBytes: []byte(`{"metadata_proxy":{"mode":"enforce"}}`),
			wantMode:      config.ModeEnforce,
		},
		{
			name:          "positive: symlink to regular explicit file accepted",
			ext:           ".yaml",
			explicitBytes: []byte(explicitEnforceYAML),
			useSymlink:    true,
			wantMode:      config.ModeEnforce,
		},
		{
			name:          "negative: same-length edit with mtime restored between decorate and Verify",
			ext:           ".yaml",
			explicitBytes: []byte(explicitEnforceYAML),
			afterDecorate: rewriteExplicitSameLengthAndMtime,
			wantErr:       config.ErrConfigFileChanged,
		},
		{
			name:          "negative: comment-only same-length edit with mtime restored, caught by the digest alone",
			ext:           ".yaml",
			explicitBytes: []byte(explicitCommentAYAML),
			afterDecorate: rewriteExplicitCommentSameLengthAndMtime,
			wantErr:       config.ErrConfigFileChanged,
		},
		{
			name:         "negative: explicit file is a named pipe",
			ext:          ".yaml",
			useNamedPipe: true,
			statTimeout:  40 * time.Millisecond,
			wantErr:      config.ErrConfigFileNotRegular,
			maxElapsed:   250 * time.Millisecond,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			defaultFile, explicitPath, before := setupContentCaseFiles(t, tc)
			t.Setenv(config.ConfigFileEnv, explicitPath)
			runContentCheckCase(t, tc, defaultFile, explicitPath, before)
		})
	}
}

func TestExplicitFileReadDeadlineAndSizeBounds(t *testing.T) {
	cases := []contentCheckCase{
		{
			name:          "negative: read seam stalls past StatTimeout at decorate",
			ext:           ".yaml",
			explicitBytes: []byte(explicitEnforceYAML),
			stallReadCall: 1,
			statTimeout:   20 * time.Millisecond,
			wantErr:       context.DeadlineExceeded,
		},
		{
			name:          "negative: read seam stalls past StatTimeout at Verify",
			ext:           ".yaml",
			explicitBytes: []byte(explicitEnforceYAML),
			stallReadCall: 2,
			statTimeout:   20 * time.Millisecond,
			wantErr:       config.ErrConfigFileChanged,
			wantExtraErr:  context.DeadlineExceeded,
		},
		{
			name:          "boundary: explicit file of MaxConfigFileBytes accepted",
			ext:           ".yaml",
			explicitBytes: buildSizedExplicitYAML(config.MaxConfigFileBytes),
			wantMode:      config.ModeEnforce,
		},
		{
			name:          "boundary: explicit file of MaxConfigFileBytes+1 rejected",
			ext:           ".yaml",
			explicitBytes: buildSizedExplicitYAML(config.MaxConfigFileBytes + 1),
			wantAnyErr:    true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			defaultFile, explicitPath, before := setupContentCaseFiles(t, tc)
			t.Setenv(config.ConfigFileEnv, explicitPath)
			runContentCheckCase(t, tc, defaultFile, explicitPath, before)
		})
	}
}

func runContentCheckCase(
	t *testing.T,
	tc contentCheckCase,
	defaultFile, explicitPath string,
	before os.FileInfo,
) {
	t.Helper()
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	var readCalls atomic.Int32
	override := &config.CoreOptionsOverride{
		Files:        []string{defaultFile},
		DisableWatch: true,
		StatTimeout:  tc.statTimeout,
		ReadFunc:     makeStallingReadFunc(tc.stallReadCall, &readCalls, release),
	}
	start := time.Now()
	compiled, err := executeDecoratedFX(t, override, func() {
		if tc.afterDecorate != nil && before != nil {
			tc.afterDecorate(t, explicitPath, before)
		}
	})
	elapsed := time.Since(start)
	assertContentCheckOutcome(t, tc, explicitPath, compiled, err, elapsed)
}

func setupContentCaseFiles(t *testing.T, tc contentCheckCase) (string, string, os.FileInfo) {
	t.Helper()
	dir := t.TempDir()
	defaultFile := filepath.Join(dir, "default.yaml")
	writeFixtureFile(t, defaultFile, defaultFixtureYAML)
	if tc.useNamedPipe {
		fifoPath := createNamedPipeOrSkip(t, dir, "explicit"+tc.ext)
		return defaultFile, fifoPath, nil
	}
	target := filepath.Join(dir, "explicit"+tc.ext)
	if err := os.WriteFile(target, tc.explicitBytes, 0o600); err != nil {
		t.Fatalf("write %s: %v", target, err)
	}
	before, err := os.Stat(target)
	if err != nil {
		t.Fatalf("stat %s: %v", target, err)
	}
	if !tc.useSymlink {
		return defaultFile, target, before
	}
	link := filepath.Join(dir, "link"+tc.ext)
	if err := os.Symlink(target, link); err != nil {
		t.Fatalf("symlink %s -> %s: %v", link, target, err)
	}
	return defaultFile, link, before
}

func createNamedPipeOrSkip(t *testing.T, dir, name string) string {
	t.Helper()
	switch runtime.GOOS {
	case "aix", "darwin", "dragonfly", "freebsd", "illumos", "linux", "netbsd", "openbsd", "solaris":
	default:
		t.Skipf("skipped on %s: named pipes require a Unix platform", runtime.GOOS)
	}
	fifoPath := filepath.Join(dir, name)
	cmd := exec.CommandContext(t.Context(), "mkfifo", fifoPath)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("mkfifo %s: %v (%s)", fifoPath, err, string(out))
	}
	info, err := os.Stat(fifoPath)
	if err != nil || info.Mode()&os.ModeNamedPipe == 0 {
		t.Fatalf("expected named pipe at %s, stat=(%v, %v)", fifoPath, info, err)
	}
	armPipeBackstop(t, fifoPath, 350*time.Millisecond)
	return fifoPath
}

func armPipeBackstop(t *testing.T, fifoPath string, delay time.Duration) {
	t.Helper()
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	go func() {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-done:
			return
		case <-timer.C:
			f, err := os.OpenFile(fifoPath, os.O_RDWR, 0)
			if err == nil {
				_ = f.Close()
			}
		}
	}()
}

func makeStallingReadFunc(
	stallCall int32,
	calls *atomic.Int32,
	release <-chan struct{},
) func(string) ([]byte, error) {
	if stallCall == 0 {
		return nil
	}
	return func(path string) ([]byte, error) {
		if calls.Add(1) == stallCall {
			timer := time.NewTimer(250 * time.Millisecond)
			defer timer.Stop()
			select {
			case <-release:
			case <-timer.C:
			}
		}
		return os.ReadFile(path)
	}
}

func executeDecoratedFX(
	t *testing.T,
	override *config.CoreOptionsOverride,
	afterDecorate func(),
) (*config.Compiled, error) {
	t.Helper()
	var compiled *config.Compiled
	fxApp := fx.New(
		fx.NopLogger,
		gconfig.Module,
		fx.Decorate(func(p config.CoreDecorateParams) (gconfig.Options, error) {
			p.Options.EnvPrefix = testEnvPrefix
			out, err := config.DecorateCoreOptionsFX(p)
			if err == nil && afterDecorate != nil {
				afterDecorate()
			}
			return out, err
		}),
		config.Module,
		fx.Supply(override),
		fx.Populate(&compiled),
	)
	return compiled, fxApp.Err()
}

func assertContentCheckOutcome(
	t *testing.T,
	tc contentCheckCase,
	explicitPath string,
	compiled *config.Compiled,
	err error,
	elapsed time.Duration,
) {
	t.Helper()
	if tc.maxElapsed > 0 && elapsed > tc.maxElapsed {
		t.Fatalf("elapsed = %s, want <= %s (err=%v)", elapsed, tc.maxElapsed, err)
	}
	if tc.wantErr != nil || tc.wantAnyErr {
		assertExpectedContentError(t, tc, explicitPath, compiled, err)
		return
	}
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if compiled.Options.Mode != tc.wantMode {
		t.Fatalf("Mode = %q, want %q", compiled.Options.Mode, tc.wantMode)
	}
}

func assertExpectedContentError(
	t *testing.T,
	tc contentCheckCase,
	explicitPath string,
	compiled *config.Compiled,
	err error,
) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected error for %s, got nil (mode=%q)", tc.name, compiled.Options.Mode)
	}
	if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
		t.Fatalf("err = %v, want errors.Is(_, %v)", err, tc.wantErr)
	}
	if tc.wantExtraErr != nil && !errors.Is(err, tc.wantExtraErr) {
		t.Fatalf("err = %v, want errors.Is(_, %v)", err, tc.wantExtraErr)
	}
	if !strings.Contains(err.Error(), explicitPath) {
		t.Fatalf("err %q does not mention %q", err.Error(), explicitPath)
	}
}

// explicitCommentAYAML and explicitCommentBYAML differ only in a comment byte: same keys, values and
// length, so after an mtime restore the content digest is the only check that tells them apart.
const (
	explicitCommentAYAML = "metadata_proxy:\n  mode: enforce\n# a\n"
	explicitCommentBYAML = "metadata_proxy:\n  mode: enforce\n# b\n"
)

func rewriteExplicitSameLengthAndMtime(t *testing.T, path string, before os.FileInfo) {
	t.Helper()
	rewriteSameLengthKeepMtime(t, path, before, explicitPaddedYAML)
}

func rewriteExplicitCommentSameLengthAndMtime(t *testing.T, path string, before os.FileInfo) {
	t.Helper()
	rewriteSameLengthKeepMtime(t, path, before, explicitCommentBYAML)
}

// rewriteSameLengthKeepMtime overwrites path in place with replacement (same size, same inode) and
// restores the modification time decorate recorded.
func rewriteSameLengthKeepMtime(t *testing.T, path string, before os.FileInfo, replacement string) {
	t.Helper()
	if int64(len(replacement)) != before.Size() {
		t.Fatalf("replacement length %d != file size %d", len(replacement), before.Size())
	}
	f, err := os.OpenFile(path, os.O_WRONLY, 0o600)
	if err != nil {
		t.Errorf("open %s: %v", path, err)
		return
	}
	_, writeErr := f.WriteString(replacement)
	closeErr := f.Close()
	if writeErr != nil || closeErr != nil {
		t.Errorf("rewrite %s: write=%v close=%v", path, writeErr, closeErr)
		return
	}
	if err := os.Chtimes(path, before.ModTime(), before.ModTime()); err != nil {
		t.Errorf("restore mtime %s: %v", path, err)
	}
}

func buildSizedExplicitYAML(size int) []byte {
	var b strings.Builder
	b.Grow(size)
	b.WriteString(explicitEnforceYAML)
	commentLine := "#" + strings.Repeat("a", 78) + "\n"
	for b.Len()+len(commentLine) < size {
		b.WriteString(commentLine)
	}
	rem := size - b.Len()
	if rem >= 2 {
		b.WriteByte('#')
		b.WriteString(strings.Repeat("b", rem-2))
		b.WriteByte('\n')
	} else if rem == 1 {
		b.WriteByte('\n')
	}
	return []byte(b.String())
}

type consumptionCase struct {
	name              string
	hasDefault        bool
	explicitBody      string
	envOverrides      map[string]string
	unsetExplicitEnv  bool
	disableEnv        bool
	dropExplicitFile  bool
	wantMode          config.Mode
	wantMaxTunnels    int
	wantErr           error
	wantKeyInErr      string
	wantZeroReadCalls bool
}

func TestExplicitFileConsumptionCheck(t *testing.T) {
	for _, tc := range consumptionCases() {
		t.Run(tc.name, func(t *testing.T) {
			defaultFile, explicitFile, envVal := setupConsumptionFiles(t, tc)
			t.Setenv(config.ConfigFileEnv, envVal)
			for k, v := range tc.envOverrides {
				t.Setenv(k, v)
			}
			runConsumptionCase(t, tc, defaultFile, explicitFile)
		})
	}
}

func consumptionCases() []consumptionCase {
	fullExplicitLogYAML := "metadata_proxy:\n  mode: log\n  max_tunnels: 42\n  listeners:\n    - app: sonarr\n      port: 18081\n  allow_hosts:\n    - skyhook.sonarr.tv\n"
	return []consumptionCase{
		{
			name:           "positive: explicit file consumed by loader",
			hasDefault:     true,
			explicitBody:   "metadata_proxy:\n  mode: enforce\n  max_tunnels: 42\n",
			wantMode:       config.ModeEnforce,
			wantMaxTunnels: 42,
		},
		{
			name:           "positive: explicit key overridden by environment under test prefix",
			hasDefault:     false,
			explicitBody:   fullExplicitLogYAML,
			envOverrides:   map[string]string{testEnvPrefix + "METADATA_PROXY_MODE": "enforce"},
			wantMode:       config.ModeEnforce,
			wantMaxTunnels: 42,
		},
		{
			name:             "negative: consumption fails when loader skips explicit file",
			hasDefault:       true,
			explicitBody:     explicitEnforceYAML,
			dropExplicitFile: true,
			wantErr:          config.ErrConfigFileChanged,
			wantKeyInErr:     "metadata_proxy.mode",
		},
		{
			name:             "negative: consumption fails when explicit key is absent from loaded config",
			hasDefault:       false,
			explicitBody:     "metadata_proxy:\n  max_tunnels: 42\n  refuse_hosts: null\n",
			dropExplicitFile: true,
			wantErr:          config.ErrConfigFileChanged,
			wantKeyInErr:     "metadata_proxy.max_tunnels",
		},
		{
			name:              "boundary: DisableEnv skips explicit file read and consumption check",
			hasDefault:        true,
			disableEnv:        true,
			wantMode:          config.ModeLog,
			wantMaxTunnels:    config.DefaultMaxTunnels,
			wantZeroReadCalls: true,
		},
		{
			name:              "boundary: unset ConfigFileEnv skips explicit file read and consumption check",
			hasDefault:        true,
			unsetExplicitEnv:  true,
			wantMode:          config.ModeLog,
			wantMaxTunnels:    config.DefaultMaxTunnels,
			wantZeroReadCalls: true,
		},
	}
}

func runConsumptionCase(t *testing.T, tc consumptionCase, defaultFile, explicitFile string) {
	t.Helper()
	var readCalls atomic.Int32
	check := config.NewExplicitFileCheck()
	decorated, err := config.DecorateCoreOptionsFX(config.CoreDecorateParams{
		Options: gconfig.Options{EnvPrefix: testEnvPrefix, Delimiter: "."},
		Override: &config.CoreOptionsOverride{
			Files:        []string{defaultFile},
			DisableEnv:   tc.disableEnv,
			DisableWatch: true,
			ReadFunc: func(path string) ([]byte, error) {
				readCalls.Add(1)
				return os.ReadFile(path)
			},
		},
		Check: check,
	})
	if err != nil {
		t.Fatalf("DecorateCoreOptionsFX: %v", err)
	}
	if tc.dropExplicitFile {
		decorated.Files = slices.DeleteFunc(decorated.Files, func(p string) bool { return p == explicitFile })
	}
	coreCfg, err := gconfig.New(decorated)
	if err != nil {
		t.Fatalf("gconfig.New: %v", err)
	}
	compiled, err := config.LoadChecked(coreCfg, check)
	assertConsumptionOutcome(t, tc, explicitFile, compiled, err, int(readCalls.Load()))
}

func setupConsumptionFiles(t *testing.T, tc consumptionCase) (string, string, string) {
	t.Helper()
	dir := t.TempDir()
	defaultFile := filepath.Join(dir, "default.yaml")
	if tc.hasDefault {
		writeFixtureFile(t, defaultFile, defaultFixtureYAML)
	}
	explicitFile := filepath.Join(dir, "explicit.yaml")
	if tc.unsetExplicitEnv {
		return defaultFile, explicitFile, ""
	}
	if tc.disableEnv {
		return defaultFile, explicitFile, filepath.Join(dir, "missing-explicit.yaml")
	}
	writeFixtureFile(t, explicitFile, tc.explicitBody)
	return defaultFile, explicitFile, explicitFile
}

func assertConsumptionOutcome(
	t *testing.T,
	tc consumptionCase,
	explicitFile string,
	compiled *config.Compiled,
	err error,
	reads int,
) {
	t.Helper()
	if tc.wantZeroReadCalls && reads != 0 {
		t.Fatalf("read calls = %d, want 0", reads)
	}
	if tc.wantErr != nil {
		assertExpectedConsumptionError(t, tc, explicitFile, err)
		return
	}
	if err != nil {
		t.Fatalf("LoadChecked unexpected error: %v", err)
	}
	if compiled.Options.Mode != tc.wantMode || compiled.Options.MaxTunnels != tc.wantMaxTunnels {
		t.Fatalf("got (mode=%q, max_tunnels=%d), want (%q, %d)",
			compiled.Options.Mode, compiled.Options.MaxTunnels, tc.wantMode, tc.wantMaxTunnels)
	}
}

func assertExpectedConsumptionError(t *testing.T, tc consumptionCase, explicitFile string, err error) {
	t.Helper()
	if !errors.Is(err, tc.wantErr) {
		t.Fatalf("LoadChecked error = %v, want errors.Is(_, %v)", err, tc.wantErr)
	}
	if !strings.Contains(err.Error(), tc.wantKeyInErr) || !strings.Contains(err.Error(), explicitFile) {
		t.Fatalf("LoadChecked error %q must name key %q and path %q", err.Error(), tc.wantKeyInErr, explicitFile)
	}
}
