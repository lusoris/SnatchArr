// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

// Shared capture recipe of the pixel suites (web/e2e/visual.test.ts, web/e2e/readme.test.ts),
// after the sveltesentio recipe docs/compose/playwright-visual.md: open the page, wait for its
// level-1 heading and the web fonts, then switch animations and transitions off.
import { expect, type Page } from '@playwright/test';

export async function prepCapture(page: Page, path: string): Promise<void> {
	await page.goto(path);
	await expect(page.getByRole('heading', { level: 1 })).toBeVisible();
	await page.evaluate(() => document.fonts.ready);
	await page.addStyleTag({
		content:
			'*, *::before, *::after { animation-duration: 0s !important; transition-duration: 0s !important; }'
	});
}
