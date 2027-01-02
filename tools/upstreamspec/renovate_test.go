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
	"regexp/syntax"
	"slices"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const (
	// committedManifest is the manifest as the Renovate configuration names it.
	committedManifest = "tools/upstreamspec/specs.yaml"
	customRegex       = "custom.regex"
	// sourceDatasource resolves a branch to its newest commit and dates it; git-refs gives no date,
	// and Renovate holds an update without one for as long as minimumReleaseAge is set.
	sourceDatasource = "github-digest"
	// sourceBranch is the goenvoy branch the source pin follows.
	sourceBranch = "main"
	// readers is the number of custom managers that read the manifest: the one for the source pin.
	readers           = 1
	cnpgDeploymentDoc = "docs/deployment.md"
	cnpgImage         = "ghcr.io/cloudnative-pg/postgresql"
	cnpgUpgradeScript = "tools/e2e/cnpg_pg_upgrade.sh"
	storetestPins     = "api/internal/store/storetest/storetest.go"
)

// renovateConfig is the part of renovate.json that decides whether Renovate keeps the source pin of
// the manifest current and renews transitive dependencies across lock files.
//
//nolint:tagliatelle // renovate.json is camelCase
type renovateConfig struct {
	Extends           []string        `json:"extends"`
	EnabledManagers   []string        `json:"enabledManagers"`
	CustomManagers    []customManager `json:"customManagers"`
	PackageRules      []packageRule   `json:"packageRules"`
	PostUpdateOptions []string        `json:"postUpdateOptions"`
	AllowedVersions   ruleText        `json:"allowedVersions"`
	// Force is what Renovate puts over every package rule.
	Force               json.RawMessage `json:"force"`
	LockFileMaintenance *struct {
		Enabled bool `json:"enabled"`
	} `json:"lockFileMaintenance"`
}

//nolint:tagliatelle // renovate.json is camelCase
type customManager struct {
	CustomType           string   `json:"customType"`
	ManagerFilePatterns  []string `json:"managerFilePatterns"`
	MatchStrings         []string `json:"matchStrings"`
	CurrentValueTemplate string   `json:"currentValueTemplate"`
	DepNameTemplate      string   `json:"depNameTemplate"`
	PackageNameTemplate  string   `json:"packageNameTemplate"`
	DatasourceTemplate   string   `json:"datasourceTemplate"`
	VersioningTemplate   string   `json:"versioningTemplate"`
}

//nolint:tagliatelle // renovate.json is camelCase
type packageRule struct {
	GroupName          ruleText `json:"groupName"`
	MatchManagers      []string `json:"matchManagers"`
	MatchFileNames     []string `json:"matchFileNames"`
	MatchDepNames      []string `json:"matchDepNames"`
	MatchPackageNames  []string `json:"matchPackageNames"`
	MatchCurrentValue  string   `json:"matchCurrentValue"`
	AllowedVersions    ruleText `json:"allowedVersions"`
	Automerge          *bool    `json:"automerge"`
	PinDigests         *bool    `json:"pinDigests"`
	SemanticCommitType ruleText `json:"semanticCommitType"`

	// unread names the matchers of the rule that lastSettings does not judge.
	unread []string
	// indirect says that the rule has "force", which Renovate also puts over every later rule, or
	// "extends", so the settings above are not all it decides.
	indirect bool
}

// UnmarshalJSON reads the settings above and lists every other matcher the rule has, so a matcher
// Renovate adds later is refused too.
func (r *packageRule) UnmarshalJSON(data []byte) error {
	type settings packageRule
	if err := json.Unmarshal(data, (*settings)(r)); err != nil {
		return fmt.Errorf("package rule: %w", err)
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(data, &keys); err != nil {
		return fmt.Errorf("package rule keys: %w", err)
	}
	read := []string{"matchManagers", "matchFileNames", "matchDepNames", "matchPackageNames"}
	for key := range keys {
		if (strings.HasPrefix(key, "match") || strings.HasPrefix(key, "exclude")) && !slices.Contains(read, key) {
			r.unread = append(r.unread, key)
		}
		r.indirect = r.indirect || key == "force" || key == "extends"
	}
	return nil
}

// ruleText is a string setting of a rule. A rule that says null takes an earlier value back, and one
// that does not name the setting keeps it, so set tells the two apart.
type ruleText struct {
	set  bool
	text string
}

// UnmarshalJSON reads the string or null.
func (r *ruleText) UnmarshalJSON(data []byte) error {
	r.set, r.text = true, ""
	if err := json.Unmarshal(data, &r.text); err != nil {
		return fmt.Errorf("rule setting: %w", err)
	}
	return nil
}

// reading is what Renovate takes from the manifest source block, and the datasource it asks about it.
type reading struct{ datasource, repository, branch, commit string }

// wanted returns the reading that keeps the source pin current: github-digest on branch main of the
// upstream repository at its pinned commit.
func wanted(s manifestSource) reading {
	return reading{sourceDatasource, s.Repository, sourceBranch, s.Commit}
}

// renovateProblems returns why Renovate would not keep the source pin current, one line per reason:
// custom managers are off, the manifest is not read by exactly one manager for the source manifest,
// the manager asks another datasource, tracks another branch or compares with a versioning template,
// the patterns do not capture the source pin as the manifest has it, or the update would be merged
// without a person.
func renovateProblems(config renovateConfig, manifest string, source manifestSource) []string {
	var problems []string
	if !slices.Contains(config.EnabledManagers, customRegex) {
		problems = append(problems, "enabledManagers lacks custom.regex, so Renovate runs no custom manager")
	}
	if !config.mergedByHand() {
		problems = append(problems, "the last package rule that sets automerge for custom.regex does not set it to false")
	}
	var reading []customManager
	for _, manager := range config.CustomManagers {
		if slices.Contains(manager.ManagerFilePatterns, committedManifest) {
			reading = append(reading, manager)
		}
	}
	if len(reading) != readers {
		return append(problems, fmt.Sprintf("%d custom manager(s) read %s; want %d for the source manifest",
			len(reading), committedManifest, readers))
	}
	manager := reading[0]
	if settings := manager.settingProblems(); len(settings) > 0 {
		return append(problems, settings...)
	}
	return append(problems, pinProblems(manager, manifest, source)...)
}

// mergedByHand reports whether the last package rule that sets automerge and can apply to an
// update of the custom manager sets it to false. Later rules win in Renovate. The other matchers of
// a rule are not judged here, so a rule that has some counts when it turns automerge on and not
// when it turns it off. A manager selector this test does not read counts as automerge.
func (c renovateConfig) mergedByHand() bool {
	byHand := false
	for _, rule := range c.PackageRules {
		if rule.Automerge == nil {
			continue
		}
		takes, err := takesCustomManagers(rule)
		if err != nil {
			return false
		}
		others := len(rule.MatchFileNames) + len(rule.MatchDepNames) + len(rule.MatchPackageNames) + len(rule.unread)
		if takes && (*rule.Automerge || others == 0) {
			byHand = !*rule.Automerge
		}
	}
	return byHand
}

// settingProblems names each setting of the manager that differs from the one the source pin
// needs.
func (m customManager) settingProblems() []string {
	var problems []string
	if m.CustomType != "regex" {
		problems = append(problems, fmt.Sprintf("the %s manager: customType is %q; want \"regex\"", m.DatasourceTemplate, m.CustomType))
	}
	if m.DatasourceTemplate != sourceDatasource {
		problems = append(problems, fmt.Sprintf("datasourceTemplate is %q; want %q", m.DatasourceTemplate, sourceDatasource))
	}
	if m.CurrentValueTemplate != sourceBranch {
		problems = append(problems, fmt.Sprintf("currentValueTemplate is %q; want %q", m.CurrentValueTemplate, sourceBranch))
	}
	if m.VersioningTemplate != "" {
		problems = append(problems, fmt.Sprintf("the %s manager: versioningTemplate is %q; want \"\"", m.DatasourceTemplate, m.VersioningTemplate))
	}
	return problems
}

// readInto applies matchStrings to the manifest text the way the regex manager does (every match
// of every pattern is one dependency), stores what it captures by dependency name and returns the
// number of matches. A value the pattern does not capture comes from its template, and the package
// name defaults to the dependency name, as in Renovate.
func (m customManager) readInto(read map[string]reading, manifest string) (int, error) {
	matches := 0
	for _, pattern := range m.MatchStrings {
		expression, err := regexp.Compile(pattern)
		if err != nil {
			return 0, fmt.Errorf("matchStrings: %w", err)
		}
		for _, match := range expression.FindAllStringSubmatch(manifest, -1) {
			group := func(name string) string {
				if index := expression.SubexpIndex(name); index >= 0 {
					return match[index]
				}
				return ""
			}
			branch := cmp.Or(group("currentValue"), m.CurrentValueTemplate)
			dep := cmp.Or(group("depName"), m.DepNameTemplate)
			pkg := cmp.Or(group("packageName"), m.PackageNameTemplate, dep)
			read[dep] = reading{
				datasource: m.DatasourceTemplate,
				repository: pkg,
				branch:     branch,
				commit:     group("currentDigest"),
			}
			matches++
		}
	}
	return matches, nil
}

// pinProblems compares what the manager captures from the manifest text with the source pin.
func pinProblems(manager customManager, manifest string, source manifestSource) []string {
	read := map[string]reading{}
	matches, err := manager.readInto(read, manifest)
	if err != nil {
		return []string{err.Error()}
	}
	var problems []string
	if got, want := read[source.Repository], wanted(source); got != want {
		problems = append(problems, fmt.Sprintf("%s: Renovate reads %+v; the manifest pins %+v", source.Repository, got, want))
	}
	if matches != 1 {
		problems = append(problems, fmt.Sprintf("matchStrings match %d time(s); want 1", matches))
	}
	return problems
}

// committed returns the Renovate configuration, the manifest text and its source pin as committed.
func committed(t *testing.T) (config []byte, manifest string, source manifestSource) {
	t.Helper()
	config, err := os.ReadFile("../../renovate.json")
	if err != nil {
		t.Fatalf("read the Renovate configuration: %v", err)
	}
	text, err := os.ReadFile("specs.yaml")
	if err != nil {
		t.Fatalf("read the manifest: %v", err)
	}
	var local localManifest
	if err := yaml.Unmarshal(text, &local); err != nil {
		t.Fatalf("unmarshal specs.yaml: %v", err)
	}
	return config, string(text), local.Source
}

// cnpgTags returns the current-major operand tags that the chart-upgrade documentation and test
// name. The patterns deliberately include the surrounding field, so a nearby image cannot satisfy
// the check.
func cnpgTags(deployment, upgrade string) (string, string, []string) {
	document := regexp.MustCompile(`(?m)^  --set postgres\.cnpg\.imageName=` + regexp.QuoteMeta(cnpgImage) + `:([^\s]+)$`)
	newImage := regexp.MustCompile(`(?m)^NEW_IMAGE=` + regexp.QuoteMeta(cnpgImage) + `:([^@\s]+)@sha256:[a-f0-9]{64}$`)
	documentMatch := document.FindStringSubmatch(deployment)
	upgradeMatch := newImage.FindStringSubmatch(upgrade)
	if len(documentMatch) != 2 || len(upgradeMatch) != 2 {
		return "", "", []string{"the deployment example or NEW_IMAGE is missing"}
	}
	return documentMatch[1], upgradeMatch[1], nil
}

func matchingCNPGTags(t *testing.T, deployment, upgrade []byte) (string, string) {
	t.Helper()
	documentTag, upgradeTag, problems := cnpgTags(string(deployment), string(upgrade))
	if len(problems) > 0 {
		t.Fatalf("read committed CloudNativePG tags: %s", strings.Join(problems, "; "))
	}
	if documentTag != upgradeTag {
		t.Fatalf("committed CloudNativePG tags differ: %s has %s; %s has %s",
			cnpgDeploymentDoc, documentTag, cnpgUpgradeScript, upgradeTag)
	}
	return documentTag, upgradeTag
}

// cnpgManagerProblems verifies that Renovate reads the documented image with the Docker
// datasource and versioning, so it is updated together with the upgrade operand.
func cnpgManagerProblems(config renovateConfig, deployment string) []string {
	var managers []customManager
	for _, manager := range config.CustomManagers {
		if slices.Contains(manager.ManagerFilePatterns, cnpgDeploymentDoc) {
			managers = append(managers, manager)
		}
	}
	if len(managers) != 1 {
		return []string{fmt.Sprintf("%d custom manager(s) read %s; want 1", len(managers), cnpgDeploymentDoc)}
	}
	manager := managers[0]
	for _, pattern := range manager.MatchStrings {
		rx, err := regexp.Compile(pattern)
		if err != nil {
			return []string{fmt.Sprintf("the documentation manager pattern does not compile: %v", err)}
		}
		match := rx.FindStringSubmatch(deployment)
		depName := rx.SubexpIndex("depName")
		currentValue := rx.SubexpIndex("currentValue")
		if len(match) > 0 && depName >= 0 && currentValue >= 0 && match[depName] == cnpgImage {
			if manager.DatasourceTemplate == "docker" && manager.VersioningTemplate == "docker" {
				return nil
			}
			return []string{"the documentation manager does not use Docker datasource and versioning"}
		}
	}
	return []string{"the documentation manager does not capture its CloudNativePG image"}
}

// cnpgRuleProblems verifies that the package rules hold the current-major image on its major in both
// files that name it, the documentation and the upgrade test, so neither moves alone. The major
// comes from upgradeTag, so a move to the next Postgres major needs no edit here.
func cnpgRuleProblems(config renovateConfig, upgradeTag string) []string {
	major, _, found := strings.Cut(upgradeTag, ".")
	if !found || major == "" {
		return []string{fmt.Sprintf("the CloudNativePG tag %q names no major", upgradeTag)}
	}
	guard := `/^` + regexp.QuoteMeta(major) + `\./`
	var loose []string
	for _, file := range []string{cnpgDeploymentDoc, cnpgUpgradeScript} {
		if !(dependency{file, cnpgImage, cnpgImage}).heldOn(config, upgradeTag, guard) {
			loose = append(loose, file)
		}
	}
	if len(loose) == 0 {
		return nil
	}
	return []string{fmt.Sprintf("the package rules do not keep the CloudNativePG image of %s on major %s",
		strings.Join(loose, " and "), major)}
}

// cnpgDeploymentProblems reports a stale documented tag or configuration that leaves it outside
// the same Renovate update and major guard as the upgrade test's current-major image.
func cnpgDeploymentProblems(config renovateConfig, deployment, upgrade string) []string {
	documentTag, upgradeTag, problems := cnpgTags(deployment, upgrade)
	if len(problems) > 0 {
		return problems
	}
	if documentTag != upgradeTag {
		return []string{fmt.Sprintf("%s pins %s; %s NEW_IMAGE pins %s", cnpgDeploymentDoc,
			documentTag, cnpgUpgradeScript, upgradeTag)}
	}
	problems = append(problems, cnpgManagerProblems(config, deployment)...)
	return append(problems, cnpgRuleProblems(config, upgradeTag)...)
}

// digestPinProblems reports Docker custom managers that cannot update a digest while global
// digest pinning applies to their files.
func digestPinProblems(config renovateConfig) []string {
	var problems []string
	for _, manager := range config.CustomManagers {
		capturesDigest := slices.ContainsFunc(manager.MatchStrings, func(pattern string) bool {
			return strings.Contains(pattern, `(?<currentDigest>`)
		})
		if manager.DatasourceTemplate != "docker" || capturesDigest {
			continue
		}
		depNames := managerDependencyNames(manager)
		for _, path := range manager.ManagerFilePatterns {
			if !digestPinningOff(config.PackageRules, path, depNames) {
				problems = append(problems,
					path+" has a Docker custom manager without currentDigest and no pinDigests: false rule")
			}
		}
	}
	return problems
}

// managerDependencyNames returns the dependency names a custom manager assigns to its matches.
func managerDependencyNames(manager customManager) []string {
	if manager.DepNameTemplate != "" {
		return []string{manager.DepNameTemplate}
	}
	var names []string
	for _, pattern := range manager.MatchStrings {
		if name := literalDependencyName(pattern); name != "" {
			names = append(names, name)
		}
	}
	return names
}

// literalDependencyName returns a literal depName capture from a custom-manager match string.
func literalDependencyName(pattern string) string {
	const prefix = `(?<depName>`
	start := strings.Index(pattern, prefix)
	if start < 0 {
		return ""
	}
	remainder := pattern[start+len(prefix):]
	end := strings.IndexByte(remainder, ')')
	if end < 0 {
		return ""
	}
	expression, err := syntax.Parse(remainder[:end], syntax.Perl)
	if err != nil || expression.Op != syntax.OpLiteral {
		return ""
	}
	return string(expression.Rune)
}

// digestPinningOff reports whether the last matching explicit pinDigests value is false.
func digestPinningOff(rules []packageRule, path string, depNames []string) bool {
	var pinDigests *bool
	for index := range rules {
		rule := &rules[index]
		if digestRuleMatches(*rule, path, depNames) && rule.PinDigests != nil {
			pinDigests = rule.PinDigests
		}
	}
	return pinDigests != nil && !*pinDigests
}

// digestRuleMatches reports whether a package rule applies to the manager path and dependency.
func digestRuleMatches(rule packageRule, path string, depNames []string) bool {
	fileMatches := len(rule.MatchFileNames) == 0 || slices.Contains(rule.MatchFileNames, path)
	dependencyMatches := len(rule.MatchDepNames) == 0 || slices.ContainsFunc(depNames, func(name string) bool {
		return slices.Contains(rule.MatchDepNames, name)
	})
	return fileMatches && dependencyMatches
}

type digestPinCase struct {
	name   string
	change func(*renovateConfig)
	path   string
	want   int
}

func removeDeploymentDigestRule(config *renovateConfig) {
	config.PackageRules = slices.DeleteFunc(config.PackageRules, func(rule packageRule) bool {
		return slices.Contains(rule.MatchFileNames, cnpgDeploymentDoc) && rule.PinDigests != nil
	})
}

func enableDeploymentDigestPinning(config *renovateConfig) {
	for index := range config.PackageRules {
		rule := &config.PackageRules[index]
		if slices.Contains(rule.MatchFileNames, cnpgDeploymentDoc) && rule.PinDigests != nil {
			enabled := true
			rule.PinDigests = &enabled
		}
	}
}

// appendDeploymentDigestPinning appends a later matching rule that restores digest pinning.
func appendDeploymentDigestPinning(config *renovateConfig) {
	enabled := true
	config.PackageRules = append(config.PackageRules, packageRule{
		MatchFileNames: []string{cnpgDeploymentDoc},
		MatchDepNames:  []string{cnpgImage},
		PinDigests:     &enabled,
	})
}

// redirectDeploymentDigestRule makes the pinDigests rule target a different dependency.
func redirectDeploymentDigestRule(config *renovateConfig) {
	for index := range config.PackageRules {
		rule := &config.PackageRules[index]
		if slices.Contains(rule.MatchFileNames, cnpgDeploymentDoc) && rule.PinDigests != nil {
			rule.MatchDepNames = []string{"example.invalid/other-image"}
		}
	}
}

func addDigestCapturingManager(config *renovateConfig) {
	config.CustomManagers = append(config.CustomManagers, customManager{
		ManagerFilePatterns: []string{"digest-fixture"},
		MatchStrings:        []string{`(?<currentDigest>sha256:[a-f0-9]{64})`},
		DatasourceTemplate:  "docker",
	})
}

func addNonDockerManager(config *renovateConfig) {
	config.CustomManagers = append(config.CustomManagers, customManager{
		ManagerFilePatterns: []string{"non-docker-fixture"},
		DatasourceTemplate:  "github-releases",
	})
}

func digestPinCases() []digestPinCase {
	return []digestPinCase{
		{name: "the committed renovate.json", path: ""},
		{name: "the pinDigests rule is removed", change: removeDeploymentDigestRule, path: cnpgDeploymentDoc, want: 1},
		{name: "the pinDigests rule enables pinning", change: enableDeploymentDigestPinning, path: cnpgDeploymentDoc, want: 1},
		{name: "a later rule enables pinning", change: appendDeploymentDigestPinning, path: cnpgDeploymentDoc, want: 1},
		{name: "the pinDigests rule targets another dependency", change: redirectDeploymentDigestRule, path: cnpgDeploymentDoc, want: 1},
		{name: "a Docker manager captures currentDigest", change: addDigestCapturingManager, path: "digest-fixture"},
		{name: "a non-Docker manager does not capture currentDigest", change: addNonDockerManager, path: "non-docker-fixture"},
	}
}

func countDigestPinProblems(problems []string, path string) int {
	if path == "" {
		return len(problems)
	}
	count := 0
	for _, problem := range problems {
		if strings.Contains(problem, path) {
			count++
		}
	}
	return count
}

// planted returns text with its one occurrence of old replaced.
func planted(t *testing.T, text, old, replacement string) string {
	t.Helper()
	if count := strings.Count(text, old); count != 1 {
		t.Fatalf("%q occurs %d time(s); a planted defect needs exactly one", old, count)
	}
	return strings.Replace(text, old, replacement, 1)
}

// forSpecs reports whether rule names the custom managers; the planted defects find their rule by it.
func forSpecs(rule packageRule) bool { return slices.Contains(rule.MatchManagers, customRegex) }

// renovateCase is one defect: change plants it in the configuration and in the manager that reads
// the manifest, manifest (when set) replaces the committed manifest text, and want holds a part of
// each problem it must be reported with.
type renovateCase struct {
	name     string
	change   func(config *renovateConfig, manager *customManager)
	manifest string
	want     []string
}

// managerDefects returns the defects of the manager that reads the source pin.
func managerDefects() []renovateCase {
	return []renovateCase{
		{
			name:   "the manager reads another file",
			want:   []string{"0 custom manager(s) read"},
			change: func(_ *renovateConfig, m *customManager) { m.ManagerFilePatterns = []string{"specs.yaml"} },
		},
		{
			name: "no manager for the source manifest",
			want: []string{"0 custom manager(s) read"},
			change: func(config *renovateConfig, _ *customManager) {
				config.CustomManagers = slices.DeleteFunc(config.CustomManagers, func(m customManager) bool {
					return slices.Contains(m.ManagerFilePatterns, committedManifest)
				})
			},
		},
		{
			name:   "a datasource that dates no commit",
			want:   []string{`datasourceTemplate is "git-refs"`},
			change: func(_ *renovateConfig, m *customManager) { m.DatasourceTemplate = "git-refs" },
		},
		{
			name:   "a branch other than main",
			want:   []string{`currentValueTemplate is "develop"`},
			change: func(_ *renovateConfig, m *customManager) { m.CurrentValueTemplate = "develop" },
		},
		{
			name:   "a versioning template",
			want:   []string{`the github-digest manager: versioningTemplate is "loose"`},
			change: func(_ *renovateConfig, m *customManager) { m.VersioningTemplate = "loose" },
		},
		{
			name:   "a manager of another type",
			want:   []string{`the github-digest manager: customType is "jsonata"`},
			change: func(_ *renovateConfig, m *customManager) { m.CustomType = "jsonata" },
		},
		{
			name:   "a pattern that does not compile",
			want:   []string{"matchStrings: "},
			change: func(_ *renovateConfig, m *customManager) { m.MatchStrings = []string{"("} },
		},
	}
}

// configurationDefects returns the defects of the configuration around the manager.
func configurationDefects() []renovateCase {
	return []renovateCase{
		{
			name: "custom managers are off",
			want: []string{"enabledManagers lacks custom.regex"},
			change: func(config *renovateConfig, _ *customManager) {
				config.EnabledManagers = slices.DeleteFunc(config.EnabledManagers, func(name string) bool { return name == customRegex })
			},
		},
		{
			name: "no rule keeps the pins from automerge",
			want: []string{"automerge"},
			change: func(config *renovateConfig, _ *customManager) {
				config.PackageRules = slices.DeleteFunc(config.PackageRules, forSpecs)
			},
		},
		{
			name: "the rule for the pins comes before the general automerge rule",
			want: []string{"automerge"},
			change: func(config *renovateConfig, _ *customManager) {
				index := slices.IndexFunc(config.PackageRules, forSpecs)
				rule := config.PackageRules[index]
				config.PackageRules = slices.Insert(slices.Delete(config.PackageRules, index, index+1), 0, rule)
			},
		},
	}
}

// manifestDefects returns the manifest layouts the pattern of renovate.json must not read as the
// source pin: its fields in another order, and a commit id that is one digit short.
func manifestDefects(t *testing.T, manifest string, source manifestSource) []renovateCase {
	t.Helper()
	inOrder := fmt.Sprintf("  repository: %s\n  commit: %s\n", source.Repository, source.Commit)
	swapped := fmt.Sprintf("  commit: %s\n  repository: %s\n", source.Commit, source.Repository)
	unread := []string{source.Repository + ": Renovate reads", "matchStrings match 0 time(s)"}
	return []renovateCase{
		{
			name:     "the commit before the repository in the source block",
			want:     unread,
			manifest: planted(t, manifest, inOrder, swapped),
		},
		{
			name:     "a commit id of 39 digits in the source block",
			want:     unread,
			manifest: planted(t, manifest, source.Commit, source.Commit[:39]),
		},
	}
}

// decoded returns a fresh copy of the committed configuration.
func decoded(t *testing.T, raw []byte) *renovateConfig {
	t.Helper()
	config := &renovateConfig{}
	if err := json.Unmarshal(raw, config); err != nil {
		t.Fatalf("decode renovate.json: %v", err)
	}
	return config
}

// managerOf returns the one custom manager that reads the manifest.
func managerOf(t *testing.T, config *renovateConfig) *customManager {
	t.Helper()
	reading := 0
	var target *customManager
	for index := range config.CustomManagers {
		manager := &config.CustomManagers[index]
		if slices.Contains(manager.ManagerFilePatterns, committedManifest) {
			reading++
			target = manager
		}
	}
	if reading != readers || target == nil || !slices.ContainsFunc(config.PackageRules, forSpecs) {
		t.Fatalf("renovate.json has %d custom manager(s) for %s and package rules %+v; want %d",
			reading, committedManifest, config.PackageRules, readers)
	}
	return target
}

// TestRenovateKeepsEveryPinCurrent checks the committed renovate.json against the committed
// manifest, and that each defect that would stop the updates, or merge one unseen, is reported.
func TestRenovateKeepsEveryPinCurrent(t *testing.T) {
	t.Parallel()
	raw, manifest, source := committed(t)
	cases := slices.Concat([]renovateCase{{name: "the committed files"}}, configurationDefects(), managerDefects(), manifestDefects(t, manifest, source))
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			config := decoded(t, raw)
			if c.change != nil {
				m := managerOf(t, config)
				c.change(config, m)
			}
			text := manifest
			if c.manifest != "" {
				text = c.manifest
			}
			got := renovateProblems(*config, text, source)
			if len(got) != len(c.want) {
				t.Fatalf("problems = %q; want %d matching %q", got, len(c.want), c.want)
			}
			for i, want := range c.want {
				if !strings.Contains(got[i], want) {
					t.Errorf("problem %d = %q; want it to contain %q", i, got[i], want)
				}
			}
		})
	}
}

// removeDeploymentManager drops cnpgDeploymentDoc from every custom manager's file patterns.
func removeDeploymentManager(config *renovateConfig) {
	for index := range config.CustomManagers {
		config.CustomManagers[index].ManagerFilePatterns = slices.DeleteFunc(
			config.CustomManagers[index].ManagerFilePatterns,
			func(path string) bool { return path == cnpgDeploymentDoc },
		)
	}
}

// TestDeploymentCNPGImageStaysWithUpgradeOperand checks that the deploy example follows the
// current-major operand and that Renovate will update both under the same major constraint.
func TestDeploymentCNPGImageStaysWithUpgradeOperand(t *testing.T) {
	t.Parallel()
	raw, _, _ := committed(t)
	deployment, err := os.ReadFile("../../" + cnpgDeploymentDoc)
	if err != nil {
		t.Fatalf("read %s: %v", cnpgDeploymentDoc, err)
	}
	upgrade, err := os.ReadFile("../e2e/cnpg_pg_upgrade.sh")
	if err != nil {
		t.Fatalf("read %s: %v", cnpgUpgradeScript, err)
	}
	documentTag, upgradeTag := matchingCNPGTags(t, deployment, upgrade)
	upgradeMajor, _, _ := strings.Cut(upgradeTag, ".")
	const staleTag = "0.0-stale-system-trixie"
	unguarded := fmt.Sprintf("do not keep the CloudNativePG image of %s and %s on major %s",
		cnpgDeploymentDoc, cnpgUpgradeScript, upgradeMajor)
	forced := decoded(t, []byte(`{"force": {"allowedVersions": "/./"}}`)).Force
	cases := []struct {
		name, deployment, want string
		change                 func(*renovateConfig)
	}{
		{name: "the committed files"},
		{
			name:       "a stale deployment image",
			deployment: planted(t, string(deployment), documentTag, staleTag),
			want:       fmt.Sprintf("%s pins %s; %s NEW_IMAGE pins %s", cnpgDeploymentDoc, staleTag, cnpgUpgradeScript, upgradeTag),
		},
		{name: "no manager reads the deployment example", change: removeDeploymentManager, want: "0 custom manager(s) read docs/deployment.md; want 1"},
		{name: "the rule guards another major", change: changeRules(cnpgDeploymentDoc, func(rule *packageRule) { rule.MatchCurrentValue = `/^0\./` }), want: unguarded},
		{name: "the rule applies to another manager", change: changeRules(cnpgDeploymentDoc, func(rule *packageRule) { rule.MatchManagers = []string{"gomod"} }), want: unguarded},
		{name: "the rule has a matcher this test does not read", change: changeRules(cnpgDeploymentDoc, func(rule *packageRule) { rule.unread = []string{"matchDatasources"} }), want: unguarded},
		{name: "the rule does not name the upgrade test", change: changeRules(cnpgDeploymentDoc, func(rule *packageRule) { rule.MatchFileNames = []string{cnpgDeploymentDoc} }), want: fmt.Sprintf("image of %s on major %s", cnpgUpgradeScript, upgradeMajor)},
		{name: "a later rule allows every major", change: laterRule(t, `{"matchDepNames": ["`+cnpgImage+`"], "allowedVersions": "/./"}`), want: unguarded},
		{name: "the configuration forces settings over every rule", change: func(config *renovateConfig) { config.Force = forced }, want: unguarded},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			config := decoded(t, raw)
			if tc.change != nil {
				tc.change(config)
			}
			checkProblems(t, cnpgDeploymentProblems(*config, cmp.Or(tc.deployment, string(deployment)), string(upgrade)), tc.want)
		})
	}
}

// pinnedVersions reads the Postgres versions the upgrade tests name: the majors and the image of
// storetest, and the operand images of the chart upgrade script.
func pinnedVersions(storetest, upgrade string) (map[string]string, []string) {
	versions := map[string]string{}
	for _, pin := range []struct{ name, pattern, text string }{
		{"Major", `\tMajor = (\d+)$`, storetest},
		{"Image", `\tImage = "postgres:(\d+-[^@"]+)@`, storetest},
		{"PreviousMajor", `\tPreviousMajor = (\d+)$`, storetest},
		{"PreviousMajorImage", `\tPreviousMajorImage = "postgres:(\d+-[^@"]+)@`, storetest},
		{"NEW_IMAGE", `NEW_IMAGE=` + regexp.QuoteMeta(cnpgImage) + `:(\d+\.[^@]+)@`, upgrade},
		{"OLD_IMAGE", `OLD_IMAGE=` + regexp.QuoteMeta(cnpgImage) + `:(\d+\.[^@]+)@`, upgrade},
	} {
		match := regexp.MustCompile(`(?m)^` + pin.pattern).FindStringSubmatch(pin.text)
		if match == nil {
			return nil, []string{"no pin found for " + pin.name}
		}
		versions[pin.name] = match[1]
	}
	return versions, nil
}

// previousMajorProblems reports an upgrade test that does not start one major below the current one,
// a previous-major pin that the package rules do not keep on that major, or a current storetest image
// that they keep off its own major.
func previousMajorProblems(config renovateConfig, storetest, upgrade string) []string {
	versions, problems := pinnedVersions(storetest, upgrade)
	if len(problems) > 0 {
		return problems
	}
	current, err := strconv.Atoi(versions["Major"])
	if err != nil {
		return []string{fmt.Sprintf("Major: %v", err)}
	}
	previous := strconv.Itoa(current - 1)
	for name, version := range versions {
		want := previous
		if name == "Major" || name == "Image" || name == "NEW_IMAGE" {
			want = versions["Major"]
		}
		if major := version[:len(version)-len(strings.TrimLeft(version, "0123456789"))]; major != want {
			problems = append(problems, fmt.Sprintf("%s is on major %s; want %s", name, major, want))
		}
	}
	if len(problems) > 0 {
		return problems
	}
	image := dependency{storetestPins, "postgres", "postgres"}
	if !image.heldOn(config, versions["PreviousMajorImage"], `/^`+previous+`-/`) {
		problems = append(problems, "the package rules do not keep PreviousMajorImage on major "+previous)
	} else if !image.freeAt(config, versions["Image"]) {
		problems = append(problems, "the package rules may keep Image off major "+versions["Major"])
	}
	operand := dependency{cnpgUpgradeScript, cnpgImage, cnpgImage}
	if !operand.heldOn(config, versions["OLD_IMAGE"], `/^`+previous+`\./`) {
		problems = append(problems, "the package rules do not keep OLD_IMAGE on major "+previous)
	}
	return problems
}

// changeRules returns a case's change: it applies change to every package rule that names file.
func changeRules(file string, change func(*packageRule)) func(*renovateConfig) {
	return func(config *renovateConfig) {
		for index := range config.PackageRules {
			if slices.Contains(config.PackageRules[index].MatchFileNames, file) {
				change(&config.PackageRules[index])
			}
		}
	}
}

// laterRule returns a case's change: it adds the rules that texts describe after all others.
func laterRule(t *testing.T, texts ...string) func(*renovateConfig) {
	t.Helper()
	rules := make([]packageRule, 0, len(texts))
	for _, text := range texts {
		var rule packageRule
		if err := json.Unmarshal([]byte(text), &rule); err != nil {
			t.Fatalf("planted rule: %v", err)
		}
		rules = append(rules, rule)
	}
	return func(config *renovateConfig) { config.PackageRules = append(config.PackageRules, rules...) }
}

// checkProblems fails t unless problems matches want: empty expects no problem,
// and non-empty expects one problem containing want.
func checkProblems(t *testing.T, problems []string, want string) {
	t.Helper()
	if want == "" && len(problems) > 0 {
		t.Fatalf("problems = %q; want no problems", problems)
	}
	if want != "" && (len(problems) != 1 || !strings.Contains(problems[0], want)) {
		t.Fatalf("problems = %q; want one with %q", problems, want)
	}
}

// previousMajorCase is one planted change to renovate.json, or to the chart upgrade test when old is
// set, and the problem it must give; an empty want expects none.
type previousMajorCase struct {
	name, old, replacement string
	change                 func(*renovateConfig)
	want                   string
}

// runPreviousMajorCases gives previousMajorProblems the committed files with the change of each case.
func runPreviousMajorCases(t *testing.T, cases []previousMajorCase) {
	t.Helper()
	raw, _, _ := committed(t)
	texts := map[string]string{}
	for _, path := range []string{storetestPins, cnpgUpgradeScript} {
		text, err := os.ReadFile("../../" + path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		texts[path] = string(text)
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			config, upgrade := decoded(t, raw), texts[cnpgUpgradeScript]
			if tc.change != nil {
				tc.change(config)
			}
			if tc.old != "" {
				upgrade = planted(t, upgrade, tc.old, tc.replacement)
			}
			checkProblems(t, previousMajorProblems(*config, texts[storetestPins], upgrade), tc.want)
		})
	}
}

// TestPreviousMajorPinsStayBehind checks that the upgrade tests start one Postgres major below the
// current one and that Renovate cannot move those pins to another major.
func TestPreviousMajorPinsStayBehind(t *testing.T) {
	t.Parallel()
	otherMajor := func(rule *packageRule) { rule.AllowedVersions.text = `/^0/` }
	otherManager := func(rule *packageRule) { rule.MatchManagers = []string{"gomod"} }
	otherPackage := func(rule *packageRule) { rule.MatchPackageNames = []string{"nothing"} }
	unreadMatcher := func(rule *packageRule) { rule.unread = []string{"matchDatasources"} }
	takes := func(pattern string) func(*packageRule) {
		return func(rule *packageRule) { rule.MatchCurrentValue = pattern }
	}
	everyValue := func(rule *packageRule) { rule.MatchCurrentValue, rule.unread = "", nil }
	runPreviousMajorCases(t, []previousMajorCase{
		{name: "the committed files"},
		{name: "the storetest rule allows another major", change: changeRules(storetestPins, otherMajor), want: "PreviousMajorImage on major"},
		{name: "the storetest rule applies to another manager", change: changeRules(storetestPins, otherManager), want: "PreviousMajorImage on major"},
		{name: "the chart rule applies to another manager", change: changeRules(cnpgUpgradeScript, otherManager), want: "OLD_IMAGE on major"},
		{name: "the chart rule allows another major", change: changeRules(cnpgUpgradeScript, otherMajor), want: "OLD_IMAGE on major"},
		{name: "the storetest rule applies to another package", change: changeRules(storetestPins, otherPackage), want: "PreviousMajorImage on major"},
		{name: "the chart rule applies to another package", change: changeRules(cnpgUpgradeScript, otherPackage), want: "OLD_IMAGE on major"},
		{name: "the storetest rule has an unread matcher", change: changeRules(storetestPins, unreadMatcher), want: "PreviousMajorImage on major"},
		{name: "the chart rule has an unread matcher", change: changeRules(cnpgUpgradeScript, unreadMatcher), want: "OLD_IMAGE on major"},
		{name: "the storetest rule takes every value", change: changeRules(storetestPins, everyValue), want: "Image off major"},
		{name: "the storetest rule takes any value by pattern", change: changeRules(storetestPins, takes(`/./`)), want: "Image off major"},
		{name: "the storetest rule takes both majors", change: changeRules(storetestPins, takes(`/^\d+-/`)), want: "Image off major"},
		{name: "the old chart image is on another major", old: "\nOLD_IMAGE=" + cnpgImage + ":", replacement: "\nOLD_IMAGE=" + cnpgImage + ":9", want: "OLD_IMAGE"},
		{name: "the new chart image is on another major", old: "\nNEW_IMAGE=" + cnpgImage + ":", replacement: "\nNEW_IMAGE=" + cnpgImage + ":9", want: "NEW_IMAGE"},
	})
}

// TestPreviousMajorPinsUnderLaterRules checks that a package rule after the guards or a top-level
// version filter counts: one that releases a pin or holds the current image back is reported, and
// one for something else is not.
func TestPreviousMajorPinsUnderLaterRules(t *testing.T) {
	t.Parallel()
	topAllowed := decoded(t, []byte(`{"allowedVersions": "<19"}`)).AllowedVersions
	runPreviousMajorCases(t, []previousMajorCase{
		{name: "a top-level filter holds the current image back", change: func(config *renovateConfig) { config.AllowedVersions = topAllowed }, want: "Image off major"},
		{name: "a later rule allows every storetest major", change: laterRule(t, `{"matchDepNames": ["postgres"], "allowedVersions": "/./"}`), want: "PreviousMajorImage on major"},
		{name: "a later rule takes the chart guard back", change: laterRule(t, `{"matchDepNames": ["`+cnpgImage+`"], "allowedVersions": null}`), want: "OLD_IMAGE on major"},
		{name: "a later rule with an unread matcher may allow every chart major", change: laterRule(t, `{"matchUpdateTypes": ["major"], "matchDepNames": ["`+cnpgImage+`"], "allowedVersions": "/./"}`), want: "OLD_IMAGE on major"},
		{name: "a later rule with a version range may allow every storetest major", change: laterRule(t, `{"matchDepNames": ["postgres"], "matchCurrentValue": ">=18", "allowedVersions": "/./"}`), want: "PreviousMajorImage on major"},
		{name: "a later rule for another image", change: laterRule(t, `{"matchDepNames": ["redis"], "allowedVersions": "/./"}`)},
		{name: "a later rule for another value", change: laterRule(t, `{"matchCurrentValue": "/^17/", "allowedVersions": "/./"}`)},
		{name: "a later rule that sets no version", change: laterRule(t, `{"matchDepNames": ["postgres"], "automerge": false}`)},
		{name: "a later rule with an unread matcher may hold the current image back", change: laterRule(t, `{"matchUpdateTypes": ["major"], "matchDepNames": ["postgres"], "allowedVersions": "/^18-/"}`), want: "Image off major"},
		{name: "a later rule allows the current image a version range only", change: laterRule(t, `{"matchDepNames": ["postgres"], "matchCurrentValue": "/^19-/", "allowedVersions": "<19"}`), want: "Image off major"},
		{name: "a later rule keeps the current image on its major", change: laterRule(t, `{"matchDepNames": ["postgres"], "matchCurrentValue": "/^19-/", "allowedVersions": "/^19-/"}`)},
		{name: "a later rule forces every chart major", change: laterRule(t, `{"matchDepNames": ["`+cnpgImage+`"], "force": {"allowedVersions": "/./"}}`), want: "OLD_IMAGE on major"},
		{name: "a later rule takes its chart settings from a preset", change: laterRule(t, `{"matchDepNames": ["`+cnpgImage+`"], "extends": ["local>lusoris/SnatchArr"]}`), want: "OLD_IMAGE on major"},
		{name: "a later rule names the chart major and forces another", change: laterRule(t, `{"matchDepNames": ["`+cnpgImage+`"], "allowedVersions": "/^18\\./", "force": {"allowedVersions": "/./"}}`), want: "OLD_IMAGE on major"},
		{name: "a last rule settles what an unread matcher left open", change: laterRule(t,
			`{"matchUpdateTypes": ["major"], "matchDepNames": ["`+cnpgImage+`"], "allowedVersions": "/./"}`,
			`{"matchDepNames": ["`+cnpgImage+`"], "allowedVersions": "/^18\\./"}`,
		)},
		{name: "a later rule forces a setting of another image", change: laterRule(t, `{"matchDepNames": ["redis"], "force": {"allowedVersions": "/./"}}`)},
	})
}

// TestDockerManagersWithoutDigestTurnPinningOff checks that version-only Docker managers opt out
// of global digest pinning, while managers that capture digests and other datasources need no rule.
func TestDockerManagersWithoutDigestTurnPinningOff(t *testing.T) {
	t.Parallel()
	raw, _, _ := committed(t)
	for _, tc := range digestPinCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			config := decoded(t, raw)
			if tc.change != nil {
				tc.change(config)
			}
			got := digestPinProblems(*config)
			if count := countDigestPinProblems(got, tc.path); count != tc.want {
				t.Fatalf("digestPinProblems() = %q; want %d problem(s) for %q, got %d", got, tc.want, tc.path, count)
			}
		})
	}
}

// lockFileProblems reports why Renovate would not renew transitive dependencies in lock files:
// lock file maintenance is missing or not enabled. OSV vulnerability alerts cover direct
// dependencies only, so transitive dependency updates rely on periodic lock file maintenance.
func lockFileProblems(config renovateConfig) []string {
	if config.LockFileMaintenance == nil || !config.LockFileMaintenance.Enabled {
		return []string{"lockFileMaintenance is not enabled (OSV alerts cover direct dependencies only)"}
	}
	return nil
}

// TestRenovateLockFileMaintenance checks that renovate.json enables periodic lock file maintenance
// so that transitive dependencies in lock files are renewed, and verifies that missing or disabled
// lock file maintenance configurations are reported as defects.
func TestRenovateLockFileMaintenance(t *testing.T) {
	t.Parallel()
	raw, _, _ := committed(t)
	committedConfig := decoded(t, raw)

	withNil := *committedConfig
	withNil.LockFileMaintenance = nil

	withDisabled := *committedConfig
	withDisabled.LockFileMaintenance = &struct {
		Enabled bool `json:"enabled"`
	}{Enabled: false}

	cases := []struct {
		name         string
		config       renovateConfig
		wantProblems int
	}{
		{
			name:         "the committed renovate.json",
			config:       *committedConfig,
			wantProblems: 0,
		},
		{
			name:         "planted nil lockFileMaintenance",
			config:       withNil,
			wantProblems: 1,
		},
		{
			name:         "planted disabled lockFileMaintenance",
			config:       withDisabled,
			wantProblems: 1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := lockFileProblems(tc.config)
			if len(got) != tc.wantProblems {
				t.Fatalf("lockFileProblems() = %v (len %d); want %d problem(s)", got, len(got), tc.wantProblems)
			}
		})
	}
}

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

// patternMatches reports whether a Renovate matchCurrentValue or allowedVersions setting takes value.
// Renovate evaluates non-regex strings as version ranges rather than literal names, so only
// "/pattern/" is read here and every other form returns an error.
func patternMatches(setting, value string) (bool, error) {
	pattern, isPattern := strings.CutPrefix(setting, "/")
	pattern, closed := strings.CutSuffix(pattern, "/")
	if !isPattern || !closed || pattern == "" {
		return false, fmt.Errorf("version setting %q has a form this test does not read", setting)
	}
	compiled, err := regexp.Compile(pattern)
	if err != nil {
		return false, fmt.Errorf("version setting %q: %w", setting, err)
	}
	return compiled.MatchString(value), nil
}

// takenAt reports whether rule applies to d while its file names value. A matcher this test does not
// read is an error, unless one that is read and does not match settles it.
func (d dependency) takenAt(rule packageRule, value string) (bool, error) {
	taken, unread := d.takenBy(rule)
	if unread == nil && !taken {
		return false, nil
	}
	for _, matcher := range rule.unread {
		if matcher != "matchCurrentValue" {
			unread = cmp.Or(unread, fmt.Errorf("a rule for %s has a matcher this test does not read: %q", d.name, matcher))
			continue
		}
		matched, err := patternMatches(rule.MatchCurrentValue, value)
		if err == nil && !matched {
			return false, nil
		}
		unread = cmp.Or(unread, err)
	}
	return unread == nil, unread
}

// versionsAt returns the allowedVersions filter Renovate ends with for d, now at value: a top-level
// filter starts it, the last rule that applies to d and sets it wins, and null clears it. It is not
// settled when a rule that may apply or not says something else, when one that may apply is indirect,
// or when the configuration forces settings over all rules.
func (d dependency) versionsAt(config renovateConfig, value string) (filter string, settled bool) {
	if len(config.Force) != 0 {
		return "", false
	}
	filter, settled = config.AllowedVersions.text, true
	for _, rule := range config.PackageRules {
		if !rule.AllowedVersions.set && !rule.indirect {
			continue
		}
		taken, err := d.takenAt(rule, value)
		if err == nil && !taken {
			continue
		}
		if rule.indirect {
			return "", false
		}
		if err != nil {
			settled = settled && rule.AllowedVersions.text == filter
			continue
		}
		filter, settled = rule.AllowedVersions.text, true
	}
	return filter, settled
}

// heldOn reports whether Renovate offers d, now at value, only the versions guard allows.
func (d dependency) heldOn(config renovateConfig, value, guard string) bool {
	filter, settled := d.versionsAt(config, value)
	return settled && filter == guard
}

// freeAt reports whether Renovate can offer d, now at value, versions like the one it has: no filter
// is left, or one that takes value itself. A filter in a form this test does not read is not free.
func (d dependency) freeAt(config renovateConfig, value string) bool {
	filter, settled := d.versionsAt(config, value)
	if !settled || filter == "" {
		return settled
	}
	matched, err := patternMatches(filter, value)
	return err == nil && matched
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
