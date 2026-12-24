// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package config_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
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
	wantReads     int32
}

func TestExplicitFileContentAndRegularCheck(t *testing.T) {
	for _, tc := range contentCheckCases() {
		t.Run(tc.name, func(t *testing.T) {
			defaultFile, explicitPath, before := setupContentCaseFiles(t, tc)
			t.Setenv(config.ConfigFileEnv, explicitPath)
			runContentCheckCase(t, tc, defaultFile, explicitPath, before)
		})
	}
}

// contentCheckCases lists the explicit-file content and regular-mode cases, including the handover cases K1 to K3.
func contentCheckCases() []contentCheckCase {
	return append(handoverCases(), []contentCheckCase{
		{
			name: "positive: unchanged explicit YAML file accepted",
			ext:  ".yaml", explicitBytes: []byte(explicitEnforceYAML),
			wantMode: config.ModeEnforce,
		},
		{
			name: "positive: unchanged explicit JSON file accepted",
			ext:  ".json", explicitBytes: []byte(`{"metadata_proxy":{"mode":"enforce"}}`),
			wantMode: config.ModeEnforce,
		},
		{
			name: "positive: symlink to regular explicit file accepted",
			ext:  ".yaml", explicitBytes: []byte(explicitEnforceYAML),
			useSymlink: true, wantMode: config.ModeEnforce,
		},
		{
			name: "negative: explicit file is a named pipe",
			ext:  ".yaml", useNamedPipe: true,
			statTimeout: 40 * time.Millisecond, wantErr: config.ErrConfigFileNotRegular,
			maxElapsed: 250 * time.Millisecond,
		},
	}...)
}

// handoverCases are K1 to K3: the file changes after the check, and the checked bytes are what loads.
func handoverCases() []contentCheckCase {
	return []contentCheckCase{
		{
			name: "positive: file rewritten after the check, mtime restored: the checked bytes load",
			ext:  ".yaml", explicitBytes: []byte(explicitEnforceYAML),
			afterDecorate: rewriteExplicitSameLengthAndMtime,
			wantMode:      config.ModeEnforce, wantReads: 1,
		},
		{
			name: "positive: comment-only rewrite after the check: the checked bytes load",
			ext:  ".yaml", explicitBytes: []byte(explicitCommentAYAML),
			afterDecorate: rewriteExplicitCommentSameLengthAndMtime,
			wantMode:      config.ModeEnforce, wantReads: 1,
		},
		{
			name: "positive: file removed after the check: the checked bytes load",
			ext:  ".yaml", explicitBytes: []byte(explicitEnforceYAML),
			afterDecorate: removeExplicitAfterCheck,
			wantMode:      config.ModeEnforce, wantReads: 1,
		},
		{
			name: "positive: file replaced by a named pipe after the check: the checked bytes load, no wait",
			ext:  ".yaml", explicitBytes: []byte(explicitEnforceYAML),
			afterDecorate: replaceExplicitWithNamedPipe,
			wantMode:      config.ModeEnforce, wantReads: 1,
			maxElapsed: 250 * time.Millisecond,
		},
	}
}

// TestExplicitFileReadDeadlineAndSizeBounds checks bounded reads and both sides of the byte cap.
func TestExplicitFileReadDeadlineAndSizeBounds(t *testing.T) {
	cases := []contentCheckCase{
		{
			name: "negative: read seam stalls past StatTimeout at decorate",
			ext:  ".yaml", explicitBytes: []byte(explicitEnforceYAML),
			stallReadCall: 1, statTimeout: 20 * time.Millisecond,
			wantErr: context.DeadlineExceeded,
		},
		{
			name: "boundary: the explicit path is read once, so a stall on a second read never happens",
			ext:  ".yaml", explicitBytes: []byte(explicitEnforceYAML),
			stallReadCall: 2, statTimeout: 20 * time.Millisecond,
			wantMode: config.ModeEnforce, wantReads: 1,
		},
		{
			name: "boundary: explicit file of MaxConfigFileBytes accepted",
			ext:  ".yaml", explicitBytes: buildSizedExplicitYAML(config.MaxConfigFileBytes),
			wantMode: config.ModeEnforce,
		},
		{
			name: "boundary: explicit file of MaxConfigFileBytes+1 rejected",
			ext:  ".yaml", explicitBytes: buildSizedExplicitYAML(config.MaxConfigFileBytes + 1),
			wantAnyErr: true,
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

// runContentCheckCase loads a fixture with optional stalls and verifies its content, timing and read count.
func runContentCheckCase(t *testing.T, tc contentCheckCase, defaultFile, explicitPath string, before os.FileInfo) {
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
	if tc.wantReads > 0 && readCalls.Load() != tc.wantReads {
		t.Fatalf("explicit file reads = %d, want %d", readCalls.Load(), tc.wantReads)
	}
}

// removeExplicitAfterCheck deletes the explicit file once the decorate step has read it.
func removeExplicitAfterCheck(t *testing.T, path string, _ os.FileInfo) {
	t.Helper()
	if err := os.Remove(path); err != nil {
		t.Fatalf("remove %s: %v", path, err)
	}
}

// replaceExplicitWithNamedPipe puts a named pipe at the explicit path once the decorate step has read it.
func replaceExplicitWithNamedPipe(t *testing.T, path string, _ os.FileInfo) {
	t.Helper()
	removeExplicitAfterCheck(t, path, nil)
	createNamedPipeOrSkip(t, filepath.Dir(path), filepath.Base(path))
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

// makeStallingReadFunc stalls only the chosen explicit-file read until release or its backstop.
func makeStallingReadFunc(stallCall int32, calls *atomic.Int32, release <-chan struct{}) func(string) ([]byte, os.FileInfo, error) {
	return func(path string) ([]byte, os.FileInfo, error) {
		if !isExplicitFixture(path) {
			return readFixtureWithInfo(path)
		}
		if calls.Add(1) == stallCall {
			timer := time.NewTimer(250 * time.Millisecond)
			defer timer.Stop()
			select {
			case <-release:
			case <-timer.C:
			}
		}
		return readFixtureWithInfo(path)
	}
}

func readFixtureWithInfo(path string) ([]byte, os.FileInfo, error) {
	// #nosec G304 -- test fixture path under t.TempDir
	file, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, nil, err
	}
	data, err := io.ReadAll(file)
	return data, info, err
}

// executeDecoratedFX loads configuration through fx and applies the post-decoration fixture change.
func executeDecoratedFX(t *testing.T, override *config.CoreOptionsOverride, afterDecorate func()) (*config.Compiled, error) {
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
	wantNewErr        string
	wantZeroReadCalls bool
}

func TestExplicitFileHandover(t *testing.T) {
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

// TestExplicitFileNamesDefaultPath checks that aliases load once and a distinct default stays in both lists.
func TestExplicitFileNamesDefaultPath(t *testing.T) {
	const listeners = "  listeners:\n    - app: sonarr\n      port: 18081\n  allow_hosts:\n    - skyhook.sonarr.tv\n"
	dir := t.TempDir()
	base := filepath.Base(config.DefaultConfigFile)
	defaultFile := filepath.Join(dir, base)
	other := filepath.Join(dir, "other.yaml")
	for _, tc := range []struct {
		name     string
		explicit string
		want     []string
	}{
		{"identical absolute", defaultFile, []string{defaultFile}},
		{"dot relative", "./" + base, []string{defaultFile}},
		{"plain relative", base, []string{defaultFile}},
		{"different file", filepath.Base(other), []string{defaultFile, other}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Chdir(dir)
			t.Setenv(config.ConfigFileEnv, tc.explicit)
			writeFixtureFile(t, defaultFile, defaultFixtureYAML)
			writeFixtureFile(t, tc.explicit, explicitEnforceYAML+"  max_tunnels: 42\n"+listeners)
			decorated, err := config.DecorateCoreOptionsFX(config.CoreDecorateParams{
				Options: gconfig.Options{
					EnvPrefix:     testEnvPrefix,
					Delimiter:     ".",
					Files:         []string{defaultFile},
					RequiredFiles: []string{defaultFile},
				},
			})
			if err != nil {
				t.Fatalf("DecorateCoreOptionsFX: %v", err)
			}
			assertFileEntries(t, "Files", decorated.Files, tc.want, tc.explicit)
			assertFileEntries(t, "RequiredFiles", decorated.RequiredFiles, tc.want, tc.explicit)
			writeFixtureFile(t, tc.explicit, "metadata_proxy:\n  mode: log\n  max_tunnels: 7\n"+listeners)
			assertCheckedConfig(t, decorated, 42)
		})
	}
}

// TestExplicitFileAliases excludes filesystem aliases before merging any post-decoration values.
func TestExplicitFileAliases(t *testing.T) {
	for _, kind := range []string{"explicit symlink", "default symlink", "hard link", "distinct"} {
		t.Run(kind, func(t *testing.T) {
			defaultFile, explicitFile := setupAliasFiles(t, kind)
			t.Setenv(config.ConfigFileEnv, explicitFile)
			decorated, err := config.DecorateCoreOptionsFX(config.CoreDecorateParams{
				Options: gconfig.Options{
					EnvPrefix: testEnvPrefix, Delimiter: ".",
					Files: []string{defaultFile}, RequiredFiles: []string{defaultFile},
				},
			})
			if err != nil {
				t.Fatalf("DecorateCoreOptionsFX: %v", err)
			}
			want := []string{explicitFile}
			wantMax := config.DefaultMaxTunnels
			if kind == "distinct" {
				want = []string{defaultFile, explicitFile}
				wantMax = 42
			}
			assertFileEntries(t, "Files", decorated.Files, want, explicitFile)
			assertFileEntries(t, "RequiredFiles", decorated.RequiredFiles, want, explicitFile)
			writeFixtureFile(t, explicitFile, defaultFixtureYAML+"  max_tunnels: 7\n")
			assertCheckedConfig(t, decorated, wantMax)
		})
	}
}

// setupAliasFiles creates both symlink directions, a hard link, or independent configuration files.
func setupAliasFiles(t *testing.T, kind string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	defaultFile, explicitFile := filepath.Join(dir, "default.yaml"), filepath.Join(dir, "explicit.yaml")
	target, link := explicitFile, defaultFile
	if kind == "explicit symlink" {
		target, link = defaultFile, explicitFile
	}
	writeFixtureFile(t, target, strings.Replace(defaultFixtureYAML, "mode: log", "mode: enforce", 1))
	if kind == "distinct" {
		writeFixtureFile(t, defaultFile, defaultFixtureYAML+"  max_tunnels: 42\n")
	} else if kind == "hard link" {
		if err := os.Link(target, link); err != nil {
			t.Fatalf("hard link: %v", err)
		}
	} else if err := os.Symlink(target, link); err != nil {
		if errors.Is(err, os.ErrPermission) || (runtime.GOOS == "windows" && errors.Is(err, syscall.Errno(1314))) {
			t.Skipf("symlink not permitted: %v", err)
		}
		t.Fatalf("symlink: %v", err)
	}
	return defaultFile, explicitFile
}

// TestExplicitAliasStatFailure keeps unreadable entries for the loader but returns an expired deadline.
func TestExplicitAliasStatFailure(t *testing.T) {
	for _, stall := range []bool{false, true} {
		t.Run(fmt.Sprintf("stalled=%t", stall), func(t *testing.T) {
			defaultFile, explicitFile := setupAliasFiles(t, "distinct")
			t.Setenv(config.ConfigFileEnv, explicitFile)
			release := make(chan struct{})
			t.Cleanup(func() { close(release) })
			decorated, err := config.DecorateCoreOptionsFX(config.CoreDecorateParams{
				Options: gconfig.Options{RequiredFiles: []string{defaultFile}},
				Override: &config.CoreOptionsOverride{
					Files: []string{defaultFile}, StatTimeout: 40 * time.Millisecond,
					StatFunc: func(path string) (os.FileInfo, error) {
						if path == explicitFile {
							return os.Stat(path)
						}
						if stall {
							<-release
						}
						return nil, os.ErrPermission
					},
				},
			})
			if stall {
				if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), defaultFile) {
					t.Fatalf("alias stat: %v, want deadline naming %q", err, defaultFile)
				}
				return
			}
			if err != nil {
				t.Fatalf("alias stat must defer error to loader: %v", err)
			}
			want := []string{defaultFile, explicitFile}
			assertFileEntries(t, "Files", decorated.Files, want, explicitFile)
			assertFileEntries(t, "RequiredFiles", decorated.RequiredFiles, want, explicitFile)
			if _, err := gconfig.New(decorated); !errors.Is(err, os.ErrPermission) {
				t.Fatalf("loader error = %v, want os.ErrPermission", err)
			}
		})
	}
}

// assertFileEntries counts each expected absolute path independently of the loader's comparison key.
func assertFileEntries(t *testing.T, name string, list, want []string, explicit string) {
	t.Helper()
	counts := make(map[string]int)
	for _, path := range list {
		abs, err := filepath.Abs(path)
		if err != nil {
			t.Fatalf("Abs(%q): %v", path, err)
		}
		counts[abs]++
	}
	for _, path := range want {
		if n := counts[path]; n != 1 {
			t.Errorf("%s lists %q %d times, want once", name, path, n)
			return
		}
	}
	if len(list) != len(want) || !slices.Contains(list, explicit) {
		t.Errorf("%s = %q, want %d entries including %q", name, list, len(want), explicit)
	}
}

// assertCheckedConfig verifies that the loader gets the checked values even after a rewrite to log mode.
func assertCheckedConfig(t *testing.T, decorated gconfig.Options, wantMax int) {
	t.Helper()
	coreCfg, err := gconfig.New(decorated)
	if err != nil {
		t.Fatalf("gconfig.New: %v", err)
	}
	compiled, err := config.Load(coreCfg)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if compiled.Options.Mode != config.ModeEnforce || compiled.Options.MaxTunnels != wantMax {
		t.Fatalf("got (mode=%q, max_tunnels=%d), want the checked (enforce, %d); post-check value must not merge",
			compiled.Options.Mode, compiled.Options.MaxTunnels, wantMax)
	}
}

// consumptionCases covers file consumption, environment precedence and bypass conditions.
func consumptionCases() []consumptionCase {
	fullExplicitLogYAML := "metadata_proxy:\n  mode: log\n  max_tunnels: 42\n  listeners:\n    - app: sonarr\n      port: 18081\n  allow_hosts:\n    - skyhook.sonarr.tv\n"
	return []consumptionCase{
		{
			name:       "positive: explicit file consumed by loader",
			hasDefault: true, explicitBody: "metadata_proxy:\n  mode: enforce\n  max_tunnels: 42\n",
			wantMode: config.ModeEnforce, wantMaxTunnels: 42,
		},
		{
			name:       "positive: explicit key overridden by environment under test prefix",
			hasDefault: false, explicitBody: fullExplicitLogYAML,
			envOverrides: map[string]string{testEnvPrefix + "METADATA_PROXY_MODE": "enforce"},
			wantMode:     config.ModeEnforce, wantMaxTunnels: 42,
		},
		{
			name:       "negative: a caller that drops the explicit file from Files fails New",
			hasDefault: true, explicitBody: explicitEnforceYAML,
			dropExplicitFile: true,
			wantNewErr:       "RequiredFiles",
		},
		{
			name:       "boundary: DisableEnv skips explicit file read and consumption check",
			hasDefault: true, disableEnv: true,
			wantMode: config.ModeLog, wantMaxTunnels: config.DefaultMaxTunnels,
			wantZeroReadCalls: true,
		},
		{
			name:       "boundary: unset ConfigFileEnv skips explicit file read and consumption check",
			hasDefault: true, unsetExplicitEnv: true,
			wantMode: config.ModeLog, wantMaxTunnels: config.DefaultMaxTunnels,
			wantZeroReadCalls: true,
		},
	}
}

func runConsumptionCase(t *testing.T, tc consumptionCase, defaultFile, explicitFile string) {
	t.Helper()
	var readCalls atomic.Int32
	decorated, err := config.DecorateCoreOptionsFX(config.CoreDecorateParams{
		Options: gconfig.Options{EnvPrefix: testEnvPrefix, Delimiter: "."},
		Override: &config.CoreOptionsOverride{
			Files:        []string{defaultFile},
			DisableEnv:   tc.disableEnv,
			DisableWatch: true,
			ReadFunc: func(path string) ([]byte, os.FileInfo, error) {
				if path == explicitFile {
					readCalls.Add(1)
				}
				return readFixtureWithInfo(path)
			},
		},
	})
	if err != nil {
		t.Fatalf("DecorateCoreOptionsFX: %v", err)
	}
	if tc.dropExplicitFile {
		decorated.Files = slices.DeleteFunc(decorated.Files, func(p string) bool { return p == explicitFile })
	}
	coreCfg, err := gconfig.New(decorated)
	if tc.wantNewErr != "" {
		if err == nil || !strings.Contains(err.Error(), tc.wantNewErr) || !strings.Contains(err.Error(), explicitFile) {
			t.Fatalf("gconfig.New error = %v, want one naming %q and %q", err, tc.wantNewErr, explicitFile)
		}
		return
	}
	if err != nil {
		t.Fatalf("gconfig.New: %v", err)
	}
	compiled, err := config.Load(coreCfg)
	assertConsumptionOutcome(t, tc, compiled, err, int(readCalls.Load()))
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

// assertConsumptionOutcome checks the read count and the loaded values of one handover case: one read of
// the explicit file (New takes the checked bytes and reads nothing), none when no explicit file applies.
func assertConsumptionOutcome(
	t *testing.T,
	tc consumptionCase,
	compiled *config.Compiled,
	err error,
	reads int,
) {
	t.Helper()
	want := 1
	if tc.wantZeroReadCalls {
		want = 0
	}
	if reads != want {
		t.Fatalf("read calls = %d, want %d", reads, want)
	}
	if err != nil {
		t.Fatalf("Load unexpected error: %v", err)
	}
	if compiled.Options.Mode != tc.wantMode || compiled.Options.MaxTunnels != tc.wantMaxTunnels {
		t.Fatalf("got (mode=%q, max_tunnels=%d), want (%q, %d)",
			compiled.Options.Mode, compiled.Options.MaxTunnels, tc.wantMode, tc.wantMaxTunnels)
	}
}

// isExplicitFixture reports whether path names the explicit fixture (explicit.* or its link.* symlink),
// so read counts leave out the default file that the loader also reads through the seam.
func isExplicitFixture(path string) bool {
	base := filepath.Base(path)
	return strings.HasPrefix(base, "explicit") || strings.HasPrefix(base, "link")
}

// TestExplicitFileReloadHook covers the reader that DecorateCoreOptionsFX hands to golusoris core/config: the
// first load gets the checked bytes, a later load (the file watch or SIGHUP reload) reads the file again under
// the same checks, and a named pipe in its place is refused within the deadline instead of blocking the watcher.
func TestExplicitFileReloadHook(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	defaultFile := filepath.Join(dir, "default.yaml")
	writeFixtureFile(t, defaultFile, defaultFixtureYAML)
	explicitFile := filepath.Join(dir, "explicit.yaml")
	writeFixtureFile(t, explicitFile, explicitEnforceYAML)
	t.Setenv(config.ConfigFileEnv, explicitFile)
	decorated, err := config.DecorateCoreOptionsFX(config.CoreDecorateParams{
		Options:  gconfig.Options{EnvPrefix: testEnvPrefix, Delimiter: "."},
		Override: &config.CoreOptionsOverride{Files: []string{defaultFile}, StatTimeout: 40 * time.Millisecond},
	})
	if err != nil {
		t.Fatalf("DecorateCoreOptionsFX: %v", err)
	}
	if decorated.ReadFile == nil {
		t.Fatal("DecorateCoreOptionsFX set no ReadFile hook: core/config would read the explicit file again")
	}
	if !slices.Contains(decorated.RequiredFiles, explicitFile) {
		t.Fatalf("RequiredFiles = %v, want it to hold %q", decorated.RequiredFiles, explicitFile)
	}
	writeFixtureFile(t, explicitFile, explicitPaddedYAML)
	assertHookRead(t, decorated.ReadFile, filepath.Base(explicitFile), explicitEnforceYAML)
	assertHookRead(t, decorated.ReadFile, explicitFile, explicitPaddedYAML)
	assertHookRead(t, decorated.ReadFile, defaultFile, defaultFixtureYAML)
	assertReloadRefusals(t, decorated.ReadFile, dir, explicitFile)
}

// assertReloadRefusals removes the explicit file and then puts a named pipe in its place: the hook reports the
// missing file as os.ErrNotExist and refuses the pipe as non-regular well inside the deadline.
func assertReloadRefusals(t *testing.T, read func(string) ([]byte, error), dir, explicitFile string) {
	t.Helper()
	if err := os.Remove(explicitFile); err != nil {
		t.Fatalf("remove %s: %v", explicitFile, err)
	}
	if _, err := read(filepath.Base(explicitFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("reload of a removed file: err = %v, want errors.Is(_, os.ErrNotExist)", err)
	} else if !strings.Contains(err.Error(), config.ConfigFileEnv) {
		t.Fatalf("reload of explicit file: err = %v, want mention of %s", err, config.ConfigFileEnv)
	}
	createNamedPipeOrSkip(t, dir, "explicit.yaml")
	start := time.Now()
	_, err := read(explicitFile)
	if elapsed := time.Since(start); elapsed > 250*time.Millisecond {
		t.Fatalf("reload of a named pipe took %s, want <= 250ms", elapsed)
	}
	if !errors.Is(err, config.ErrConfigFileNotRegular) {
		t.Fatalf("reload of a named pipe: err = %v, want errors.Is(_, %v)", err, config.ErrConfigFileNotRegular)
	}
}

// assertHookRead calls the reader hook once for path and requires it to return want.
func assertHookRead(t *testing.T, read func(string) ([]byte, error), path, want string) {
	t.Helper()
	got, err := read(path)
	if err != nil {
		t.Fatalf("ReadFile(%s): %v", path, err)
	}
	if string(got) != want {
		t.Fatalf("ReadFile(%s) = %q, want %q", path, got, want)
	}
}

// TestExplicitFileReloadReadDeadline bounds repeated reloads while one read stalls, then verifies recovery.
func TestExplicitFileReloadReadDeadline(t *testing.T) {
	dir := t.TempDir()
	defaultFile := filepath.Join(dir, "default.yaml")
	writeFixtureFile(t, defaultFile, defaultFixtureYAML)
	explicitFile := filepath.Join(dir, "explicit.yaml")
	writeFixtureFile(t, explicitFile, explicitEnforceYAML)
	t.Setenv(config.ConfigFileEnv, explicitFile)
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	t.Cleanup(unblock)
	var reads atomic.Int32
	var stats atomic.Int32
	decorated, err := config.DecorateCoreOptionsFX(config.CoreDecorateParams{
		Options: gconfig.Options{EnvPrefix: testEnvPrefix, Delimiter: "."},
		Override: &config.CoreOptionsOverride{
			Files:       []string{defaultFile},
			StatTimeout: 40 * time.Millisecond,
			StatFunc: func(path string) (os.FileInfo, error) {
				stats.Add(1)
				return os.Stat(path)
			},
			ReadFunc: func(path string) ([]byte, os.FileInfo, error) {
				if reads.Add(1) > 1 {
					<-release // every read after decoration stalls until explicitly released
				}
				return readFixtureWithInfo(path) // #nosec G304 -- test fixture path under t.TempDir
			},
		},
	})
	if err != nil {
		t.Fatalf("DecorateCoreOptionsFX: %v", err)
	}
	if decorated.ReadFile == nil {
		t.Fatal("DecorateCoreOptionsFX set no ReadFile hook: reloads would bypass the checked read")
	}
	assertHookRead(t, decorated.ReadFile, explicitFile, explicitEnforceYAML)
	beforeStats := stats.Load()
	assertStalledReloads(t, decorated.ReadFile, explicitFile)
	if reads.Load() != 2 || stats.Load() != beforeStats+1 {
		t.Fatalf("20 reloads started reads=%d stats=%d, want one read and one stat", reads.Load()-1, stats.Load()-beforeStats)
	}
	writeFixtureFile(t, explicitFile, explicitPaddedYAML)
	unblock()
	assertHookRead(t, decorated.ReadFile, explicitFile, explicitPaddedYAML)
}

// assertStalledReloads checks per-call deadlines and operation/subject/path diagnostics over twenty retries.
func assertStalledReloads(t *testing.T, read func(string) ([]byte, error), explicitFile string) {
	t.Helper()
	for attempt := range 20 {
		start := time.Now()
		done := make(chan error, 1)
		go func() {
			_, err := read(explicitFile)
			done <- err
		}()
		var err error
		select {
		case err = <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("stalled reload read still blocked after 2s, want it bounded by the 40ms timeout")
		}
		if elapsed := time.Since(start); elapsed > 250*time.Millisecond {
			t.Fatalf("reload %d took %s, want <= 40ms deadline + 210ms margin", attempt, elapsed)
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("stalled reload %d: err = %v, want context.DeadlineExceeded", attempt, err)
		}
		op := "stat"
		if attempt == 0 {
			op = "read"
		}
		for _, part := range []string{op, config.ConfigFileEnv, explicitFile} {
			if !strings.Contains(err.Error(), part) {
				t.Errorf("reload %d: error %q missing %q", attempt, err, part)
			}
		}
	}
}
