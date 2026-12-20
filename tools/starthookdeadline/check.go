// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

// Package starthookdeadline finds fx start hooks whose start context reaches a fixed deadline
// through a function the hook calls. fx bounds start with the app's start deadline and passes it
// to every start hook; a shorter fixed deadline on that context fails start on a loaded host
// while the start deadline still has time left (issue 1499). The Semgrep rule
// fx-start-hook-fixed-timeout (.semgrep.yml) sees a deadline written inside the hook only.
//
// The module is loaded with golang.org/x/tools/go/packages, on every GOOS/GOARCH target the
// repository builds for (repositoryTargets), once without custom build tags, once per custom tag
// and once with all of them (a tag is found by reading the //go:build lines under the root, so
// also in a directory no other load reaches); the go command alone decides which files each load selects, from file names, //go:build lines
// and go.mod. Every dependency is loaded with its types (from export data), so fx and context calls
// resolve by object identity, whatever the import form. golang.org/x/tools/go/ssa gives the data flow:
// its phi nodes join the branches and loops of the source. The variables holding a start context
// are followed through assignments, closures that something calls or lets escape, local variables
// (a store of another value overwrites them; a closure that is only called directly sees the
// variable as it is at those calls) and the context results of WithCancel, WithCancelCause,
// WithValue, errgroup.WithContext, signal.NotifyContext and of module helpers that return a child
// of their argument. A call resolves to its function, its method through the receiver's type (a
// promoted one through the embedded field, a generic one through its declaration), or for an
// interface method to that method on every module type, instances of generic types included, that
// implements the interface, narrowed to one type when the receiver is converted in the same
// function, or when the receiver is a parameter of the function and the call site that passes the
// context passes a value converted to the interface there (run(Safe{}, ctx)); a hook that is an
// interface method value of a local variable is narrowed to the types assigned to the variable,
// when every assignment is seen. A hook held in a variable is every function assigned to the
// variable. Not followed: contexts stored in struct fields, maps or channels, calls through
// function values other than literals, receivers that arrive through two or more parameters (or
// a parameter, field or result of unknown type) and keep every implementer, interface method
// values of variables whose assignments are not all seen, and functions outside the module.
//
// The load needs the go command and every module of the build graph in the module cache (or a
// reachable proxy, as the caller's environment allows); a module it cannot get fails the scan.
//
// Scan returns when its context ends, and every read that can take a deadline takes the
// context: the go command under go/packages and go tool dist list run with it. The tag walk
// reads regular files only (a named pipe would block with no writer), with os.ReadFile, os.Stat
// and filepath.WalkDir, which take no context: on most systems an ordinary file supports no
// deadline (go doc os.File.SetDeadline). A read that stalls in the kernel, as on a hard-mounted
// network filesystem, therefore keeps the scan's worker goroutine until the read returns, after
// Scan itself has returned; the go command reading the same files stalls the same way.
package starthookdeadline

import (
	"cmp"
	"context"
	"fmt"
	"go/build/constraint"
	"go/token"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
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

// scanTargets is Scan for an explicit list of targets.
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

// scan loads the module once per target and build-tag set, and collects the findings. The tag
// sets are the default one, each custom tag alone and all of them together, on every target: a
// file behind `alpha && beta` needs the last, and a file behind `arm64 && alpha` needs the arm64
// target. Tag sets in between (three tags of five) are not loaded; maxTags bounds the cost.
func scan(ctx context.Context, root string, targets []target) ([]Finding, error) {
	if len(targets) == 0 {
		return nil, fmt.Errorf("scan %s: no targets", root)
	}
	found, err := discoverTags(ctx, root)
	if err != nil {
		return nil, fmt.Errorf("scan %s: %w", root, err)
	}
	if len(found.tags) > maxTags {
		return nil, fmt.Errorf("scan %s: build constraints use %d custom tags; maximum is %d", root, len(found.tags), maxTags)
	}
	loads := loadsFor(targets, found.tags)
	if err := coverageGap(root, found, targets, loads); err != nil {
		return nil, err
	}
	return runLoads(ctx, root, loads)
}

// coverageGap returns an error for a file that some tag set would select on a target, though no
// load for that target (same GOOS and GOARCH) selects it: a clean result would not cover it, so the
// scan reports the limit instead. A load for another target does not make up for it, and a file
// only another platform selects is out of scope, as the targets say.
func coverageGap(root string, found tagScan, targets, loads []target) error {
	for _, fc := range found.files {
		for _, tgt := range targets {
			if !selectableOn(fc.expr, found.platform, tgt) || loadedOn(fc.expr, tgt, loads) {
				continue
			}
			return fmt.Errorf("scan %s: %s is selected on %s/%s by a build tag set the scan does not load (%d loads: the default set, each custom tag alone, all together, per target); simplify its constraint", root, fc.path, tgt.goos, tgt.goarch, len(loads))
		}
	}
	return nil
}

// loadedOn reports whether some load for the platform of tgt selects a file with constraint expr.
func loadedOn(expr constraint.Expr, tgt target, loads []target) bool {
	return slices.ContainsFunc(loads, func(l target) bool {
		return l.goos == tgt.goos && l.goarch == tgt.goarch && expr.Eval(l.satisfies)
	})
}

// maxExprTags bounds the tags of one constraint that selectableOn tries every combination of.
const maxExprTags = 12

// selectableOn reports whether some tag set selects a file with constraint expr on target tgt. A
// constraint with more than maxExprTags tags counts as selectable: it is not worked out.
func selectableOn(expr constraint.Expr, platform map[string]bool, tgt target) bool {
	tags := slices.DeleteFunc(appendTags(nil, expr), func(tag string) bool { return !customTag(platform, tag) })
	slices.Sort(tags)
	tags = slices.Compact(tags)
	if len(tags) > maxExprTags {
		return true
	}
	for mask := range 1 << len(tags) {
		var set []string
		for i, tag := range tags {
			if mask&(1<<i) != 0 {
				set = append(set, tag)
			}
		}
		if expr.Eval(target{goos: tgt.goos, goarch: tgt.goarch, tags: set}.satisfies) {
			return true
		}
	}
	return false
}

// scanWorkers bounds the loads of one scan that run at once (HISS-06).
const scanWorkers = 2

// loadResult is the outcome of one load of a scan.
type loadResult struct {
	found []Finding
	err   error
}

// runLoads scans every load, scanWorkers at a time, and returns the merged findings, or the error
// of the first failed load in list order.
func runLoads(ctx context.Context, root string, loads []target) ([]Finding, error) {
	results := make([]loadResult, len(loads))
	slots := make(chan struct{}, scanWorkers)
	var wg sync.WaitGroup
	for i, load := range loads {
		slots <- struct{}{}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-slots }()
			results[i].found, results[i].err = scanTarget(ctx, root, load)
		}()
	}
	wg.Wait()
	var out []Finding
	for i, res := range results {
		if res.err != nil {
			return nil, fmt.Errorf("scan %s for %s/%s %v: %w", root, loads[i].goos, loads[i].goarch, loads[i].tags, res.err)
		}
		out = append(out, res.found...)
	}
	return dedupe(out), nil
}

// loadsFor lists the loads of a scan: per target the default one, one per tag, and one with all
// the tags when there are two or more.
func loadsFor(targets []target, tags []string) []target {
	var loads []target
	for _, tgt := range targets {
		loads = append(loads, target{goos: tgt.goos, goarch: tgt.goarch})
		for _, tag := range tags {
			loads = append(loads, target{goos: tgt.goos, goarch: tgt.goarch, tags: []string{tag}})
		}
		if len(tags) > 1 {
			loads = append(loads, target{goos: tgt.goos, goarch: tgt.goarch, tags: slices.Clone(tags)})
		}
	}
	return loads
}

// scanTarget loads the module for one target and collects its hook findings. It stops between
// functions and packages when ctx ends.
func scanTarget(ctx context.Context, root string, tgt target) ([]Finding, error) {
	prog, err := loadProgram(ctx, root, tgt)
	if err != nil {
		return nil, err
	}
	if err := prog.analyze(ctx); err != nil {
		return nil, err
	}
	if err := prog.caps.hit; err != nil {
		return nil, err
	}
	var out []Finding
	for _, pkg := range prog.pkgs {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("find hooks: %w", err)
		}
		found, err := prog.hookFindings(pkg)
		if err != nil {
			return nil, err
		}
		out = append(out, found...)
	}
	if err := prog.caps.hit; err != nil {
		return nil, err
	}
	return out, nil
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
