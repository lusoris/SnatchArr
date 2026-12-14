// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package config

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/knadh/koanf/parsers/json"
	"github.com/knadh/koanf/parsers/yaml"
	"github.com/knadh/koanf/v2"
	"go.uber.org/fx"

	gconfig "github.com/golusoris/golusoris/core/config"
)

// CoreOptionsOverride allows callers to override golusoris core/config Options via fx.Supply.
type CoreOptionsOverride struct {
	Files        []string
	DisableEnv   bool
	DisableWatch bool
	StatTimeout  time.Duration
	StatFunc     func(string) (os.FileInfo, error)
	ReadFunc     func(string) ([]byte, error)
}

type (
	statFunc = func(string) (os.FileInfo, error)
	readFunc = func(string) ([]byte, error)
)

// ExplicitFileCheck carries the decorate-time metadata, content digest, and parsed keys of
// ConfigFileEnv through the fx graph so post-load verification can confirm the same unchanged
// regular file remained in place and had its metadata_proxy settings consumed.
type ExplicitFileCheck struct {
	path         string
	before       os.FileInfo
	digest       [sha256.Size]byte
	fileKeys     map[string]any
	envPrefix    string
	delimiter    string
	compoundKeys []string
	decorateErr  error
	timeout      time.Duration
	statFn       statFunc
	readFn       readFunc
}

// NewExplicitFileCheck constructs an empty ExplicitFileCheck for the fx graph.
func NewExplicitFileCheck() *ExplicitFileCheck {
	return &ExplicitFileCheck{}
}

// seams returns the configured stat and read functions, falling back to the OS defaults.
func (c *ExplicitFileCheck) seams() (statFunc, readFunc) {
	statFn := c.statFn
	if statFn == nil {
		statFn = defaultStatFile
	}
	readFn := c.readFn
	if readFn == nil {
		readFn = defaultReadFile
	}
	return statFn, readFn
}

// Verify re-stats and re-reads any recorded explicit config file under its deadline and fails
// with ErrConfigFileChanged unless the same unchanged regular file and content remain in place.
func (c *ExplicitFileCheck) Verify() error {
	if c == nil || c.path == "" {
		return nil
	}
	timeout := c.timeout
	if timeout <= 0 {
		timeout = DefaultConfigStatTimeout
	}
	statFn, readFn := c.seams()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	after, err := statConfigFile(ctx, statFn, c.path)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrConfigFileChanged, err)
	}
	if c.decorateErr != nil {
		return fmt.Errorf("%w: %w", ErrConfigFileChanged, c.decorateErr)
	}
	if !after.Mode().IsRegular() || !sameConfigFile(c.before, after) {
		return fmt.Errorf("%w: %s %q", ErrConfigFileChanged, ConfigFileEnv, c.path)
	}
	data, err := readConfigFile(ctx, readFn, c.path)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrConfigFileChanged, err)
	}
	if sha256.Sum256(data) != c.digest {
		return fmt.Errorf("%w: %s %q content digest mismatch", ErrConfigFileChanged, ConfigFileEnv, c.path)
	}
	return nil
}

// sameConfigFile reports whether before and after describe the same unmodified file.
func sameConfigFile(before, after os.FileInfo) bool {
	return before != nil &&
		after != nil &&
		os.SameFile(before, after) &&
		before.ModTime().Equal(after.ModTime()) &&
		before.Size() == after.Size()
}

// verifyConsumption checks that every flattened metadata_proxy key from the explicit file is
// present with an equal value in cfg.All() unless an environment variable overrides that key.
func (c *ExplicitFileCheck) verifyConsumption(cfg *gconfig.Config) error {
	if c == nil || c.path == "" || len(c.fileKeys) == 0 {
		return nil
	}
	delim := effectiveDelimiter(c.delimiter)
	sectionPrefix := "metadata_proxy" + delim
	lookup := buildCompoundLookup(delim, c.compoundKeys)
	all := configAllMap(cfg)
	for _, key := range slices.Sorted(maps.Keys(c.fileKeys)) {
		if !strings.HasPrefix(key, sectionPrefix) || isOverriddenByEnv(key, c.envPrefix, delim, lookup) {
			continue
		}
		if !keyConsumed(all, key, c.fileKeys[key]) {
			return fmt.Errorf("%w: %s %q key %q not consumed", ErrConfigFileChanged, ConfigFileEnv, c.path, key)
		}
	}
	return nil
}

// configAllMap returns a copy of all flattened keys in cfg, or nil when cfg is nil.
func configAllMap(cfg *gconfig.Config) map[string]any {
	if cfg == nil {
		return nil
	}
	return cfg.All()
}

// keyConsumed reports whether key exists in all with a value deeply equal to want.
func keyConsumed(all map[string]any, key string, want any) bool {
	got, exists := all[key]
	return exists && reflect.DeepEqual(got, want)
}

// CoreDecorateParams bundles inputs for fx.Decorate of golusoris core/config Options.
type CoreDecorateParams struct {
	fx.In

	Options  gconfig.Options
	Override *CoreOptionsOverride `optional:"true"`
	Check    *ExplicitFileCheck   `optional:"true"`
}

// DecorateCoreOptionsFX adapts DecorateCoreOptions for fx, applying any supplied CoreOptionsOverride.
func DecorateCoreOptionsFX(p CoreDecorateParams) (gconfig.Options, error) {
	o, timeout, statFn, readFn := applyCoreOverride(p.Options, p.Override)
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	decorated, check, err := decorateCoreOptions(ctx, o, statFn, readFn, p.Check != nil)
	if err != nil {
		return gconfig.Options{}, err
	}
	if p.Check != nil {
		check.timeout = timeout
		check.statFn = statFn
		check.readFn = readFn
		*p.Check = check
	}
	return decorated, nil
}

// applyCoreOverride merges any non-nil CoreOptionsOverride fields into o and returns seams.
func applyCoreOverride(
	o gconfig.Options,
	ov *CoreOptionsOverride,
) (gconfig.Options, time.Duration, statFunc, readFunc) {
	timeout := DefaultConfigStatTimeout
	statFn := defaultStatFile
	readFn := defaultReadFile
	if ov == nil {
		return o, timeout, statFn, readFn
	}
	o.Files = ov.Files
	o.DisableEnv = ov.DisableEnv
	if ov.DisableWatch {
		o.Watch = false
	}
	if ov.StatTimeout > 0 {
		timeout = ov.StatTimeout
	}
	if ov.StatFunc != nil {
		statFn = ov.StatFunc
	}
	if ov.ReadFunc != nil {
		readFn = ov.ReadFunc
	}
	return o, timeout, statFn, readFn
}

// DecorateCoreOptions wires CompoundKeys and YAML file loading into golusoris core/config.
func DecorateCoreOptions(o gconfig.Options) (gconfig.Options, error) {
	ctx, cancel := context.WithTimeout(context.Background(), DefaultConfigStatTimeout)
	defer cancel()
	return DecorateCoreOptionsContext(ctx, o)
}

// DecorateCoreOptionsContext wires CompoundKeys and YAML file loading using a bounded context.
func DecorateCoreOptionsContext(ctx context.Context, o gconfig.Options) (gconfig.Options, error) {
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, DefaultConfigStatTimeout)
		defer cancel()
	}
	decorated, _, err := decorateCoreOptions(ctx, o, defaultStatFile, defaultReadFile, false)
	return decorated, err
}

// decorateCoreOptions appends CompoundKeys, sets default Files, and inspects ConfigFileEnv.
func decorateCoreOptions(
	ctx context.Context,
	o gconfig.Options,
	statFn statFunc,
	readFn readFunc,
	deferMissingRead bool,
) (gconfig.Options, ExplicitFileCheck, error) {
	o.CompoundKeys = append(o.CompoundKeys, CompoundKeys()...)
	if len(o.Files) == 0 {
		o.Files = []string{DefaultConfigFile}
	}
	if o.DisableEnv {
		return o, ExplicitFileCheck{}, nil
	}
	envFile := strings.TrimSpace(os.Getenv(ConfigFileEnv))
	if envFile == "" {
		return o, ExplicitFileCheck{}, nil
	}
	return inspectExplicitFile(ctx, o, envFile, statFn, readFn, deferMissingRead)
}

// inspectExplicitFile stats, validates regular mode, reads, and parses envFile under ctx.
func inspectExplicitFile(
	ctx context.Context,
	o gconfig.Options,
	envFile string,
	statFn statFunc,
	readFn readFunc,
	deferMissingRead bool,
) (gconfig.Options, ExplicitFileCheck, error) {
	info, err := statConfigFile(ctx, statFn, envFile)
	if err != nil {
		return gconfig.Options{}, ExplicitFileCheck{}, err
	}
	if !info.Mode().IsRegular() {
		return gconfig.Options{}, ExplicitFileCheck{}, fmt.Errorf(
			"config: stat %s %q: %w", ConfigFileEnv, envFile, ErrConfigFileNotRegular,
		)
	}
	data, err := readConfigFile(ctx, readFn, envFile)
	if err != nil {
		if deferMissingRead && errors.Is(err, os.ErrNotExist) {
			return o, ExplicitFileCheck{path: envFile, before: info, decorateErr: err}, nil
		}
		return gconfig.Options{}, ExplicitFileCheck{}, err
	}
	delim := effectiveDelimiter(o.Delimiter)
	fileKeys, err := parseExplicitFileKeys(envFile, data, delim)
	if err != nil {
		return gconfig.Options{}, ExplicitFileCheck{}, err
	}
	o.Files = append(o.Files, envFile)
	return o, ExplicitFileCheck{
		path:         envFile,
		before:       info,
		digest:       sha256.Sum256(data),
		fileKeys:     fileKeys,
		envPrefix:    o.EnvPrefix,
		delimiter:    delim,
		compoundKeys: slices.Clone(o.CompoundKeys),
	}, nil
}

// defaultStatFile stats path through os.Stat, following symlinks.
func defaultStatFile(path string) (os.FileInfo, error) {
	// #nosec G703 -- operator-supplied config path from APP_METADATA_PROXY_CONFIG_FILE
	return os.Stat(path)
}

// defaultReadFile opens path, verifies regular mode on the open descriptor, and reads up to cap+1.
// A close failure after a successful read fails the read: the caller digests data as the file's content.
func defaultReadFile(path string) (data []byte, err error) {
	// #nosec G304 G703 -- operator-supplied config path from APP_METADATA_PROXY_CONFIG_FILE
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open: %w", err)
	}
	defer func() {
		if cerr := f.Close(); cerr != nil && err == nil {
			data, err = nil, fmt.Errorf("close: %w", cerr)
		}
	}()
	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat open file: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, ErrConfigFileNotRegular
	}
	data, err = io.ReadAll(io.LimitReader(f, MaxConfigFileBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read: %w", err)
	}
	if len(data) > MaxConfigFileBytes {
		return nil, fmt.Errorf("file exceeds %d bytes", MaxConfigFileBytes)
	}
	return data, nil
}

type boundedCallResult[T any] struct {
	val T
	err error
}

// runWithDeadline invokes fn(envFile) in a goroutine and bounds completion by ctx.
func runWithDeadline[T any](ctx context.Context, op, envFile string, fn func(string) (T, error)) (T, error) {
	var zero T
	if err := ctx.Err(); err != nil {
		return zero, fmt.Errorf("config: %s %s %q: %w", op, ConfigFileEnv, envFile, err)
	}
	resCh := make(chan boundedCallResult[T], 1)
	go func() {
		val, err := fn(envFile)
		resCh <- boundedCallResult[T]{val: val, err: err}
	}()
	select {
	case res := <-resCh:
		if res.err != nil {
			return zero, fmt.Errorf("config: %s %s %q: %w", op, ConfigFileEnv, envFile, res.err)
		}
		return res.val, nil
	case <-ctx.Done():
		return zero, fmt.Errorf("config: %s %s %q: %w", op, ConfigFileEnv, envFile, ctx.Err())
	}
}

// statConfigFile runs statFn on envFile under ctx.
func statConfigFile(ctx context.Context, statFn statFunc, envFile string) (os.FileInfo, error) {
	return runWithDeadline(ctx, "stat", envFile, statFn)
}

// readConfigFile runs readFn on envFile under ctx and enforces MaxConfigFileBytes.
func readConfigFile(ctx context.Context, readFn readFunc, envFile string) ([]byte, error) {
	data, err := runWithDeadline(ctx, "read", envFile, readFn)
	if err != nil {
		return nil, err
	}
	if len(data) > MaxConfigFileBytes {
		return nil, fmt.Errorf("config: read %s %q: file exceeds %d bytes", ConfigFileEnv, envFile, MaxConfigFileBytes)
	}
	return data, nil
}

// bytesProvider adapts an in-memory byte slice to koanf.Provider.
type bytesProvider []byte

// ReadBytes returns b unchanged for parser unmarshalling.
func (b bytesProvider) ReadBytes() ([]byte, error) {
	return b, nil
}

// Read is unsupported because bytesProvider supplies raw bytes to a koanf.Parser.
func (b bytesProvider) Read() (map[string]any, error) {
	return nil, errors.New("config: bytesProvider does not implement Read")
}

// parserForExtension selects the koanf parser matching golusoris core/config extension dispatch.
func parserForExtension(path string) (koanf.Parser, error) {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".yaml", ".yml":
		return yaml.Parser(), nil
	case ".json":
		return json.Parser(), nil
	default:
		return nil, fmt.Errorf("config: unsupported file extension %q", path)
	}
}

// parseExplicitFileKeys parses data with the extension's koanf parser and returns flattened keys.
func parseExplicitFileKeys(path string, data []byte, delim string) (map[string]any, error) {
	parser, err := parserForExtension(path)
	if err != nil {
		return nil, err
	}
	k := koanf.New(delim)
	if err := k.Load(bytesProvider(data), parser); err != nil {
		return nil, fmt.Errorf("config: parse %s %q: %w", ConfigFileEnv, path, err)
	}
	return k.All(), nil
}

// effectiveDelimiter returns "." when delim is empty, matching golusoris core/config.New.
func effectiveDelimiter(delim string) string {
	if delim == "" {
		return "."
	}
	return delim
}

// buildCompoundLookup maps uppercased underscore env names to declared compound koanf keys.
func buildCompoundLookup(delim string, compoundKeys []string) map[string]string {
	if len(compoundKeys) == 0 {
		return nil
	}
	lookup := make(map[string]string, len(compoundKeys))
	for _, key := range compoundKeys {
		envName := strings.ToUpper(strings.ReplaceAll(key, delim, "_"))
		lookup[envName] = key
	}
	return lookup
}

// mappedEnvKey mirrors golusoris core/config envKey resolution for a prefix-stripped env name.
func mappedEnvKey(stripped, delim string, lookup map[string]string) string {
	if key, ok := lookup[stripped]; ok {
		return key
	}
	return strings.ReplaceAll(strings.ToLower(stripped), "_", delim)
}

// isOverriddenByEnv reports whether an environment variable under envPrefix overrides koanf key.
func isOverriddenByEnv(key, envPrefix, delim string, lookup map[string]string) bool {
	stripped := strings.ToUpper(strings.ReplaceAll(key, delim, "_"))
	if mappedEnvKey(stripped, delim, lookup) != key {
		return false
	}
	_, ok := os.LookupEnv(envPrefix + stripped)
	return ok
}

// LoadChecked verifies that any explicit ConfigFileEnv file recorded in check remained unchanged
// across configuration loading and had its metadata_proxy settings consumed, then compiles *Compiled.
func LoadChecked(cfg *gconfig.Config, check *ExplicitFileCheck) (*Compiled, error) {
	if err := check.Verify(); err != nil {
		return nil, err
	}
	if err := check.verifyConsumption(cfg); err != nil {
		return nil, err
	}
	return Load(cfg)
}
