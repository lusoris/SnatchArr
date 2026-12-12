// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

// README screenshots of the main pages (issue 688), light and dark, from the mocked demo state of
// e2e/readme-demo.ts. Runs only as the "readme" project inside the pinned Playwright image
// (tools/e2e/web_visual.sh --readme), whose baseline directory is docs/assets/screenshots:
// make readme-screenshots rewrites the images, make readme-screenshots-check compares them.
import http from 'node:http';
import { expect, test, type Page } from '@playwright/test';
import { prepCapture } from './capture.js';
import { listenLocal } from './features/feature-helpers.js';
import { mockReadmeDemoApi } from './readme-demo.js';

const PAGES = [
	{ name: 'overview', path: '/', ready: (page: Page) => page.getByText('Series').first() },
	{
		name: 'activity',
		path: '/activity',
		ready: (page: Page) => page.getByText('Nosferatu (1922)').first(),
		live: true
	},
	{
		name: 'instances',
		path: '/instances',
		ready: (page: Page) => page.getByText('Films').filter({ visible: true }).first()
	},
	{
		name: 'automation',
		path: '/automation',
		ready: (page: Page) => page.getByText('Quiet nights').first()
	},
	{
		name: 'connections',
		path: '/connections',
		ready: (page: Page) => page.getByRole('heading', { level: 1 })
	},
	{
		name: 'system',
		path: '/system',
		ready: (page: Page) => page.locator('[data-field="history_retention_days"]')
	}
] as const;
const SCHEMES = ['light', 'dark'] as const;

// One event stream per worker that stays open until the worker ends.
let stream: http.Server | undefined;
let streamPort = 0;

test.beforeAll(async () => {
	stream = http.createServer((_req, res) => {
		res.writeHead(200, {
			'Content-Type': 'text/event-stream',
			'Cache-Control': 'no-cache',
			Connection: 'keep-alive'
		});
		res.write(': connected\n\n');
	});
	streamPort = await listenLocal(stream);
});

test.afterAll(async () => {
	const server = stream;
	if (!server) {
		return;
	}
	server.closeAllConnections();
	await new Promise<void>((resolve) => server.close(() => resolve()));
});

for (const target of PAGES) {
	for (const scheme of SCHEMES) {
		test(`${target.name} ${scheme}`, async ({ page, baseURL }) => {
			await page
				.context()
				.addCookies([{ name: 'PARAGLIDE_LOCALE', value: 'en', url: baseURL ?? '' }]);
			await page.emulateMedia({ colorScheme: scheme, reducedMotion: 'reduce' });
			await mockReadmeDemoApi(page, streamPort);
			await prepCapture(page, target.path);
			await expect(target.ready(page)).toBeVisible();
			if ('live' in target) {
				await expect(page.getByText('Connected', { exact: true })).toBeVisible();
			}
			await expect(page.locator('[aria-busy="true"]')).toHaveCount(0);
			await expect(page).toHaveScreenshot(`${target.name}-${scheme}.png`);
		});
	}
}
