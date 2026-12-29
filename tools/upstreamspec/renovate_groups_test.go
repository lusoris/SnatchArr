// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// packageDependencies holds the dependency maps of a package.json.
//
//nolint:tagliatelle // package.json is camelCase
type packageDependencies struct {
	DevDependencies map[string]string `json:"devDependencies"`
	Dependencies    map[string]string `json:"dependencies"`
}

// exactVersion matches a dependency specifier that names one version and no range.
var exactVersion = regexp.MustCompile(`^\d+\.\d+\.\d+$`)

// sharedCatalog is the specifier of a package whose version comes from @sveltesentio/versions.
const sharedCatalog = "catalog:sveltesentio"

// sharedSet is the package whose one version decides the web tool versions.
const sharedSet = "@sveltesentio/versions"

// sharedSetVersion returns the version of the shared set under configDependencies in
// web/pnpm-workspace.yaml, the one place pnpm loads the set from; empty when it is not there.
func sharedSetVersion(workspace []byte) (string, error) {
	//nolint:tagliatelle // pnpm-workspace.yaml is camelCase
	var file struct {
		ConfigDependencies map[string]string `yaml:"configDependencies"`
	}
	if err := yaml.Unmarshal(workspace, &file); err != nil {
		return "", fmt.Errorf("decode web/pnpm-workspace.yaml: %w", err)
	}
	return file.ConfigDependencies[sharedSet], nil
}

// selectorMatches reports whether a Renovate name selector takes name; an empty selector takes all.
// It knows a plain name, "/pattern/" and "name/**", and returns an error for every other form.
// Renovate compares names and globs without regard to case.
func selectorMatches(selector []string, name string) (bool, error) {
	const special = `!*?[{(\`
	matched := len(selector) == 0
	for _, entry := range selector {
		pattern, isPattern := strings.CutPrefix(entry, "/")
		pattern, closed := strings.CutSuffix(pattern, "/")
		prefix, isTree := strings.CutSuffix(entry, "**")
		switch {
		case isPattern && closed:
			compiled, err := regexp.Compile(pattern)
			if err != nil {
				return false, fmt.Errorf("selector %q: %w", entry, err)
			}
			matched = matched || compiled.MatchString(name)
		case isTree && !isPattern && strings.HasSuffix(prefix, "/") && !strings.ContainsAny(prefix, special):
			matched = matched || strings.HasPrefix(strings.ToLower(name), strings.ToLower(prefix))
		case strings.ContainsAny(entry, special) || isPattern:
			return false, fmt.Errorf("selector %q has a form this test does not read", entry)
		default:
			matched = matched || strings.EqualFold(entry, name)
		}
	}
	return matched, nil
}

// takesCustomManagers reports whether rule applies to them, whatever form names them. It
// refuses "regex", the name these managers had before Renovate called them custom.regex.
func takesCustomManagers(rule packageRule) (bool, error) {
	if slices.Contains(rule.MatchManagers, "regex") {
		return false, errors.New(`matchManagers names "regex"; want custom.regex`)
	}
	return selectorMatches(rule.MatchManagers, customRegex)
}

// dependency is one update a custom manager proposes: the file it reads, the name it captures there
// and the package it looks up, which differs from the name when the manager has a template for it.
type dependency struct{ file, name, packageName string }

// takenBy reports whether rule applies to d, matchers in rule.unread aside. Every selector must
// match, so one that is read and does not match settles it, whatever form the others have.
func (d dependency) takenBy(rule packageRule) (bool, error) {
	taken, unread := takesCustomManagers(rule)
	if unread == nil && !taken {
		return false, nil
	}
	for _, by := range []struct {
		selector []string
		value    string
	}{{rule.MatchFileNames, d.file}, {rule.MatchDepNames, d.name}, {rule.MatchPackageNames, d.packageName}} {
		matched, err := selectorMatches(by.selector, by.value)
		if err == nil && !matched {
			return false, nil
		}
		unread = cmp.Or(unread, err)
	}
	return unread == nil, unread
}

// updateSettings is what the package rules decide for one dependency.
type updateSettings struct {
	group, commitType string
	// byHand says that the last rule that sets automerge turns it off.
	byHand bool
}

// lastSettings returns the settings the last rules that name them give d. A rule with a matcher this
// test does not read is refused when it sets the group or the commit type. For automerge it counts
// when it turns automerge on and not when it turns it off, so no doubt reads as merged by hand.
func lastSettings(config renovateConfig, d dependency) (updateSettings, error) {
	var last updateSettings
	for _, rule := range config.PackageRules {
		named := rule.GroupName.set || rule.SemanticCommitType.set
		if !named && rule.Automerge == nil {
			continue
		}
		taken, err := d.takenBy(rule)
		if err != nil {
			return updateSettings{}, err
		}
		if !taken {
			continue
		}
		if named && len(rule.unread) != 0 {
			return updateSettings{}, fmt.Errorf("a rule for %s has matchers this test does not read: %q", d.name, rule.unread)
		}
		if rule.GroupName.set {
			last.group = rule.GroupName.text
		}
		if rule.SemanticCommitType.set {
			last.commitType = rule.SemanticCommitType.text
		}
		if rule.Automerge != nil && (*rule.Automerge || len(rule.unread) == 0) {
			last.byHand = !*rule.Automerge
		}
	}
	return last, nil
}

// sharedSetProblems reports why an update of the shared set would not arrive as one release-cutting
// pull request with the Playwright image: no custom manager captures the pin, or the last rule that
// sets the group, the commit type or automerge of the set or the image says something else.
func sharedSetProblems(config renovateConfig, workspace string) []string {
	const file, set = "web/pnpm-workspace.yaml", sharedSet
	pinned, err := sharedSetVersion([]byte(workspace))
	if err != nil {
		return []string{err.Error()}
	}
	read, pins := map[string]reading{}, 0
	for _, manager := range config.CustomManagers {
		if manager.CustomType != "regex" || !slices.Contains(manager.ManagerFilePatterns, file) {
			continue
		}
		matches, readErr := manager.readInto(read, workspace)
		if readErr != nil {
			return []string{readErr.Error()}
		}
		pins += matches
	}
	var problems []string
	if pins > 1 {
		problems = append(problems, fmt.Sprintf("Renovate reads %d pins in %s; want one", pins, file))
	}
	if got := read[set]; got.datasource != "npm" || got.repository != set || !exactVersion.MatchString(pinned) || got.branch != pinned {
		problems = append(problems, fmt.Sprintf("Renovate reads %+v for %s in %s; want that package from npm and the exact version under configDependencies, now %q", got, set, file, pinned))
	}
	problems = append(problems, sharedGroupProblems(config, file)...)
	// Renovate runs no "pnpm install" for a pin its npm manager does not read. "pnpm dedupe" runs
	// for every pnpm branch and is what writes the new set into web/pnpm-lock.yaml.
	if !slices.Contains(config.PostUpdateOptions, "pnpmDedupe") {
		problems = append(problems, fmt.Sprintf("postUpdateOptions lacks pnpmDedupe; an update of %s leaves the lockfile behind", set))
	}
	return problems
}

// sharedGroupProblems reports what keeps the set and the Playwright image out of one "web versions"
// pull request that a person merges and that cuts a release.
func sharedGroupProblems(config renovateConfig, workspaceFile string) []string {
	var problems []string
	for _, d := range []dependency{
		{"web/e2e/visual-image.env", "mcr.microsoft.com/playwright", "mcr.microsoft.com/playwright"},
		{workspaceFile, sharedSet, sharedSet},
	} {
		last, err := lastSettings(config, d)
		if err != nil {
			return []string{err.Error()}
		}
		if last.group != "web versions" {
			problems = append(problems, fmt.Sprintf("%s is in group %q; want \"web versions\"", d.name, last.group))
		}
		// The set and the image share one commit, so both say fix and no rule decides which one wins.
		if last.commitType != "fix" {
			problems = append(problems, fmt.Sprintf("an update of %s is a %q commit; want \"fix\", which cuts a release", d.name, last.commitType))
		}
		if !last.byHand {
			problems = append(problems, fmt.Sprintf("the last rule that sets automerge for %s does not turn it off", d.name))
		}
	}
	return problems
}

// sharedSetCase replaces old in renovate.json and names the number of problems that must follow.
type sharedSetCase struct {
	old, replacement string
	want             int
}

// sharedSetCases changes the settings the "web versions" group and its pin stand on.
func sharedSetCases() map[string]sharedSetCase {
	return map[string]sharedSetCase{
		"the committed configuration": {"", "", 0},
		"planted pattern":             {"(?<depName>@sveltesentio/versions)", "(?<depName>@sveltesentio/version)", 1},
		"planted lookup of another package": {`(?<depName>@sveltesentio/versions)': (?<currentValue>\\d+\\.\\d+\\.\\d+)\\n"
      ],`, `(?<depName>@sveltesentio/versions)': (?<currentValue>\\d+\\.\\d+\\.\\d+)\\n"
      ],
      "packageNameTemplate": "typescript",`, 1},
		"planted group": {`"web versions"`, `"npm non-major"`, 2},
		"planted image outside the group": {`        "@sveltesentio/versions",
        "mcr.microsoft.com/playwright"
`, `        "@sveltesentio/versions"
`, 2},
		"planted commit type":   {`"semanticCommitType": "fix"`, `"semanticCommitType": "chore"`, 2},
		"planted lockfile step": {`"pnpmDedupe"`, `"npmDedupe"`, 1},
		"planted package name that shuts the group out": {`"groupName": "web versions"`, `"groupName": "web versions",
      "matchPackageNames": ["unrelated-package"]`, 4},
		"planted matcher this test does not read": {`"groupName": "web versions"`, `"groupName": "web versions",
      "matchDatasources": ["docker"]`, 1},
		"planted tree that starts with a slash": {`"groupName": "web versions"`, `"groupName": "web versions",
      "matchPackageNames": ["/@sveltesentio/**"]`, 1},
		"planted alternatives in brackets": {`"groupName": "web versions"`, `"groupName": "web versions",
      "matchPackageNames": ["@(unrelated|package)"]`, 1},
		"planted selector of an unknown form": {`"groupName": "web versions"`, `"groupName": "web versions",
      "matchPackageNames": ["!unrelated-package"]`, 1},
	}
}

// laterGroupCases adds a rule behind the "web versions" one; Renovate lets the last match win.
func laterGroupCases() map[string]sharedSetCase {
	return map[string]sharedSetCase{
		"planted later group": {`"groupName": "web versions"
    },`, `"groupName": "web versions"
    },
    {"matchManagers": ["custom.regex"], "groupName": "upstream specs"},`, 2},
		"planted later group by package pattern": {`"groupName": "web versions"
    },`, `"groupName": "web versions"
    },
    {"matchPackageNames": ["/^@sveltesentio/"], "groupName": "sveltesentio"},`, 1},
		"planted later rule that takes the group back": {`"groupName": "web versions"
    },`, `"groupName": "web versions"
    },
    {"matchDepNames": ["@sveltesentio/versions"], "groupName": null},`, 1},
		"planted later group by package tree in another case": {`"groupName": "web versions"
    },`, `"groupName": "web versions"
    },
    {"matchPackageNames": ["@SvelteSentio/**"], "groupName": "sveltesentio"},`, 1},
		"planted later group by file tree": {`"groupName": "web versions"
    },`, `"groupName": "web versions"
    },
    {"matchFileNames": ["web/**"], "groupName": "web"},`, 2},
		"planted later group by manager pattern": {`"groupName": "web versions"
    },`, `"groupName": "web versions"
    },
    {"matchManagers": ["/^custom\\./"], "groupName": "upstream specs"},`, 2},
		"planted later group for another manager": {`"groupName": "web versions"
    },`, `"groupName": "web versions"
    },
    {"matchManagers": ["npm", "/^docker/"], "groupName": "upstream specs"},`, 0},
		"planted later group for another manager with an unread selector": {`"groupName": "web versions"
    },`, `"groupName": "web versions"
    },
    {"matchManagers": ["npm"], "matchPackageNames": ["!unrelated-package"], "groupName": "npm"},`, 0},
		"planted later group for another package with an unread file": {`"groupName": "web versions"
    },`, `"groupName": "web versions"
    },
    {"matchDepNames": ["unrelated-package"], "matchFileNames": ["*.json"], "groupName": "npm"},`, 0},
		"planted later group for the set with an unread file": {`"groupName": "web versions"
    },`, `"groupName": "web versions"
    },
    {"matchDepNames": ["@sveltesentio/versions"], "matchFileNames": ["*.yaml"], "groupName": "web"},`, 1},
		"planted later group by the old manager name": {`"groupName": "web versions"
    },`, `"groupName": "web versions"
    },
    {"matchManagers": ["regex"], "groupName": "upstream specs"},`, 1},
	}
}

// laterAutomergeCases adds a rule about automerge behind the "web versions" one.
func laterAutomergeCases() map[string]sharedSetCase {
	const last = `"groupName": "web versions"
    },`
	return map[string]sharedSetCase{
		"planted later automerge": {last, last + `
    {"matchManagers": ["custom.regex"], "automerge": true},`, 2},
		"planted later automerge by manager pattern": {last, last + `
    {"matchManagers": ["/^custom\\./"], "automerge": true},`, 2},
		"planted later automerge of the set alone": {last, last + `
    {"matchPackageNames": ["@sveltesentio/**"], "automerge": true},`, 1},
		"planted later automerge of some update types": {last, last + `
    {"matchUpdateTypes": ["patch"], "automerge": true},`, 2},
		"planted automerge turned off for some update types only": {last, last + `
    {"automerge": true}, {"matchUpdateTypes": ["major"], "automerge": false},`, 2},
		"planted later automerge for another manager": {last, last + `
    {"matchManagers": ["npm"], "automerge": true},`, 0},
	}
}

// TestRenovateMovesTheSharedSet checks the committed configuration and refuses one that does not
// capture the pin, groups the set elsewhere, merges it unread, gives its update no release or leaves the lockfile behind.
func TestRenovateMovesTheSharedSet(t *testing.T) {
	t.Parallel()
	text, _, _ := committed(t)
	workspace, err := os.ReadFile("../../web/pnpm-workspace.yaml")
	if err != nil {
		t.Fatalf("read web/pnpm-workspace.yaml: %v", err)
	}
	cases := sharedSetCases()
	maps.Copy(cases, laterGroupCases())
	maps.Copy(cases, laterAutomergeCases())
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			planted := strings.ReplaceAll(string(text), tc.old, tc.replacement)
			if tc.old == "" {
				planted = string(text)
			} else if planted == string(text) {
				t.Fatalf("renovate.json has no %s to change", tc.old)
			}
			var config renovateConfig
			if err := json.Unmarshal([]byte(planted), &config); err != nil {
				t.Fatalf("decode renovate.json: %v", err)
			}
			if got := sharedSetProblems(config, string(workspace)); len(got) != tc.want {
				t.Fatalf("problems = %q; want %d", got, tc.want)
			}
		})
	}
}

// TestSharedSetPinIsReadFromConfigDependencies refuses a workspace whose config dependency is a range
// while another list of the same file names the set with an exact version.
func TestSharedSetPinIsReadFromConfigDependencies(t *testing.T) {
	t.Parallel()
	text, _, _ := committed(t)
	var config renovateConfig
	if err := json.Unmarshal(text, &config); err != nil {
		t.Fatalf("decode renovate.json: %v", err)
	}
	const pin = "configDependencies:\n  '@sveltesentio/versions': 0.1.1\n"
	const ranged = "configDependencies:\n  '@sveltesentio/versions': ^0.1.1\ncatalog:\n  '@sveltesentio/versions': 0.1.1\n"
	const twice = pin + "catalog:\n  '@sveltesentio/versions': 0.1.1\n"
	for workspace, want := range map[string]int{pin: 0, ranged: 1, twice: 1, "configDependencies: [": 1} {
		if got := sharedSetProblems(config, workspace); len(got) != want {
			t.Errorf("sharedSetProblems(%q) = %q; want %d", workspace, got, want)
		}
	}
}

// playwrightPinProblems reports why lock file maintenance could move @playwright/test alone:
// tools/e2e/web_visual.sh refuses a lock version that differs from the Playwright image, and a
// lock refresh moves any version a range allows without touching web/e2e/visual-image.env. An
// exact specifier, or the shared catalog while web/pnpm-workspace.yaml pins its package to one
// version, leaves the move to the "web versions" group, which updates both.
func playwrightPinProblems(packageJSON, workspace []byte) ([]string, error) {
	var pkg packageDependencies
	if err := json.Unmarshal(packageJSON, &pkg); err != nil {
		return nil, fmt.Errorf("decode web/package.json: %w", err)
	}
	spec, ok := pkg.DevDependencies["@playwright/test"]
	if !ok {
		spec, ok = pkg.Dependencies["@playwright/test"]
	}
	if !ok {
		return []string{"@playwright/test is missing from web/package.json"}, nil
	}
	if spec == sharedCatalog {
		version, err := sharedSetVersion(workspace)
		if err != nil {
			return nil, err
		}
		if !exactVersion.MatchString(version) {
			return []string{"web/pnpm-workspace.yaml does not pin @sveltesentio/versions to one version"}, nil
		}
		return nil, nil
	}
	if !exactVersion.MatchString(spec) {
		return []string{fmt.Sprintf("@playwright/test specifier %q is a range; lock file maintenance can move it without the image", spec)}, nil
	}
	return nil, nil
}

// TestPlaywrightPinnedForLockFileMaintenance checks that web/package.json pins @playwright/test to one
// version, directly or through the shared set, and that a caret range, a tilde range, a missing entry
// and a shared set without an exact version are reported.
func TestPlaywrightPinnedForLockFileMaintenance(t *testing.T) {
	t.Parallel()
	committedPackage, err := os.ReadFile("../../web/package.json")
	if err != nil {
		t.Fatalf("read web/package.json: %v", err)
	}
	committedWorkspace, err := os.ReadFile("../../web/pnpm-workspace.yaml")
	if err != nil {
		t.Fatalf("read web/pnpm-workspace.yaml: %v", err)
	}
	fromCatalog := []byte(`{"devDependencies":{"@playwright/test":"catalog:sveltesentio"}}`)
	cases := []struct {
		name         string
		packageJSON  []byte
		workspace    []byte
		wantProblems int
	}{
		{name: "the committed web/package.json", packageJSON: committedPackage, workspace: committedWorkspace, wantProblems: 0},
		{name: "exact version", packageJSON: []byte(`{"devDependencies":{"@playwright/test":"1.64.1"}}`), wantProblems: 0},
		{name: "planted shared set range", packageJSON: fromCatalog, workspace: []byte("configDependencies:\n  '@sveltesentio/versions': ^0.1.1\n"), wantProblems: 1},
		{name: "planted range beside an exact catalog entry", packageJSON: fromCatalog, workspace: []byte("configDependencies:\n  '@sveltesentio/versions': ^0.1.1\ncatalog:\n  '@sveltesentio/versions': 0.1.1\n"), wantProblems: 1},
		{name: "planted missing shared set", packageJSON: fromCatalog, wantProblems: 1},
		{name: "planted caret range", packageJSON: []byte(`{"devDependencies":{"@playwright/test":"^1.64.1"}}`), wantProblems: 1},
		{name: "planted tilde range", packageJSON: []byte(`{"devDependencies":{"@playwright/test":"~1.64.1"}}`), wantProblems: 1},
		{name: "planted missing entry", packageJSON: []byte(`{"devDependencies":{}}`), wantProblems: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := playwrightPinProblems(tc.packageJSON, tc.workspace)
			if err != nil {
				t.Fatalf("playwrightPinProblems: %v", err)
			}
			if len(got) != tc.wantProblems {
				t.Fatalf("playwrightPinProblems() = %v (len %d); want %d problem(s)", got, len(got), tc.wantProblems)
			}
		})
	}
}

const (
	engineDependency = "praetor-workflow-engine-pin"
	engineRepository = "https://github.com/tekmora/praetor"
)

// TestEnginePinsMoveTogether checks the local devcontainer manager and grouping.
// Extending Horistes and enabling custom.regex do not prove that Renovate tracks
// ci.yml. tools/ci/engine_pin_check.py checks the ci.yml pin against the devcontainer.
func TestEnginePinsMoveTogether(t *testing.T) {
	t.Parallel()
	raw, _, _ := committed(t)
	var cfg renovateConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(cfg.Extends, "github>plurano/horistes") || !slices.Contains(cfg.EnabledManagers, customRegex) {
		t.Fatal("missing Horistes preset or custom.regex. Enabling both does not prove workflow tracking. " +
			"tools/ci/engine_pin_check.py checks the ci.yml pin against the devcontainer.")
	}
	const path = ".devcontainer/snatcharr/post-create.sh"
	data, err := os.ReadFile("../../" + path)
	if err != nil {
		t.Fatal(err)
	}
	var managers []customManager
	for _, m := range cfg.CustomManagers {
		if m.DepNameTemplate == engineDependency {
			managers = append(managers, m)
		}
	}
	if len(managers) != 1 {
		t.Fatalf("want only the devcontainer manager locally, got %d", len(managers))
	}
	m := managers[0]
	if m.CustomType != "regex" || !slices.Equal(m.ManagerFilePatterns, []string{path}) {
		t.Fatal("the engine manager must read only the devcontainer script")
	}
	read := make(map[string]reading)
	count, err := m.readInto(read, string(data))
	if err != nil {
		t.Fatal(err)
	}
	pin := read[engineDependency]
	if count != 1 || !regexp.MustCompile("^[0-9a-f]{40}$").MatchString(pin.commit) {
		t.Fatalf("%s: got %d engine pins, want one full digest", path, count)
	}
	if pin.branch != "main" || pin.repository != engineRepository || pin.datasource != "git-refs" {
		t.Fatalf("unexpected engine source: %+v", pin)
	}
	for _, file := range []string{path, ".github/workflows/ci.yml"} {
		if problem := engineGroupProblem(cfg, file); problem != "" {
			t.Error(problem)
		}
	}
}

// engineGroupProblem says why an update of the engine pin in file would leave the "Praetor engine"
// group; empty when it stays.
func engineGroupProblem(cfg renovateConfig, file string) string {
	last, err := lastSettings(cfg, dependency{file, engineDependency, engineRepository})
	if err != nil {
		return fmt.Sprintf("%s: %v", file, err)
	}
	if last.group != "Praetor engine" {
		return fmt.Sprintf("%s: engine group = %q, want Praetor engine", file, last.group)
	}
	return ""
}

// TestLaterRuleMovesTheEngineGroup adds a rule behind the committed ones: one that selects the engine
// takes it out of its group, and one for another package leaves it there.
func TestLaterRuleMovesTheEngineGroup(t *testing.T) {
	t.Parallel()
	raw, _, _ := committed(t)
	for rule, moves := range map[string]bool{
		`{"matchPackageNames": ["unrelated-package"], "groupName": null}`:                      false,
		`{"matchDepNames": ["unrelated-package"], "groupName": null}`:                          false,
		`{"matchPackageNames": ["https://github.com/tekmora/praetor"], "groupName": null}`:     true,
		`{"matchDepNames": ["praetor-workflow-engine-pin"], "groupName": null}`:                true,
		`{"matchManagers": ["custom.regex"], "groupName": "upstream specs"}`:                   true,
		`{"matchManagers": ["custom.regex"], "matchDatasources": ["npm"], "groupName": "npm"}`: true,
	} {
		config := decoded(t, raw)
		var later packageRule
		if err := json.Unmarshal([]byte(rule), &later); err != nil {
			t.Fatalf("decode %s: %v", rule, err)
		}
		config.PackageRules = append(config.PackageRules, later)
		if got := engineGroupProblem(*config, ".github/workflows/ci.yml"); (got != "") != moves {
			t.Errorf("rule %s: problem = %q; want one: %t", rule, got, moves)
		}
	}
}
