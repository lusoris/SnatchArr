// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"syscall"
	"testing"

	gconfig "github.com/golusoris/golusoris/core/config"
)

func TestExplicitFileIdentityUsesOpenedFileAfterSymlinkSwitch(t *testing.T) {
	defaultFile, explicitFile := newIdentityFiles(t)
	writeIdentityConfig(t, defaultFile, 41)
	writeIdentityHosts(t, defaultFile, "a-only.example")
	otherFile := filepath.Join(t.TempDir(), "other.yaml")
	writeIdentityConfig(t, otherFile, 42)
	makeIdentitySymlink(t, defaultFile, explicitFile)
	t.Setenv(ConfigFileEnv, explicitFile)
	var swapped bool
	decorated, err := DecorateCoreOptionsFX(CoreDecorateParams{
		Options: gconfig.Options{EnvPrefix: "SNATCHARR_TEST_", Delimiter: ".", Files: []string{defaultFile}, RequiredFiles: []string{defaultFile}},
		Override: &CoreOptionsOverride{
			Files:        []string{defaultFile},
			DisableWatch: true,
			StatFunc:     os.Stat,
			ReadFunc: func(path string) ([]byte, os.FileInfo, error) {
				if !swapped && path == explicitFile {
					swapped = true
					if err := os.Remove(explicitFile); err != nil {
						return nil, nil, err
					}
					if err := os.Symlink(otherFile, explicitFile); err != nil {
						return nil, nil, err
					}
				}
				return defaultReadFile(path)
			},
		},
	})
	if err != nil {
		t.Fatalf("DecorateCoreOptionsFX: %v", err)
	}
	assertIdentityEntries(t, decorated.Files, defaultFile, explicitFile)
	assertIdentityEntries(t, decorated.RequiredFiles, defaultFile, explicitFile)
	compiled := loadIdentityConfig(t, decorated)
	if compiled.Options.Mode != ModeLog || compiled.Options.MaxTunnels != 42 || !slices.Equal(compiled.Options.AllowHosts, []string{"a-only.example"}) {
		t.Fatalf("loaded config = (mode=%q, max_tunnels=%d, allow_hosts=%v), want (log, 42, [a-only.example])",
			compiled.Options.Mode, compiled.Options.MaxTunnels, compiled.Options.AllowHosts)
	}
}

func TestExplicitFileIdentityDropsStableSymlinkAlias(t *testing.T) {
	defaultFile, explicitFile := newIdentityFiles(t)
	writeIdentityConfig(t, defaultFile, 41)
	makeIdentitySymlink(t, defaultFile, explicitFile)
	t.Setenv(ConfigFileEnv, explicitFile)
	decorated, err := DecorateCoreOptionsFX(CoreDecorateParams{
		Options:  gconfig.Options{EnvPrefix: "SNATCHARR_TEST_", Delimiter: ".", Files: []string{defaultFile}, RequiredFiles: []string{defaultFile}},
		Override: &CoreOptionsOverride{Files: []string{defaultFile}, DisableWatch: true, StatFunc: os.Stat, ReadFunc: defaultReadFile},
	})
	if err != nil {
		t.Fatalf("DecorateCoreOptionsFX: %v", err)
	}
	want := []string{explicitFile}
	if !slices.Equal(decorated.Files, want) || !slices.Equal(decorated.RequiredFiles, want) {
		t.Fatalf("Files=%v RequiredFiles=%v, want %v", decorated.Files, decorated.RequiredFiles, want)
	}
	compiled := loadIdentityConfig(t, decorated)
	if compiled.Options.Mode != ModeLog || compiled.Options.MaxTunnels != 41 {
		t.Fatalf("loaded config = (mode=%q, max_tunnels=%d), want (log, 41)", compiled.Options.Mode, compiled.Options.MaxTunnels)
	}
}

func TestReadOpenFileIdentifiesOpenedFileAfterSymlinkSwitch(t *testing.T) {
	t.Parallel()
	fileA, fileB := newIdentityFiles(t)
	writeIdentityConfig(t, fileA, 41)
	writeIdentityConfig(t, fileB, 42)
	link := filepath.Join(t.TempDir(), "link.yaml")
	makeIdentitySymlink(t, fileA, link)
	f := openIdentityFile(t, link)
	if err := os.Remove(link); err != nil {
		t.Fatalf("remove link: %v", err)
	}
	makeIdentitySymlink(t, fileB, link)

	data, info, err := readOpenFile(f)
	if err != nil {
		t.Fatalf("readOpenFile: %v", err)
	}
	want, err := os.ReadFile(fileA)
	if err != nil {
		t.Fatalf("read %s: %v", fileA, err)
	}
	if !slices.Equal(data, want) {
		t.Fatalf("data = %q, want %q", data, want)
	}
	if !os.SameFile(info, statIdentityFile(t, fileA)) {
		t.Fatalf("info does not identify the opened file %s", fileA)
	}
	if os.SameFile(info, statIdentityFile(t, fileB)) {
		t.Fatalf("info identifies the new link target %s", fileB)
	}
}

func TestReadOpenFileRejectsDirectory(t *testing.T) {
	t.Parallel()
	data, info, err := readOpenFile(openIdentityFile(t, t.TempDir()))
	if !errors.Is(err, ErrConfigFileNotRegular) {
		t.Fatalf("readOpenFile: err = %v, want errors.Is(_, %v)", err, ErrConfigFileNotRegular)
	}
	if data != nil || info != nil {
		t.Fatalf("readOpenFile returned (%q, %v) with an error, want nil", data, info)
	}
}

func openIdentityFile(t *testing.T, path string) *os.File {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	t.Cleanup(func() {
		if err := f.Close(); err != nil {
			t.Errorf("close %s: %v", path, err)
		}
	})
	return f
}

func statIdentityFile(t *testing.T, path string) os.FileInfo {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	return info
}

func newIdentityFiles(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	return filepath.Join(dir, "default.yaml"), filepath.Join(dir, "explicit.yaml")
}

func makeIdentitySymlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		if errors.Is(err, os.ErrPermission) || (runtime.GOOS == "windows" && errors.Is(err, syscall.Errno(1314))) {
			t.Skipf("symlink not permitted: %v", err)
		}
		t.Fatalf("create symlink: %v", err)
	}
}

func writeIdentityConfig(t *testing.T, path string, maxTunnels int) {
	t.Helper()
	data := []byte(fmt.Sprintf("metadata_proxy:\n  mode: log\n  max_tunnels: %d\n  listeners:\n    - app: sonarr\n      port: 18081\n", maxTunnels))
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("write config %s: %v", path, err)
	}
}

func writeIdentityHosts(t *testing.T, path, host string) {
	t.Helper()
	data := []byte(fmt.Sprintf("metadata_proxy:\n  mode: enforce\n  max_tunnels: 41\n  listeners:\n    - app: sonarr\n      port: 18081\n  allow_hosts:\n    - %s\n", host))
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("write config %s: %v", path, err)
	}
}

func assertIdentityEntries(t *testing.T, got []string, defaultFile, explicitFile string) {
	t.Helper()
	want := []string{defaultFile, explicitFile}
	if !slices.Equal(got, want) {
		t.Fatalf("file entries = %v, want %v", got, want)
	}
}

func loadIdentityConfig(t *testing.T, options gconfig.Options) *Compiled {
	t.Helper()
	coreCfg, err := gconfig.New(options)
	if err != nil {
		t.Fatalf("gconfig.New: %v", err)
	}
	compiled, err := Load(coreCfg)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return compiled
}
