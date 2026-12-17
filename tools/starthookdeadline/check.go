// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

// Package starthookdeadline finds fx start hooks whose start context reaches a fixed deadline
// through a function the hook calls. fx bounds start with the app's start deadline and passes it
// to every start hook; a shorter fixed deadline on that context fails start on a loaded host
// while the start deadline still has time left (issue 1499). The Semgrep rule
// fx-start-hook-fixed-timeout (.semgrep.yml) sees a deadline written inside the hook only.
//
// The module is loaded with golang.org/x/tools/go/packages, once per GOOS/GOARCH target the
// repository builds for (repositoryTargets) and once per custom build tag, on the first target;
// the go command alone decides which files each load selects, from file names, //go:build lines
// and go.mod. Every dependency is loaded with its types (from export data), so fx and context calls
// resolve by object identity, whatever the import form. golang.org/x/tools/go/ssa gives the data flow:
// its phi nodes join the branches and loops of the source. The variables holding a start context
// are followed through assignments, closures, and the context results of WithCancel,
// WithCancelCause, WithValue, errgroup.WithContext and signal.NotifyContext. A call resolves to
// its function, its method through the receiver's type (a promoted one through the embedded
// field), or for an interface method to that method on every module type that implements the
// interface. Not followed: contexts stored in struct fields, maps or channels, calls through
// function values other than literals, and functions outside the module.
//
// The load needs the go command and every module of the build graph in the module cache (or a
// reachable proxy, as the caller's environment allows); a module it cannot get fails the scan.
package starthookdeadline

import (
	"cmp"
	"context"
	"fmt"
	"go/token"
	"path/filepath"
	"slices"
	"strconv"
)

const (
	contextPath  = "context"
	errgroupPath = "golang.org/x/sync/errgroup"
	fxPath       = "go.uber.org/fx"
	signalPath   = "os/signal"
)

// Finding is one start hook whose context reaches a fixed deadline.
type Finding struct {
	Pos     string
	Message string

	file      string
	line, col int
}

func (f Finding) String() string { return f.Pos + ": " + f.Message }

// scanResult carries the outcome of the scan goroutine.
type scanResult struct {
	findings []Finding
	err      error
}

// Scan reports every start hook under root (a module root holding go.mod) whose start context
// reaches a fixed deadline, sorted by file, line and column. It returns ctx's error when ctx ends
// first, also when the result is ready at the same time, and while a load is pending.
func Scan(ctx context.Context, root string) ([]Finding, error) {
	return scanTargets(ctx, root, repositoryTargets)
}

// scanTargets is Scan for an explicit list of targets; the custom-tag loads use the first one.
func scanTargets(ctx context.Context, root string, targets []target) ([]Finding, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("scan %s: %w", root, err)
	}
	done := make(chan scanResult, 1)
	go func() {
		findings, err := scan(ctx, root, targets)
		done <- scanResult{findings: findings, err: err}
	}()
	return awaitScan(ctx, root, done)
}

// awaitScan waits for the scan result or the end of ctx. When both are ready the end of ctx wins:
// a result produced after ctx ended is not trusted.
func awaitScan(ctx context.Context, root string, done <-chan scanResult) ([]Finding, error) {
	select {
	case res := <-done:
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("scan %s: %w", root, err)
		}
		return res.findings, res.err
	case <-ctx.Done():
		return nil, fmt.Errorf("scan %s: %w", root, ctx.Err())
	}
}

// scan loads the module once per target and once per custom build tag, and collects the findings.
func scan(ctx context.Context, root string, targets []target) ([]Finding, error) {
	if len(targets) == 0 {
		return nil, fmt.Errorf("scan %s: no targets", root)
	}
	var out []Finding
	loads := slices.Clone(targets)
	for i := 0; i < len(loads) && i < len(targets)+maxTags; i++ {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("scan %s: %w", root, err)
		}
		found, tags, err := scanTarget(ctx, root, loads[i])
		if err != nil {
			return nil, fmt.Errorf("scan %s for %s/%s %v: %w", root, loads[i].goos, loads[i].goarch, loads[i].tags, err)
		}
		out = append(out, found...)
		if i == 0 {
			if len(tags) > maxTags {
				return nil, fmt.Errorf("build constraints use %d custom tags; maximum is %d", len(tags), maxTags)
			}
			for _, tag := range tags {
				loads = append(loads, target{goos: loads[0].goos, goarch: loads[0].goarch, tags: []string{tag}})
			}
		}
	}
	return dedupe(out), nil
}

// scanTarget loads the module for one target and collects its hook findings; it also returns the
// custom build tags of the files that load left out.
func scanTarget(ctx context.Context, root string, tgt target) ([]Finding, []string, error) {
	prog, tags, err := loadProgram(ctx, root, tgt)
	if err != nil {
		return nil, nil, err
	}
	prog.analyze()
	var out []Finding
	for _, pkg := range prog.pkgs {
		out = append(out, prog.hookFindings(pkg)...)
	}
	return out, tags, nil
}

// dedupe sorts findings by file, line, column and message and drops repeats of all four, which
// the same file produces under several targets.
func dedupe(findings []Finding) []Finding {
	slices.SortStableFunc(findings, func(a, b Finding) int {
		return cmp.Or(cmp.Compare(a.file, b.file), cmp.Compare(a.line, b.line), cmp.Compare(a.col, b.col), cmp.Compare(a.Message, b.Message))
	})
	return slices.CompactFunc(findings, func(a, b Finding) bool {
		return a.file == b.file && a.line == b.line && a.col == b.col && a.Message == b.Message
	})
}

// newFinding places msg at pos as a root-relative file:line.
func newFinding(fset *token.FileSet, root string, pos token.Pos, msg string) Finding {
	p := fset.Position(pos)
	abs, err := filepath.Abs(root)
	if err != nil {
		abs = root
	}
	rel, err := filepath.Rel(abs, p.Filename)
	if err != nil {
		rel = p.Filename
	}
	rel = filepath.ToSlash(rel)
	return Finding{Pos: rel + ":" + strconv.Itoa(p.Line), Message: msg, file: rel, line: p.Line, col: p.Column}
}
