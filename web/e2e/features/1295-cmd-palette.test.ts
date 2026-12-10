// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

// covers: #1295

import { expect, test, type Locator, type Page } from '@playwright/test';

const pages = [
	{ name: 'Overview', path: '/' },
	{ name: 'Activity', path: '/activity' }
] as const;

/** Page commands listed on every target: the primary navigation and Account; none depends on a module. */
const pageTitles = [
	'Overview',
	'Activity',
	'Instances',
	'Automation',
	'Connections',
	'System',
	'Account'
];

/** The palette's option list; the page also renders native `<option>`s (language select). */
function commandList(page: Page): Locator {
	return page.getByRole('listbox', { name: 'Commands' });
}

function optionTitles(page: Page): Locator {
	return commandList(page).getByRole('option').locator('.ssentio-cmd__title');
}

async function openPalette(page: Page, path: string): Promise<void> {
	await page.setViewportSize({ width: 1280, height: 800 });
	await page.goto(path);
	await page.waitForLoadState('networkidle');
	await page.keyboard.press('Control+k');
	await expect(page.locator('#ssentio-cmd-input')).toBeFocused();
	await expect(commandList(page).getByRole('option').first()).toBeVisible();
}

/** Labels of options that print the same text as title and subtitle (`X — X`). */
async function doubledLabels(page: Page): Promise<string[]> {
	const labels = await optionTitles(page).allInnerTexts();
	return labels.filter((label) => /^(.+) — \1$/u.test(label.trim()));
}

interface Layering {
	/** Options with a visible part inside the list's scroll area and the viewport. */
	probed: number;
	/** Text of probed options whose visible centre another element covers. */
	covered: string[];
}

/**
 * Probes each option at the centre of its visible part: the option box clipped to the list's
 * padding box (options scrolled out of the list are skipped) and the viewport.
 * `document.elementFromPoint` there must return the option or a descendant of it.
 */
async function optionLayering(page: Page): Promise<Layering> {
	return commandList(page)
		.getByRole('option')
		.evaluateAll((options) => {
			const visible = options.flatMap((option) => {
				const box = option.getBoundingClientRect();
				const list = option.closest('[role="listbox"]') ?? option;
				const frame = list.getBoundingClientRect();
				const clipLeft = frame.left + list.clientLeft;
				const clipTop = frame.top + list.clientTop;
				const left = Math.max(box.left, clipLeft, 0);
				const top = Math.max(box.top, clipTop, 0);
				const right = Math.min(box.right, clipLeft + list.clientWidth, window.innerWidth);
				const bottom = Math.min(box.bottom, clipTop + list.clientHeight, window.innerHeight);
				if (right - left < 2 || bottom - top < 2) return [];
				return [{ option, x: (left + right) / 2, y: (top + bottom) / 2 }];
			});
			const covered = visible
				.filter(({ option, x, y }) => {
					const hit = document.elementFromPoint(x, y);
					return hit === null || !option.contains(hit);
				})
				.map(({ option }) => option.textContent?.trim() ?? '');
			return { probed: visible.length, covered };
		});
}

/** Page content at the highest z-index over the whole viewport, as issue 1295 reported. */
async function coverPage(page: Page): Promise<void> {
	await page.evaluate(() => {
		const cover = document.createElement('div');
		cover.dataset.testid = 'page-cover';
		cover.style.cssText = 'position:fixed;inset:0;z-index:2147483647;background:transparent';
		document.body.append(cover);
	});
}

for (const target of pages) {
	test.describe(`search palette on ${target.name}`, () => {
		test('positive: Ctrl+K lists every command with a title', async ({ page }) => {
			await openPalette(page, target.path);
			const labels = (await optionTitles(page).allInnerTexts()).map((label) => label.trim());
			expect(labels).toEqual(expect.arrayContaining(pageTitles));
			expect(labels.filter((label) => label === '')).toEqual([]);
		});

		test('negative: no option repeats its title as subtitle', async ({ page }) => {
			await openPalette(page, target.path);
			expect(await doubledLabels(page)).toEqual([]);
		});

		test('boundary: a query matching one page leaves its label shown once', async ({ page }) => {
			await openPalette(page, target.path);
			await page.keyboard.type('Account');
			await expect(optionTitles(page).first()).toHaveText('Account');
			expect(await doubledLabels(page)).toEqual([]);
		});

		test('positive: every visible option is on top', async ({ page }) => {
			await openPalette(page, target.path);
			const layering = await optionLayering(page);
			expect(layering.covered).toEqual([]);
			expect(layering.probed).toBeGreaterThanOrEqual(pageTitles.length);
		});

		test('negative: page content at the highest z-index stays under the options', async ({
			page
		}) => {
			await openPalette(page, target.path);
			await coverPage(page);
			await expect(page.getByTestId('page-cover')).toBeAttached();
			const layering = await optionLayering(page);
			expect(layering.covered).toEqual([]);
			expect(layering.probed).toBeGreaterThanOrEqual(pageTitles.length);
		});

		test('boundary: the one option left by a query is on top', async ({ page }) => {
			await openPalette(page, target.path);
			await page.keyboard.type('Account');
			await expect(commandList(page).getByRole('option')).toHaveCount(1);
			expect(await optionLayering(page)).toEqual({ probed: 1, covered: [] });
		});
	});
}
