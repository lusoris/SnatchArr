// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package config

import (
	"errors"
	"fmt"
	"io"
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
	writeIdentityConfig(t, defaultFile, "log", 41)
	writeIdentityHosts(t, defaultFile, "a-only.example")
	otherFile := filepath.Join(t.TempDir(), "other.yaml")
	writeIdentityConfig(t, otherFile, "log", 42)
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
				return readOpenedIdentityFile(path)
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
	writeIdentityConfig(t, defaultFile, "log", 41)
	makeIdentitySymlink(t, defaultFile, explicitFile)
	t.Setenv(ConfigFileEnv, explicitFile)
	decorated, err := DecorateCoreOptionsFX(CoreDecorateParams{
		Options:  gconfig.Options{EnvPrefix: "SNATCHARR_TEST_", Delimiter: ".", Files: []string{defaultFile}, RequiredFiles: []string{defaultFile}},
		Override: &CoreOptionsOverride{Files: []string{defaultFile}, DisableWatch: true, StatFunc: os.Stat, ReadFunc: readOpenedIdentityFile},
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

func writeIdentityConfig(t *testing.T, path, mode string, maxTunnels int) {
	t.Helper()
	data := []byte(fmt.Sprintf("metadata_proxy:\n  mode: %s\n  max_tunnels: %d\n  listeners:\n    - app: sonarr\n      port: 18081\n", mode, maxTunnels))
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

func readOpenedIdentityFile(path string) ([]byte, os.FileInfo, error) {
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
