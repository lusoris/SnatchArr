// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package starthookdeadline

import (
	"errors"
	"fmt"
	"go/ast"
	"go/build/constraint"
	"slices"
	"strings"
)

// maxBuildTags bounds the variant combinations checked for one module (HISS-02).
const maxBuildTags = 8

// maxConstraintNodes bounds the expression walk for one file (HISS-02).
const maxConstraintNodes = 256

// fileBuildExpr reads the leading Go build expression, including legacy +build lines.
func fileBuildExpr(parsed *ast.File) (constraint.Expr, error) {
	var goExpr, legacy constraint.Expr
	for _, group := range parsed.Comments {
		if group.Pos() >= parsed.Package {
			break
		}
		for _, comment := range group.List {
			var err error
			goExpr, legacy, err = addBuildLine(comment.Text, goExpr, legacy)
			if err != nil {
				return nil, fmt.Errorf("read build line: %w", err)
			}
		}
	}
	if goExpr != nil {
		return goExpr, nil
	}
	return legacy, nil
}

// addBuildLine folds one recognized build line into the file's expressions.
func addBuildLine(raw string, goExpr, legacy constraint.Expr) (constraint.Expr, constraint.Expr, error) {
	line := strings.TrimSpace(raw)
	switch {
	case constraint.IsGoBuild(line):
		if goExpr != nil {
			return nil, nil, errors.New("multiple //go:build lines")
		}
		expr, err := constraint.Parse(line)
		if err != nil {
			return nil, nil, fmt.Errorf("parse %q: %w", line, err)
		}
		return expr, legacy, nil
	case constraint.IsPlusBuild(line):
		expr, err := constraint.Parse(line)
		if err != nil {
			return nil, nil, fmt.Errorf("parse %q: %w", line, err)
		}
		if legacy == nil {
			return goExpr, expr, nil
		}
		return goExpr, &constraint.AndExpr{X: legacy, Y: expr}, nil
	default:
		return goExpr, legacy, nil
	}
}

// variantSets enumerates distinct build-consistent file sets, refusing excessive tag space.
func variantSets(files []file) ([][]file, error) {
	tags, err := buildTags(files)
	if err != nil {
		return nil, fmt.Errorf("collect build tags: %w", err)
	}
	seen := map[string]bool{}
	var sets [][]file
	for mask := range 1 << len(tags) {
		enabled := map[string]bool{}
		for bit, tag := range tags {
			enabled[tag] = mask&(1<<bit) != 0
		}
		set, key := matchingFiles(files, enabled)
		if !seen[key] {
			seen[key] = true
			sets = append(sets, set)
		}
	}
	return sets, nil
}

// matchingFiles selects files for one tag assignment and returns its identity key.
func matchingFiles(files []file, enabled map[string]bool) ([]file, string) {
	key := make([]byte, (len(files)+7)/8)
	var selected []file
	for i, f := range files {
		if f.buildExpr != nil && !f.buildExpr.Eval(func(tag string) bool { return enabled[tag] }) {
			continue
		}
		selected = append(selected, f)
		key[i/8] |= 1 << (i % 8)
	}
	return selected, string(key)
}

// buildTags lists the distinct tags in file constraints under the scalar tag bound.
func buildTags(files []file) ([]string, error) {
	seen := map[string]bool{}
	for _, f := range files {
		if f.buildExpr == nil {
			continue
		}
		if err := collectBuildTags(f.buildExpr, seen); err != nil {
			return nil, fmt.Errorf("collect build tags: %w", err)
		}
	}
	if len(seen) > maxBuildTags {
		return nil, fmt.Errorf("build constraints use %d tags; maximum is %d", len(seen), maxBuildTags)
	}
	tags := make([]string, 0, len(seen))
	for tag := range seen {
		tags = append(tags, tag)
	}
	slices.Sort(tags)
	return tags, nil
}

// collectBuildTags walks a constraint expression without recursion or unbounded work.
func collectBuildTags(expr constraint.Expr, tags map[string]bool) error {
	pending := []constraint.Expr{expr}
	for step := 0; len(pending) > 0 && step < maxConstraintNodes; step++ {
		current := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		switch t := current.(type) {
		case *constraint.TagExpr:
			tags[t.Tag] = true
		case *constraint.NotExpr:
			pending = append(pending, t.X)
		case *constraint.AndExpr:
			pending = append(pending, t.X, t.Y)
		case *constraint.OrExpr:
			pending = append(pending, t.X, t.Y)
		}
	}
	if len(pending) != 0 {
		return fmt.Errorf("build constraint exceeds %d nodes", maxConstraintNodes)
	}
	return nil
}
