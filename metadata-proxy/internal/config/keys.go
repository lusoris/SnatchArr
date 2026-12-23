// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package config

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	gconfig "github.com/golusoris/golusoris/core/config"
)

// Errors for settings that would otherwise be ignored or misread.
var (
	ErrUnknownKey   = errors.New("config: unknown key")
	ErrDottedKey    = errors.New("config: key must be nested below its section, not written with dots")
	ErrNoValue      = errors.New("config: key has no value")
	ErrDurationUnit = errors.New("config: duration must be a string with a unit")
)

const (
	rootKey      = "metadata_proxy"
	listenersKey = rootKey + ".listeners"
	// envSplitRoot is the path of an APP_METADATA_PROXY_* name that matches no compound key.
	envSplitRoot     = "metadata.proxy"
	envConfigFileKey = envSplitRoot + ".config.file"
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

// checkMissingValues refuses a setting without a value, which would leave the default or an empty list in force.
func checkMissingValues(all map[string]any) error {
	var missing []string
	for _, key := range CompoundKeys() {
		if value, exists := all[key]; exists && value == nil {
			missing = append(missing, key)
		}
	}
	return keysError(ErrNoValue, missing)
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

// addressesProxy tells this program's keys, including misspelled roots, from those of other modules.
func addressesProxy(key string) bool {
	if key == envConfigFileKey {
		return false
	}
	if key == envSplitRoot || strings.HasPrefix(key, envSplitRoot+".") {
		return true
	}
	root, _, _ := strings.Cut(key, ".")
	return strings.EqualFold(strings.NewReplacer("-", "", "_", "").Replace(root), "metadataproxy")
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
