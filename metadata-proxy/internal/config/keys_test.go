// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package config_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	gconfig "github.com/golusoris/golusoris/core/config"

	"github.com/lusoris/SnatchArr/metadata-proxy/internal/config"
)

const keysBaseYAML = "metadata_proxy:\n  listeners:\n    - app: sonarr\n      port: 18081\n"

type keysCase struct {
	name     string
	yaml     string
	env      map[string]string
	wantErr  error
	wantText string
	secret   string
	// defaultFile loads the file as the default path, with the config-file variable unset.
	defaultFile bool
}

// loadKeysCase loads a real file, named by the config-file variable unless the case says otherwise.
func loadKeysCase(t *testing.T, tc keysCase) error {
	t.Helper()
	file := filepath.Join(t.TempDir(), "proxy.yaml")
	if err := os.WriteFile(file, []byte(tc.yaml), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	defaults := filepath.Join(t.TempDir(), "absent.yaml")
	t.Setenv(config.ConfigFileEnv, file)
	if tc.defaultFile {
		defaults = file
		if err := os.Unsetenv(config.ConfigFileEnv); err != nil {
			t.Fatalf("unset config-file variable: %v", err)
		}
	}
	for name, value := range tc.env {
		t.Setenv(name, value)
	}
	opts, err := config.DecorateCoreOptions(gconfig.Options{
		Files:     []string{defaults},
		EnvPrefix: "APP_",
		Delimiter: ".",
	})
	if err != nil {
		return err
	}
	cfg, err := gconfig.New(opts)
	if err != nil {
		t.Fatalf("new config: %v", err)
	}
	_, err = config.Load(cfg)
	return err
}

// runKeysCases sets environment variables, so its callers cannot run in parallel. Each caller clears the
// config-file variable itself, which also shows the linter why it has no t.Parallel call.
func runKeysCases(t *testing.T, cases []keysCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := loadKeysCase(t, tc)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("Load error = %v, want %v", err, tc.wantErr)
			}
			if err == nil {
				return
			}
			if !strings.Contains(err.Error(), tc.wantText) {
				t.Errorf("error %q does not contain %q", err, tc.wantText)
			}
			if tc.secret != "" && strings.Contains(err.Error(), tc.secret) {
				t.Errorf("error %q leaks a value", err)
			}
		})
	}
}

func TestLoadRejectsUnknownKeys(t *testing.T) {
	t.Setenv(config.ConfigFileEnv, "")
	unknown := config.ErrUnknownKey
	runKeysCases(t, []keysCase{
		{
			name: "misspelled key", yaml: keysBaseYAML + "  refuse_host: [private.example]\n",
			wantErr: unknown, wantText: "metadata_proxy.refuse_host", secret: "private.example",
		},
		{
			name: "all keys sorted", yaml: keysBaseYAML + "  zeta: 1\n  alpha: 2\n",
			wantErr: unknown, wantText: "metadata_proxy.alpha, metadata_proxy.zeta",
		},
		{
			name: "below scalar key", yaml: keysBaseYAML + "  mode:\n    value: enforce\n",
			wantErr: unknown, wantText: "metadata_proxy.mode.value",
		},
		{
			name: "section is a scalar", yaml: "metadata_proxy: enforce\n",
			wantErr: unknown, wantText: "metadata_proxy",
		},
		{
			name: "non-string key hides nothing", yaml: keysBaseYAML + "  1: x\n  refuse_host: [a]\n",
			wantErr: unknown, wantText: "metadata_proxy.1, metadata_proxy.refuse_host",
		},
		{
			name: "second listener item", yaml: keysBaseYAML + "    - app: radarr\n      port: 18082\n      prot: 1\n",
			wantErr: unknown, wantText: "metadata_proxy.listeners[1].prot",
		},
		{
			name: "non-string key in listener item", yaml: keysBaseYAML + "      7: x\n      prot: 1\n",
			wantErr: unknown, wantText: "metadata_proxy.listeners[0].7, metadata_proxy.listeners[0].prot",
		},
		{
			name: "root with hyphen", yaml: keysBaseYAML + "metadata-proxy:\n  mode: enforce\n",
			wantErr: unknown, wantText: "metadata-proxy.mode",
		},
		{
			name: "root without separator", yaml: keysBaseYAML + "metadataproxy:\n  mode: enforce\n",
			wantErr: unknown, wantText: "metadataproxy.mode",
		},
		{
			name: "root with a suffix", yaml: keysBaseYAML + "metadata_proxy_other:\n  x: 1\n",
			wantErr: unknown, wantText: "metadata_proxy_other.x",
		},
		{
			name: "root with other case", yaml: keysBaseYAML + "Metadata_Proxy:\n  mode: enforce\n",
			wantErr: unknown, wantText: "Metadata_Proxy.mode",
		},
	})
}

func TestLoadRejectsUnknownEnvKeys(t *testing.T) {
	t.Setenv(config.ConfigFileEnv, "")
	unknown := config.ErrUnknownKey
	runKeysCases(t, []keysCase{
		{
			name: "misspelled env name", yaml: keysBaseYAML, env: map[string]string{"APP_METADATA_PROXY_REFUSE_HOST": "private.example"},
			wantErr: unknown, wantText: "metadata.proxy.refuse.host", secret: "private.example",
		},
		{
			name: "bare env root", yaml: keysBaseYAML, env: map[string]string{"APP_METADATA_PROXY": "x"}, defaultFile: true,
			wantErr: unknown, wantText: "metadata.proxy",
		},
		{
			name: "near config-file env name", yaml: keysBaseYAML, env: map[string]string{"APP_METADATA_PROXY_CONFIG_FILES": "x"},
			wantErr: unknown, wantText: "metadata.proxy.config.files",
		},
		{
			name: "env with doubled separator", yaml: keysBaseYAML, env: map[string]string{"APP_METADATA__PROXY_REFUSE_HOSTS": "a.example"},
			wantErr: unknown, wantText: "proxy.refuse.hosts",
		},
		{
			name: "env without separator", yaml: keysBaseYAML, env: map[string]string{"APP_METADATA_PROXYMODE": "enforce"},
			wantErr: unknown, wantText: "metadata.proxymode",
		},
		{
			name: "scalar section behind env", yaml: "metadata_proxy: false\n", env: map[string]string{"APP_METADATA_PROXY_LISTENERS": "sonarr:18081"},
			wantErr: unknown, wantText: "metadata_proxy",
		},
	})
}

func TestLoadAcceptsKnownKeys(t *testing.T) {
	t.Setenv(config.ConfigFileEnv, "")
	runKeysCases(t, []keysCase{
		{name: "config-file env name only", yaml: keysBaseYAML},
		{name: "other roots", yaml: keysBaseYAML + "http:\n  addr: :1\nlog:\n  level: debug\nhealth:\n  x: 1\nmetadata:\n  x: 1\n"},
		{name: "compound env names", yaml: keysBaseYAML, env: map[string]string{
			"APP_METADATA_PROXY_REFUSE_HOSTS": "a.example", "APP_METADATA_PROXY_MAX_TUNNELS": "4",
		}},
		{
			name: "empty section with env listeners", yaml: "metadata_proxy: {}\n",
			env: map[string]string{"APP_METADATA_PROXY_LISTENERS": "sonarr:18081"},
		},
		{
			name: "null section of the default file with env listeners", yaml: "metadata_proxy:\n", defaultFile: true,
			env: map[string]string{"APP_METADATA_PROXY_LISTENERS": "sonarr:18081"},
		},
	})
}

func TestLoadRejectsDurationWithoutUnit(t *testing.T) {
	t.Setenv(config.ConfigFileEnv, "")
	const hint = " (for example \"10s\")"
	values := []struct {
		name, value string
		wantErr     error
		wantHint    string
	}{
		{"integer", "10", config.ErrDurationUnit, hint},
		{"float", "1.5", config.ErrDurationUnit, hint},
		{"bool", "true", config.ErrDurationUnit, hint},
		{"list", "[10s]", config.ErrDurationUnit, hint},
		{"empty mapping", "{}", config.ErrNoValue, ""},
		{"string with unit", "10s", nil, ""},
	}
	keys := []string{"dial_timeout", "idle_timeout", "max_tunnel"}
	cases := make([]keysCase, 0, len(keys)*len(values))
	for _, key := range keys {
		for _, v := range values {
			cases = append(cases, keysCase{
				name: key + " " + v.name, yaml: keysBaseYAML + "  " + key + ": " + v.value + "\n",
				wantErr: v.wantErr, wantText: "metadata_proxy." + key + v.wantHint,
			})
		}
	}
	runKeysCases(t, cases)
}

// A dotted name is one key to the YAML parser, so the section decoder would skip it.
func TestLoadRejectsDottedKeys(t *testing.T) {
	t.Setenv(config.ConfigFileEnv, "")
	dotted := config.ErrDottedKey
	runKeysCases(t, []keysCase{
		{
			name: "mode beside the section", yaml: keysBaseYAML + "metadata_proxy.mode: enforce\n",
			wantErr: dotted, wantText: "metadata_proxy.mode",
		},
		{
			name: "list beside the section", yaml: keysBaseYAML + "metadata_proxy.refuse_hosts: [private.example]\n",
			wantErr: dotted, wantText: "metadata_proxy.refuse_hosts", secret: "private.example",
		},
		{
			name: "only dotted keys sorted", yaml: "metadata_proxy.mode: enforce\nmetadata_proxy.listeners:\n  - app: sonarr\n    port: 18081\n",
			wantErr: dotted, wantText: "metadata_proxy.listeners, metadata_proxy.mode",
		},
		{
			name: "dotted and nested mode", yaml: keysBaseYAML + "  mode: log\nmetadata_proxy.mode: enforce\n",
			wantErr: dotted, wantText: "metadata_proxy.mode",
		},
		{
			name: "default file", yaml: keysBaseYAML + "metadata_proxy.mode: enforce\n", defaultFile: true,
			wantErr: dotted, wantText: "metadata_proxy.mode",
		},
		{
			name: "dotted name inside the section", yaml: keysBaseYAML + "  mode.value: enforce\n",
			wantErr: config.ErrUnknownKey, wantText: "metadata_proxy.mode.value",
		},
		{name: "dotted key of another module", yaml: keysBaseYAML + "http.addr: :1\n"},
	})
}

func TestLoadRejectsKeysWithoutValue(t *testing.T) {
	t.Setenv(config.ConfigFileEnv, "")
	keys := config.CompoundKeys()
	cases := make([]keysCase, 0, 4+3*len(keys))
	cases = append(cases, []keysCase{
		{
			name: "null section of the named file", yaml: "metadata_proxy:\n", env: map[string]string{"APP_METADATA_PROXY_LISTENERS": "sonarr:18081"},
			wantErr: config.ErrNoValue, wantText: "metadata_proxy",
		},
		{
			name: "env value does not excuse the named file", yaml: keysBaseYAML + "  mode:\n", env: map[string]string{"APP_METADATA_PROXY_MODE": "log"},
			wantErr: config.ErrNoValue, wantText: "metadata_proxy.mode",
		},
		{
			name: "empty mapping", yaml: keysBaseYAML + "  refuse_hosts: {}\n",
			wantErr: config.ErrNoValue, wantText: "metadata_proxy.refuse_hosts",
		},
		{name: "empty list is a value", yaml: keysBaseYAML + "  refuse_hosts: []\n"},
	}...)
	for _, key := range keys {
		text := keysBaseYAML + "  " + strings.TrimPrefix(key, "metadata_proxy.") + ":\n"
		if key == "metadata_proxy.listeners" {
			text = "metadata_proxy:\n  listeners:\n"
		}
		name := "APP_" + strings.ToUpper(strings.ReplaceAll(key, ".", "_"))
		cases = append(cases,
			keysCase{name: key + " in the file", yaml: text, wantErr: config.ErrNoValue, wantText: key},
			keysCase{name: key + " empty in env", yaml: keysBaseYAML, env: map[string]string{name: ""}, wantErr: config.ErrNoValue, wantText: key},
			keysCase{name: key + " blank in env", yaml: keysBaseYAML, env: map[string]string{name: " "}, wantErr: config.ErrNoValue, wantText: key},
		)
	}
	runKeysCases(t, cases)
}

func TestLoadRejectsListsOfOtherTypes(t *testing.T) {
	t.Setenv(config.ConfigFileEnv, "")
	names := []string{"allow_hosts", "refuse_hosts", "denied_prefixes"}
	values := []string{"false", "0", "[1]", "[null]"}
	cases := make([]keysCase, 0, len(names)*len(values)+2)
	for _, name := range names {
		for _, value := range values {
			cases = append(cases, keysCase{
				name: name + " " + value, yaml: keysBaseYAML + "  " + name + ": " + value + "\n",
				wantErr: config.ErrNotStringList, wantText: "metadata_proxy." + name,
			})
		}
	}
	cases = append(cases,
		keysCase{name: "one string", yaml: keysBaseYAML + "  refuse_hosts: a.example\n"},
		keysCase{name: "list of strings", yaml: keysBaseYAML + "  refuse_hosts: [a.example, b.example]\n"},
	)
	runKeysCases(t, cases)
}

func TestLoadRejectsMisreadScalars(t *testing.T) {
	t.Setenv(config.ConfigFileEnv, "")
	const listener = "metadata_proxy:\n  listeners:\n    - port: 18081\n"
	refused := []string{"true", "1.9", "[7]", "1.0e+300"}
	accepted := []string{"7", "7.0", "\"7\""}
	apps := []string{"true", "1", ""}
	cases := make([]keysCase, 0, len(refused)+len(accepted)+len(apps)+1)
	for _, value := range refused {
		cases = append(cases, keysCase{
			name: "max_tunnels " + value, yaml: keysBaseYAML + "  max_tunnels: " + value + "\n",
			wantErr: config.ErrNotInteger, wantText: "metadata_proxy.max_tunnels",
		})
	}
	for _, value := range accepted {
		cases = append(cases, keysCase{name: "max_tunnels " + value, yaml: keysBaseYAML + "  max_tunnels: " + value + "\n"})
	}
	for _, value := range apps {
		cases = append(cases, keysCase{
			name: "app " + value, yaml: listener + "      app: " + value + "\n",
			wantErr: config.ErrBadAppName, wantText: "listeners[0]",
		})
	}
	cases = append(cases, keysCase{name: "app missing", yaml: listener, wantErr: config.ErrBadAppName, wantText: "listeners[0]"})
	runKeysCases(t, cases)
}

func TestLoadBoundsDialTimeout(t *testing.T) {
	t.Setenv(config.ConfigFileEnv, "")
	tooLong := config.ErrDialTimeoutTooLong
	runKeysCases(t, []keysCase{
		{name: "at the maximum", yaml: keysBaseYAML + "  dial_timeout: 30s\n"},
		{
			name: "one nanosecond above", yaml: keysBaseYAML + "  dial_timeout: 30s1ns\n",
			wantErr: tooLong, wantText: "at most 30s",
		},
		{
			name: "above from env", yaml: keysBaseYAML, env: map[string]string{"APP_METADATA_PROXY_DIAL_TIMEOUT": "1m"},
			wantErr: tooLong, wantText: "dial_timeout=1m0s",
		},
	})
}
