// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package proxy

import (
	"testing"

	"github.com/lusoris/SnatchArr/metadata-proxy/internal/config"
)

func TestListenerWriteTimeoutOutlastsMaxDialTimeout(t *testing.T) {
	t.Parallel()

	s := &Service{compiled: &config.Compiled{Options: config.Options{
		Listeners:  []config.Listener{{App: "sonarr", Port: 8081}},
		MaxTunnels: 1,
	}}}
	listeners := s.buildListeners()
	if len(listeners) != 1 {
		t.Fatalf("listeners = %d, want 1", len(listeners))
	}
	if got := listeners[0].srv.WriteTimeout; got <= config.MaxDialTimeout {
		t.Errorf("WriteTimeout = %s, want more than %s", got, config.MaxDialTimeout)
	}
}
