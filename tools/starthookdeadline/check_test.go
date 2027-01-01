// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package starthookdeadline

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/tools/go/packages"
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
			got, err := scanFixture(t, fixtures[tc.dir])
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
		if _, err := scanTargets(testContext(t), root, fixtureTargets); err == nil {
			t.Errorf("%s: Scan() err = nil, want an error", name)
		}
	}
}

// TestRepository runs the check on this repository: no start hook may reach a fixed deadline. The
// scan type-checks every package of the module for every target from export data, which the go
// command compiles first; with an empty build cache that took 112 s at GOMAXPROCS=4 and 180 s at
// GOMAXPROCS=2 (measured 2026-12-20, CI run 50647549981 timed out at 90 s without -race), so the
// test has its own deadline, repositoryDeadline. The race detector slows it further, so under
// -race it is skipped and the Makefile target tools-test runs it in its own step without -race.
// Scan's concurrency stays under the race detector in the fixture tests: TestScanFixtures,
// TestScanLoader and TestScanReview run scans in parallel subtests, and every scan runs its loads
// through runLoads' worker goroutines.
func TestRepository(t *testing.T) {
	t.Parallel()
	if raceEnabled {
		t.Skip("whole-repository scan exceeds its deadline under -race; make tools-test runs TestRepository in the step without -race (race coverage of Scan: TestScanFixtures, TestScanLoader, TestScanReview)")
	}
	start := time.Now()
	ctx, cancel := context.WithTimeout(t.Context(), repositoryDeadline)
	defer cancel()
	got, err := Scan(ctx, filepath.Join("..", ".."))
	t.Logf("Scan(repository) took %s", time.Since(start))
	if err != nil {
		t.Fatalf("Scan(repository) err = %v", err)
	}
	for _, f := range got {
		t.Errorf("%s", f)
	}
}

// fixtureTargets are the platforms the fixture modules load for: the repository's first target and
// a second one, so that a file written for one platform only is seen.
var fixtureTargets = []target{{goos: "linux", goarch: "amd64"}, {goos: "windows", goarch: "amd64"}}

// scanFixture scans one fixture module for the fixture targets.
func scanFixture(t *testing.T, files map[string]string) ([]Finding, error) {
	t.Helper()
	return scanTargets(testContext(t), writeModule(t, files), fixtureTargets)
}

// writeModule writes one fixture module into a fresh temp dir and returns its root. The module's
// go.mod gets the requirements and go.sum of this repository, so that fx, errgroup and the other
// packages a fixture imports resolve from the module cache.
func writeModule(t *testing.T, files map[string]string) string {
	t.Helper()
	if len(files) == 0 {
		t.Fatal("unknown fixture")
	}
	root := t.TempDir()
	for name, body := range files {
		if name == "go.mod" {
			body = fixtureGoMod(t, body)
		}
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatalf("mkdir %s: %v", path, err)
		}
		writeFile(t, path, body)
	}
	if _, ok := files["go.mod"]; ok {
		sum, err := os.ReadFile(filepath.Join("..", "..", "go.sum"))
		if err != nil {
			t.Fatalf("read go.sum: %v", err)
		}
		writeFile(t, filepath.Join(root, "go.sum"), string(sum))
	}
	return root
}

// fixtureGoMod appends the requirements of this repository's go.mod to a fixture's, and raises
// the fixture's go line to the repository's.
func fixtureGoMod(t *testing.T, fixture string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "go.mod"))
	if err != nil {
		t.Fatalf("read go.mod: %v", err)
	}
	var goLine, rest strings.Builder
	for line := range strings.Lines(string(data)) {
		switch {
		case strings.HasPrefix(line, "module "), strings.HasPrefix(line, "toolchain "):
		case strings.HasPrefix(line, "go "):
			goLine.WriteString(line)
		default:
			rest.WriteString(line)
		}
	}
	var out strings.Builder
	for line := range strings.Lines(fixture) {
		if strings.HasPrefix(line, "go ") {
			line = goLine.String()
		}
		out.WriteString(line)
	}
	return out.String() + "\n" + rest.String()
}

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// testDeadline bounds every scan a test runs.
const testDeadline = 90 * time.Second

// repositoryDeadline bounds the whole-repository scan, about 2.7 times its measured cold-cache
// cost on two cores (see TestRepository).
const repositoryDeadline = 8 * time.Minute

// testContext returns a context that ends with the test or after testDeadline.
func testContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), testDeadline)
	t.Cleanup(cancel)
	return ctx
}

// TestScanResolution replays the resolution cases: names through go/types, start contexts
// followed in source order, the reaching callee named, and findings in line order.
func TestScanResolution(t *testing.T) {
	t.Parallel()
	for _, tc := range resolveCases {
		t.Run(tc.dir, func(t *testing.T) {
			t.Parallel()
			got, err := scanFixture(t, resolveFixtures[tc.dir])
			if err != nil {
				t.Fatalf("Scan() err = %v", err)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("Scan() = %v, want %d findings %q", got, len(tc.want), tc.want)
			}
			for i, w := range tc.want {
				if !strings.Contains(got[i].String(), w) {
					t.Fatalf("finding %d = %q, want it to contain %q", i, got[i], w)
				}
			}
		})
	}
}

// TestScanEndedContext covers a context that has already ended: Scan returns its error.
func TestScanEndedContext(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	root := writeModule(t, fixtures["helper"])
	if _, err := scanTargets(ctx, root, fixtureTargets); !errors.Is(err, context.Canceled) {
		t.Fatalf("Scan(ended context) err = %v, want errors.Is(_, context.Canceled)", err)
	}
}

// TestScanLoader replays the loader, flow and resolution cases: one fixture per accepted review
// thread, each with the findings in line order.
func TestScanLoader(t *testing.T) {
	t.Parallel()
	for _, tc := range loaderCases {
		t.Run(tc.dir, func(t *testing.T) {
			t.Parallel()
			got, err := scanFixture(t, loaderFixtures[tc.dir])
			if err != nil {
				t.Fatalf("Scan() err = %v", err)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("Scan() = %v, want %d findings %q", got, len(tc.want), tc.want)
			}
			for i, w := range tc.want {
				if !strings.Contains(got[i].String(), w) {
					t.Fatalf("finding %d = %q, want it to contain %q", i, got[i], w)
				}
			}
		})
	}
}

// TestScanReview replays the review-round fixtures: findings on the lines marked "// want", an
// error where a case names one.
func TestScanReview(t *testing.T) {
	t.Parallel()
	for name, tc := range reviewFixtures {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			targets := tc.targets
			if len(targets) == 0 {
				targets = fixtureTargets
			}
			got, err := scanTargets(testContext(t), writeModule(t, tc.files), targets)
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("Scan() err = %v, want one containing %q", err, tc.err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Scan() err = %v", err)
			}
			var have []string
			for _, f := range got {
				have = append(have, f.Pos)
			}
			if want := reviewWant(tc.files); !slices.Equal(have, want) {
				t.Fatalf("Scan() = %v, want findings at %v", got, want)
			}
		})
	}
}

// TestModuleRootsLimit covers the file cap: exactly the limit is valid, one more is an error and
// never a prefix of the packages.
func TestModuleRootsLimit(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	pkg := func(name string, files int) *packages.Package {
		p := &packages.Package{PkgPath: "example.com/m/" + name}
		for i := range files {
			p.GoFiles = append(p.GoFiles, filepath.Join(root, name, "f"+strconv.Itoa(i)+".go"))
		}
		return p
	}
	cases := []struct {
		name    string
		loaded  []*packages.Package
		wantErr bool
	}{
		{"under", []*packages.Package{pkg("a", 2), pkg("b", 2)}, false},
		{"exactly", []*packages.Package{pkg("a", 3), pkg("b", 2)}, false},
		{"one over", []*packages.Package{pkg("a", 3), pkg("b", 3)}, true},
		{"excluded dir does not count", []*packages.Package{pkg("a", 3), pkg("web/x", 9), pkg("b", 2)}, false},
	}
	for _, tc := range cases {
		got, err := moduleRoots(root, tc.loaded, 5)
		if tc.wantErr != (err != nil) {
			t.Errorf("%s: moduleRoots() = %d packages, err %v; want error %v", tc.name, len(got), err, tc.wantErr)
		}
		if err != nil && got != nil {
			t.Errorf("%s: moduleRoots() returned %d packages with its error", tc.name, len(got))
		}
	}
}

// TestAnalyzeStopsOnEndedContext covers the cancellation of the analysis of a loaded program.
func TestAnalyzeStopsOnEndedContext(t *testing.T) {
	t.Parallel()
	root := writeModule(t, fixtures["helper"])
	prog, err := loadProgram(testContext(t), root, fixtureTargets[0])
	if err != nil {
		t.Fatalf("loadProgram() err = %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := prog.analyze(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("analyze(ended context) err = %v, want errors.Is(_, context.Canceled)", err)
	}
}

// TestAwaitScanPrefersEndedContext covers a result and a cancellation that are ready together:
// the cancellation wins on every attempt, so select's random choice cannot return the findings.
func TestAwaitScanPrefersEndedContext(t *testing.T) {
	t.Parallel()
	for range 200 {
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan scanResult, 1)
		done <- scanResult{findings: []Finding{{Pos: "a.go:1"}}}
		cancel()
		got, err := awaitScan(ctx, "root", done)
		if !errors.Is(err, context.Canceled) || got != nil {
			t.Fatalf("awaitScan() = %v, %v; want nil and context.Canceled", got, err)
		}
	}
}

// TestAwaitScanEndsWithoutResult covers a scan that never finishes and a context that ends while
// the wait runs: the ended context alone ends the wait, so blocked scan I/O cannot hold Scan past
// the deadline of the caller. The goroutine that runs the scan may still live until its read
// returns.
func TestAwaitScanEndsWithoutResult(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		never := make(chan scanResult)
		ended := make(chan error, 1)
		go func() {
			_, err := awaitScan(ctx, "root", never)
			ended <- err
		}()
		synctest.Wait()
		cancel()
		synctest.Wait()
		select {
		case err := <-ended:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("awaitScan() err = %v, want context.Canceled", err)
			}
		default:
			close(never)
			t.Fatal("awaitScan() still waits after its context ended")
		}
	})
}

// TestDedupe covers the key: a repeat of file, line, column and message is dropped, a second
// column on the same line stays, and the result is sorted.
func TestDedupe(t *testing.T) {
	t.Parallel()
	mk := func(file string, line, col int, msg string) Finding {
		return Finding{Pos: file, Message: msg, file: file, line: line, col: col}
	}
	got := dedupe([]Finding{mk("b.go", 2, 1, "m"), mk("a.go", 3, 9, "m"), mk("a.go", 3, 2, "m"), mk("a.go", 3, 2, "m"), mk("a.go", 3, 2, "n")})
	want := []Finding{mk("a.go", 3, 2, "m"), mk("a.go", 3, 2, "n"), mk("a.go", 3, 9, "m"), mk("b.go", 2, 1, "m")}
	if len(got) != len(want) {
		t.Fatalf("dedupe() = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("dedupe()[%d] = %v, want %v", i, got[i], want[i])
		}
	}
}
