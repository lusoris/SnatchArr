// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package starthookdeadline

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestScanFixtures replays one fixture module per case: the red ones each hold one start hook
// whose context reaches a fixed deadline, the green ones hold near misses (a method of the same
// name on a type that does not implement the receiver's interface among them).
func TestScanFixtures(t *testing.T) {
	t.Parallel()
	cases := []struct {
		dir  string
		want string // substring of the only finding; "" = no finding
	}{
		{"helper", "app.go:21: fx start hook passes its start context to example.com/m.check (argument 1)"},
		{"helper-alias", "app.go:22: fx start hook passes its start context to example.com/m.check (argument 1)"},
		{"two-level", "app.go:25: fx start hook passes its start context to example.com/m.svc.boot (argument 2)"},
		{"cross-package", "app.go:16: fx start hook passes its start context to example.com/m/sub.Check (argument 1)"},
		{"method-value", "app.go:23: fx start hook s.start wraps its start context in a fixed deadline"},
		{"inline", "app.go:15: fx start hook wraps its start context in a fixed deadline"},
		{"interface-dispatch", "app.go:32: fx start hook passes its start context to example.com/m.boot (argument 1)"},
		{"field-receiver", "app.go:27: fx start hook passes its start context to example.com/m.server.start (argument 1)"},
		{"clean", ""},
		{"same-name-other-type", ""},
	}
	for _, tc := range cases {
		t.Run(tc.dir, func(t *testing.T) {
			t.Parallel()
			got, err := Scan(writeModule(t, fixtures[tc.dir]))
			if err != nil {
				t.Fatalf("Scan() err = %v", err)
			}
			if tc.want == "" {
				if len(got) != 0 {
					t.Fatalf("Scan() = %v, want no finding", got)
				}
				return
			}
			if len(got) != 1 || !strings.Contains(got[0].String(), tc.want) {
				t.Fatalf("Scan() = %v, want one finding containing %q", got, tc.want)
			}
		})
	}
}

// TestScanRefusesBadRoot covers the negative inputs: no go.mod, a go.mod without a module
// line, and a file that does not parse.
func TestScanRefusesBadRoot(t *testing.T) {
	t.Parallel()
	empty := t.TempDir()
	noModule := t.TempDir()
	writeFile(t, filepath.Join(noModule, "go.mod"), "go 1.27\n")
	broken := t.TempDir()
	writeFile(t, filepath.Join(broken, "go.mod"), "module example.com/b\n")
	writeFile(t, filepath.Join(broken, "b.go"), "package b\nfunc {\n")
	for name, root := range map[string]string{"no go.mod": empty, "no module line": noModule, "parse error": broken} {
		if _, err := Scan(root); err == nil {
			t.Errorf("%s: Scan() err = nil, want an error", name)
		}
	}
}

// TestRepository runs the check on this repository: no start hook may reach a fixed deadline.
func TestRepository(t *testing.T) {
	t.Parallel()
	got, err := Scan(filepath.Join("..", ".."))
	if err != nil {
		t.Fatalf("Scan(repository) err = %v", err)
	}
	for _, f := range got {
		t.Errorf("%s", f)
	}
}

// writeModule writes one fixture module into a fresh temp dir and returns its root.
func writeModule(t *testing.T, files map[string]string) string {
	t.Helper()
	if len(files) == 0 {
		t.Fatal("unknown fixture")
	}
	root := t.TempDir()
	for name, body := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatalf("mkdir %s: %v", path, err)
		}
		writeFile(t, path, body)
	}
	return root
}

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}
