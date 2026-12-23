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
	all := cfg.All()
	if err := checkUnknownKeys(all); err != nil {
		return err
	}
	return checkDurationUnits(all)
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
	if len(unknown) == 0 {
		return nil
	}
	slices.Sort(unknown)
	return fmt.Errorf("%w: %s", ErrUnknownKey, strings.Join(unknown, ", "))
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
		case nil, string:
		default:
			return fmt.Errorf("%w: %s (for example \"10s\")", ErrDurationUnit, key)
		}
	}
	return nil
}
