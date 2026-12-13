// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package modules

import (
	"go.uber.org/fx"
)

// registerLifecycle seeds the registered modules on start, under the app's start deadline
// as fx passes it (fx.DefaultTimeout unless fx.StartTimeout sets one). A fixed deadline of
// its own failed start on a loaded host while the start deadline still had time left (#1499).
func registerLifecycle(lc fx.Lifecycle, svc *Service) {
	lc.Append(fx.Hook{
		OnStart: svc.Ensure,
	})
}

// Module provides the Registry, Service, and boot-time module seeding.
var Module = fx.Module(
	"snatcharr.modules",
	fx.Provide(
		DefaultRegistry,
		New,
	),
	fx.Invoke(registerLifecycle),
)
