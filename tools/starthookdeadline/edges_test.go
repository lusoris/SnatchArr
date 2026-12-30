// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package starthookdeadline

import (
	"context"
	"errors"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestParsePlatforms covers the platform list: a listing parses, a failed command and an empty
// listing are errors, never an empty set.
func TestParsePlatforms(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		out     string
		err     error
		want    []string
		wantErr string
	}{
		{name: "listing", out: "linux/amd64\nwindows/arm64\n", want: []string{"linux", "amd64", "windows", "arm64"}},
		{name: "command failed", err: errors.New("boom"), wantErr: "go tool dist list: boom"},
		{name: "empty output", out: "", wantErr: "no platforms listed"},
		{name: "no platform line", out: "\n  \nnot a platform\n", wantErr: "no platforms listed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := parsePlatforms([]byte(tc.out), tc.err)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) || got != nil {
					t.Fatalf("parsePlatforms() = %v, %v; want an error containing %q", got, err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("parsePlatforms() err = %v", err)
			}
			for _, name := range tc.want {
				if !got[name] {
					t.Fatalf("parsePlatforms() = %v, missing %q", got, name)
				}
			}
		})
	}
}

// TestScanPlatformListFails runs a scan with no go command on PATH: the tag discovery cannot list
// the platform names, and the scan fails with that, not with a later load error. It sets the
// environment, so it is not parallel; the parallel tests wait until it is done.
func TestScanPlatformListFails(t *testing.T) {
	root := writeModule(t, map[string]string{"app.go": "package app\n\nvar _ = 1\n", "go.mod": reviewMod})
	t.Setenv("PATH", t.TempDir())
	_, err := scanTargets(testContext(t), root, fixtureTargets)
	if err == nil || !strings.Contains(err.Error(), "go tool dist list") {
		t.Fatalf("Scan() err = %v, want one naming go tool dist list", err)
	}
}

// TestDiscoverTagsSkipsNamedPipe puts a named pipe called x.go under the root: reading it would
// block with no writer, so the tag walk must not open it; the regular file beside it is read.
func TestDiscoverTagsSkipsNamedPipe(t *testing.T) {
	t.Parallel()
	root := writeModule(t, map[string]string{
		"app.go": "//go:build alpha\n\npackage app\n\nvar _ = 1\n",
		"go.mod": reviewMod,
	})
	pipe := filepath.Join(root, "x.go")
	ok, err := makeFifo(pipe)
	if !ok {
		t.Skip("named pipes need a unix platform")
	}
	if err != nil {
		t.Fatalf("mkfifo: %v", err)
	}
	t.Cleanup(func() { releasePipe(pipe) })
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	t.Cleanup(cancel)
	type outcome struct {
		found tagScan
		err   error
	}
	done := make(chan outcome, 1)
	go func() {
		found, derr := discoverTags(ctx, root)
		done <- outcome{found: found, err: derr}
	}()
	select {
	case got := <-done:
		if got.err != nil {
			t.Fatalf("discoverTags() err = %v", got.err)
		}
		if len(got.found.tags) != 1 || got.found.tags[0] != "alpha" || len(got.found.files) != 1 {
			t.Fatalf("discoverTags() = %+v, want the alpha tag of app.go only", got.found)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("discoverTags() blocked on the named pipe x.go")
	}
}

// TestScanNamedPipe scans a module that holds a named pipe called _x.go: the go command ignores a
// file with a leading underscore (it blocks on a pipe named x.go itself, measured with go list on
// go1.27.4), the tag walk does not. The scan returns inside its deadline, without an error from
// the pipe, and still reports the hook of the module.
func TestScanNamedPipe(t *testing.T) {
	t.Parallel()
	root := writeModule(t, map[string]string{
		"app.go": reviewHeader + boundedHelper + "\nvar hook = fx.Hook{OnStart: func(ctx context.Context) error { return bounded(ctx) }}\n",
		"go.mod": reviewMod,
	})
	pipe := filepath.Join(root, "_x.go")
	ok, err := makeFifo(pipe)
	if !ok {
		t.Skip("named pipes need a unix platform")
	}
	if err != nil {
		t.Fatalf("mkfifo: %v", err)
	}
	t.Cleanup(func() { releasePipe(pipe) })
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	t.Cleanup(cancel)
	got, err := scanTargets(ctx, root, fixtureTargets[:1])
	if err != nil || len(got) != 1 {
		t.Fatalf("Scan() = %v, %v; want the one finding of app.go and no error", got, err)
	}
}

// releasePipe opens the pipe for reading and writing, which ends any read that waits on it.
func releasePipe(path string) {
	if f, err := os.OpenFile(path, os.O_RDWR, 0); err == nil { // #nosec G304 -- a pipe the test made
		_ = f.Close()
	}
}

// TestCarriesContext covers the helper-parameter types that can hold the start context.
func TestCarriesContext(t *testing.T) {
	t.Parallel()
	named := func(under types.Type) types.Type {
		return types.NewNamed(types.NewTypeName(token.NoPos, nil, "D", nil), under, nil)
	}
	four := []string{"Deadline", "Done", "Err", "Value"}
	cases := []struct {
		name string
		typ  types.Type
		want bool
	}{
		{"unnamed four methods", ifaceOf(four...), true},
		{"named four methods", named(ifaceOf(four...)), true},
		{"unnamed with a fifth method", ifaceOf(append([]string{"Extra"}, four...)...), false},
		{"named with a fifth method", named(ifaceOf(append([]string{"Extra"}, four...)...)), false},
		{"unnamed three methods", ifaceOf(four[:3]...), false},
		{"four other names", ifaceOf("A", "B", "C", "D"), false},
		{"empty interface", ifaceOf(), false},
		{"named struct", named(types.NewStruct(nil, nil)), false},
		{"basic", types.Typ[types.Int], false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := carriesContext(tc.typ); got != tc.want {
				t.Fatalf("carriesContext(%v) = %v, want %v", tc.typ, got, tc.want)
			}
		})
	}
}

// ifaceOf builds a complete interface type with one method of each name.
func ifaceOf(names ...string) *types.Interface {
	sig := types.NewSignatureType(nil, nil, nil, nil, nil, false)
	methods := make([]*types.Func, 0, len(names))
	for _, name := range names {
		methods = append(methods, types.NewFunc(token.NoPos, nil, name, sig))
	}
	iface := types.NewInterfaceType(methods, nil)
	iface.Complete()
	return iface
}
