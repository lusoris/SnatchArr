// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package config

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"

	gconfig "github.com/golusoris/golusoris/core/config"
)

// Errors for settings that would otherwise be ignored or misread.
var (
	ErrUnknownKey    = errors.New("config: unknown key")
	ErrDottedKey     = errors.New("config: key must be nested below its section, not written with dots")
	ErrNoValue       = errors.New("config: key has no value")
	ErrNotStringList = errors.New("config: key must be a list of strings")
	ErrNotInteger    = errors.New("config: key must be a whole number")
	ErrDurationUnit  = errors.New("config: duration must be a string with a unit")
)

const (
	rootKey      = "metadata_proxy"
	listenersKey = rootKey + ".listeners"
	// envConfigFileKey is the path that the loader makes of ConfigFileEnv, which is no setting.
	envConfigFileKey = "metadata.proxy.config.file"
)

// checkRawSettings rejects the loaded settings before defaults and type coercion can hide them.
func checkRawSettings(cfg *gconfig.Config) error {
	var tree map[string]any
	if err := cfg.Unmarshal("", &tree); err != nil {
		return fmt.Errorf("config: read settings: %w", err)
	}
	if err := checkDottedKeys(tree); err != nil {
		return err
	}
	all := cfg.All()
	if err := checkUnknownKeys(all); err != nil {
		return err
	}
	if err := checkMissingValues(all); err != nil {
		return err
	}
	if err := checkListTypes(all); err != nil {
		return err
	}
	if err := checkMaxTunnels(all); err != nil {
		return err
	}
	return checkDurationUnits(all)
}

// checkDottedKeys refuses a file key such as "metadata_proxy.mode" written as one name. The flat view shows
// it like the nested setting, but decoding the section never reads it. tree is the nested view.
func checkDottedKeys(tree map[string]any) error {
	var dotted []string
	for key := range tree {
		if strings.Contains(key, ".") && addressesProxy(key) {
			dotted = append(dotted, key)
		}
	}
	return keysError(ErrDottedKey, dotted)
}

// checkMissingValues refuses a blank setting: it would leave the default in force or, from the environment,
// replace a list of the file with an empty one. Only an explicit empty YAML list clears a list.
func checkMissingValues(all map[string]any) error {
	var missing []string
	for _, key := range CompoundKeys() {
		if value, exists := all[key]; exists && isBlank(value) {
			missing = append(missing, key)
		}
	}
	return keysError(ErrNoValue, missing)
}

func isBlank(value any) bool {
	switch v := value.(type) {
	case nil:
		return true
	case string:
		return strings.TrimSpace(v) == ""
	case map[string]any:
		return len(v) == 0
	default:
		return false
	}
}

// checkListTypes refuses values that the decoder would turn into a host or prefix nobody wrote, such as "0" for false.
func checkListTypes(all map[string]any) error {
	var wrong []string
	for _, name := range []string{"allow_hosts", "refuse_hosts", "denied_prefixes"} {
		key := rootKey + "." + name
		if value, exists := all[key]; exists && !isStringList(value) {
			wrong = append(wrong, key)
		}
	}
	return keysError(ErrNotStringList, wrong)
}

// isStringList accepts the comma-separated form of the environment and a YAML list of strings.
func isStringList(value any) bool {
	if _, ok := value.(string); ok {
		return true
	}
	items, ok := value.([]any)
	return ok && !slices.ContainsFunc(items, func(item any) bool {
		_, isString := item.(string)
		return !isString
	})
}

// checkMaxTunnels refuses values that the decoder would turn into another number: 1.9 and true both become 1.
func checkMaxTunnels(all map[string]any) error {
	key := rootKey + ".max_tunnels"
	switch v := all[key].(type) {
	case nil, string, int, int64, uint64: // nil means the key is absent; the decoder refuses a non-numeric string
		return nil
	case float64: // the JSON parser reads every number as a float
		if math.Trunc(v) == v && math.Abs(v) <= math.MaxInt32 {
			return nil
		}
	}
	return keysError(ErrNotInteger, []string{key})
}

// checkFileSettings checks the explicit file by itself. Once merged, a section without a value has already
// erased the section of the default file, and an environment value can hide that it was there.
func checkFileSettings(data []byte, path, delimiter string) error {
	cfg, err := gconfig.New(gconfig.Options{
		Files:      []string{path},
		Delimiter:  delimiter,
		DisableEnv: true,
		ReadFile:   func(string) ([]byte, error) { return data, nil },
	})
	if err != nil {
		return fmt.Errorf("config: check %s: %w", ConfigFileEnv, err)
	}
	if value, exists := cfg.All()[rootKey]; exists && value == nil {
		return keysError(ErrNoValue, []string{rootKey})
	}
	return checkRawSettings(cfg)
}

// keysError wraps cause with the sorted key names; values stay out because they may be private.
func keysError(cause error, keys []string) error {
	if len(keys) == 0 {
		return nil
	}
	slices.Sort(keys)
	return fmt.Errorf("%w: %s", cause, strings.Join(keys, ", "))
}

// checkUnknownKeys reports every key addressed to this program that it does not read.
// all is flat, so a key nested below a scalar setting appears under its full path.
func checkUnknownKeys(all map[string]any) error {
	allowed := CompoundKeys()
	var unknown []string
	for key, value := range all {
		switch {
		case key == listenersKey:
			unknown = append(unknown, unknownListenerKeys(value)...)
		case key == rootKey && isEmptySection(value):
		case addressesProxy(key) && !slices.Contains(allowed, key):
			unknown = append(unknown, key)
		}
	}
	return keysError(ErrUnknownKey, unknown)
}

func isEmptySection(value any) bool {
	section, ok := value.(map[string]any)
	return value == nil || (ok && len(section) == 0)
}

// addressesProxy tells this program's keys, including misspelled ones, from those of other modules. Separators
// and case are ignored, because an environment name such as APP_METADATA__PROXY_MODE splits in odd places.
func addressesProxy(key string) bool {
	if key == envConfigFileKey {
		return false
	}
	squashed := strings.NewReplacer(".", "", "-", "", "_", "").Replace(key)
	return strings.HasPrefix(strings.ToLower(squashed), "metadataproxy")
}

// unknownListenerKeys checks the items of a YAML listener list; the string form is parsed strictly elsewhere.
func unknownListenerKeys(value any) []string {
	items, ok := value.([]any)
	if !ok {
		return nil
	}
	var unknown []string
	for i, item := range items {
		fields, ok := item.(map[string]any)
		if !ok {
			continue
		}
		for name := range fields {
			if name != "app" && name != "port" {
				unknown = append(unknown, fmt.Sprintf("%s[%d].%s", listenersKey, i, name))
			}
		}
	}
	return unknown
}

// checkDurationUnits refuses values that would be decoded as a count of nanoseconds.
func checkDurationUnits(all map[string]any) error {
	for _, name := range []string{"dial_timeout", "idle_timeout", "max_tunnel"} {
		key := rootKey + "." + name
		switch all[key].(type) {
		case nil, string: // nil means the key is absent; checkMissingValues refused a null
		default:
			return fmt.Errorf("%w: %s (for example \"10s\")", ErrDurationUnit, key)
		}
	}
	return nil
}
