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
	/** Text of probed options where another element covers the centre or an inset corner of the visible part. */
	covered: string[];
}

/**
 * Probes each option at five points of its visible part (the option box clipped to the list's
 * padding box and the viewport; options scrolled out of the list are skipped): the centre and the
 * four corners, inset by up to 8 px. `document.elementFromPoint` at every point must return the
 * option or a descendant of it. Hit testing skips elements with `pointer-events: none` and inert
 * content, so the negative case counts painted pixels instead.
 */
async function optionLayering(page: Page): Promise<Layering> {
	/** Distance of the corner probes from the edges of an option's visible part, clear of rounded corners. */
	const cornerInset = 8;
	return commandList(page)
		.getByRole('option')
		.evaluateAll((options, inset) => {
			const probes = options.flatMap((option) => {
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
				const dx = Math.min(inset, (right - left) / 4);
				const dy = Math.min(inset, (bottom - top) / 4);
				const points: [number, number][] = [
					[(left + right) / 2, (top + bottom) / 2],
					[left + dx, top + dy],
					[right - dx, top + dy],
					[left + dx, bottom - dy],
					[right - dx, bottom - dy]
				];
				return [{ option, points }];
			});
			const covered = probes
				.filter(({ option, points }) =>
					points.some(([x, y]) => {
						const hit = document.elementFromPoint(x, y);
						return hit === null || !option.contains(hit);
					})
				)
				.map(({ option }) => option.textContent.trim());
			return { probed: probes.length, covered };
		}, cornerInset);
}

/**
 * Opaque page content at the highest z-index over the whole viewport, as issue 1295 reported.
 * `pointer-events: none` keeps it out of hit testing, so only paint order keeps it under the list.
 */
async function coverPage(page: Page): Promise<void> {
	/** The cover's colour, sRGB magenta (#f0f): no palette surface, text or accent uses it. */
	const coverColour = 'oklch(70.17% 0.3225 328.36)';
	await page.evaluate((colour) => {
		const cover = document.createElement('div');
		cover.dataset.testid = 'page-cover';
		cover.style.cssText = `position:fixed;inset:0;z-index:2147483647;pointer-events:none;background:${colour}`;
		document.body.append(cover);
	}, coverColour);
}

interface Clip {
	x: number;
	y: number;
	width: number;
	height: number;
}

/**
 * The list's box less a band at each side as wide as the panel's corner radius. The list fills
 * the panel's rounded bottom corners, and outside the curve the dimmed page shows by design.
 */
async function listClip(page: Page): Promise<Clip> {
	return commandList(page).evaluate((list) => {
		const style = getComputedStyle(list.parentElement ?? list);
		const radius = Math.ceil(
			Math.max(parseFloat(style.borderBottomLeftRadius), parseFloat(style.borderBottomRightRadius))
		);
		const box = list.getBoundingClientRect();
		return { x: box.x + radius, y: box.y, width: box.width - 2 * radius, height: box.height };
	});
}

interface CoverShare {
	/** Pixels in the cover's magenta, also where the dialog's dimming overlay darkens it. */
	cover: number;
	/** Pixels in the screenshot. */
	total: number;
}

/**
 * Screenshots the clip (animations finished, caret hidden) and counts its cover-coloured pixels.
 * The screenshot shows what is painted on top, so hit testing plays no part. A screenshot of more
 * than maxPixels pixels is refused, not counted in part: every clip here lies inside one viewport.
 */
async function coverShare(page: Page, clip: Clip): Promise<CoverShare> {
	/** Upper bound of the pixel loop: a 1920 × 1080 viewport is about 2.1 million pixels. */
	const maxPixels = 4_000_000;
	const png = await page.screenshot({ animations: 'disabled', caret: 'hide', clip });
	return page.evaluate(
		async ({ base64, limit }) => {
			const bytes = Uint8Array.from(atob(base64), (char) => char.charCodeAt(0));
			const bitmap = await createImageBitmap(new Blob([bytes], { type: 'image/png' }));
			const canvas = new OffscreenCanvas(bitmap.width, bitmap.height);
			const context = canvas.getContext('2d');
			if (context === null) throw new Error('no 2d context to read the screenshot');
			context.drawImage(bitmap, 0, 0);
			const { data } = context.getImageData(0, 0, bitmap.width, bitmap.height);
			const total = data.length / 4;
			if (total > limit) throw new Error(`the screenshot has ${total} pixels, at most ${limit}`);
			let cover = 0;
			for (let pixel = 0; pixel < total; pixel += 1) {
				const [red, green, blue] = data.subarray(pixel * 4, pixel * 4 + 3);
				const magenta =
					red >= 100 &&
					blue >= 100 &&
					green * 5 <= Math.min(red, blue) &&
					Math.abs(red - blue) * 6 <= Math.max(red, blue);
				if (magenta) cover += 1;
			}
			return { cover, total };
		},
		{ base64: png.toString('base64'), limit: maxPixels }
	);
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

		test('negative: an opaque page cover at the highest z-index paints no pixel of the list', async ({
			page
		}) => {
			await openPalette(page, target.path);
			const list = await listClip(page);
			expect((await coverShare(page, list)).cover, 'the list has no cover colour of its own').toBe(
				0
			);
			await coverPage(page);
			await expect(page.getByTestId('page-cover')).toBeVisible();
			// The page's top-left corner, outside the centred palette panel.
			const corner = await coverShare(page, { x: 0, y: 0, width: 16, height: 16 });
			expect(corner.cover, 'the cover paints the whole page corner').toBe(corner.total);
			expect((await coverShare(page, list)).cover, 'no cover pixel reaches the list').toBe(0);
		});

		test('boundary: the one option left by a query is on top', async ({ page }) => {
			await openPalette(page, target.path);
			await page.keyboard.type('Account');
			await expect(commandList(page).getByRole('option')).toHaveCount(1);
			expect(await optionLayering(page)).toEqual({ probed: 1, covered: [] });
		});
	});
}
