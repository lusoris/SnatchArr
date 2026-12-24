// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

//go:build !race

package starthookdeadline

// raceEnabled is false in a build without the race detector.
const raceEnabled = false
