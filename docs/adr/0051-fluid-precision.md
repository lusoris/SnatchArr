<!--
SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
SPDX-License-Identifier: CC-BY-SA-4.0
-->

# ADR-0051 · Fluid Precision on public surfaces

- Status: Accepted
- Date: 2026-12-30
- Amends [ADR-0017](0017-anatomical-brand-mark.md) and [ADR-0042](0042-brand-mark-choice-and-sfw-mode.md) for default presentation.

## Implementation status

The README and guide use the S. The application still uses its previous
marks. Browser icons, sign-in and the application shell will switch in
a separate change.

## Decision

Use the abstract S for the README, guide, browser icons, sign-in and the
application shell while preferences are unavailable. The two strokes form
the first letter of SnatchArr. At 32 pixels and below, the single stroke
keeps the shape legible.

Keep saved choices and the existing display policy. When that policy hides
a private mark, show the S. A user who chose the hand still sees the hand.
This decision leaves permissions and stored settings unchanged. The display
variant will live in `web/src/lib/brand-mark.ts` and stay out of API payloads.

## Distribution

The original artwork in `docs/assets/fluid` and `web/static/brand/fluid`
may ship with SnatchArr and its documentation. Other rights are reserved
under `LICENSES/LicenseRef-SnatchArr-Brand.txt`. Existing artwork retains
its original attribution and terms. Static images keep the interface still
regardless of motion preferences.

## Verification

Run the brand and sign-in component tests in `web`. Check the first paint
at phone and desktop sizes and switch between light and dark themes.
