// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

// README screenshots of the main pages (issue 688), light and dark, from the mocked demo state of
// e2e/readme-demo.ts. Runs only as the "readme" project inside the pinned Playwright image
// (tools/e2e/web_visual.sh --readme), whose baseline directory is docs/assets/screenshots:
// make readme-screenshots rewrites the images, make readme-screenshots-check compares them.
import http from 'node:http';
import { expect, test, type Page, type Route } from '@playwright/test';
import { prepCapture } from './capture.js';
import { listenLocal } from './features/feature-helpers.js';
import { DEMO_VERSION_LABEL, mockReadmeDemoApi } from './readme-demo.js';

const PAGES = [
	{
		name: 'overview',
		path: '/',
		ready: (page: Page) => [
			page.getByText('Series').first(),
			page.locator('[data-label="Last run"]').getByRole('button', { name: /\b11:50\b/ }),
			page.getByRole('link', { name: 'Weekend pause', exact: true })
		]
	},
	{
		name: 'activity',
		path: '/activity',
		ready: (page: Page) => [
			page.getByText('Nosferatu (1922)').first(),
			page
				.getByRole('listitem')
				.filter({ hasText: 'Nosferatu (1922)' })
				.getByRole('link', { name: 'Films', exact: true })
		],
		live: true
	},
	{
		name: 'instances',
		path: '/instances',
		ready: (page: Page) => [page.getByText('Films').filter({ visible: true }).first()]
	},
	{
		name: 'automation',
		path: '/automation',
		ready: (page: Page) => [
			page.getByText('Quiet nights').first(),
			page
				.getByRole('row')
				.filter({ hasText: 'Weekend pause' })
				.getByRole('link', { name: 'Music', exact: true })
		]
	},
	{
		name: 'connections',
		path: '/connections',
		ready: (page: Page) => [
			page.getByRole('heading', { level: 1 }),
			page.getByText('2 linked', { exact: true })
		]
	},
	{
		name: 'system',
		path: '/system',
		ready: (page: Page) => [page.locator('[data-field="history_retention_days"]')]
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
	await new Promise<void>((resolve) => {
		server.close(() => {
			resolve();
		});
		server.closeAllConnections();
	});
});

/**
 * Register the catch-all and demo API mocks on `page`, recording each rejected request with the
 * handler (`guard` or `catch-all`) that aborted it.
 */
async function setupReadmeDemoApi(page: Page): Promise<string[]> {
	const unmockedRequests: string[] = [];
	const rejectApiRequest = (source: 'catch-all' | 'guard') => (route: Route) => {
		const request = route.request();
		unmockedRequests.push(`${source}: ${request.method()} ${new URL(request.url()).pathname}`);
		return route.abort();
	};
	// The catch-all handles requests allowed by the guard that no mock answers.
	await page.route((url) => url.pathname.startsWith('/api/'), rejectApiRequest('catch-all'));
	await mockReadmeDemoApi(page, streamPort, rejectApiRequest('guard'));
	return unmockedRequests;
}

test('README API rejects a prefix match and an unexpected method', async ({ page }) => {
	const unmockedRequests = await setupReadmeDemoApi(page);
	const response = await page.goto('/api/v1/events?page_size=1');
	expect(response?.status()).toBe(200);
	for (const request of [
		{ method: 'GET', path: '/api/v1/events-export' },
		{ method: 'POST', path: '/api/v1/events' }
	]) {
		const result = await page.evaluate(({ method, path }) => {
			return fetch(path, { method }).then(
				(response) => response.status,
				() => 'aborted'
			);
		}, request);
		expect(result).toBe('aborted');
	}
	expect(unmockedRequests).toEqual([
		'guard: GET /api/v1/events-export',
		'guard: POST /api/v1/events'
	]);
});

for (const target of PAGES) {
	for (const scheme of SCHEMES) {
		test(`${target.name} ${scheme}`, async ({ page, baseURL }) => {
			await page
				.context()
				.addCookies([{ name: 'PARAGLIDE_LOCALE', value: 'en', url: baseURL ?? '' }]);
			await page.emulateMedia({ colorScheme: scheme, reducedMotion: 'reduce' });
			const unmockedRequests = await setupReadmeDemoApi(page);
			try {
				await prepCapture(page, target.path);
				await page.addStyleTag({
					content: 'img[src*="/logos/"], img[src^="logos/"] { visibility: hidden; }'
				});
				for (const locator of target.ready(page)) {
					await expect(locator).toBeVisible();
				}
				if ('live' in target) {
					await expect(page.getByText('Connected', { exact: true })).toBeVisible();
				}
				const sidebar = page.getByRole('complementary', { name: 'SnatchArr', exact: true });
				await expect(sidebar.getByTestId('shell-version')).toHaveText(DEMO_VERSION_LABEL);
				await expect(page.locator('[aria-busy="true"]')).toHaveCount(0);
				await expect(page).toHaveScreenshot(`${target.name}-${scheme}.png`);
			} finally {
				expect(unmockedRequests, `Unmocked API requests: ${unmockedRequests.join(', ')}`).toEqual(
					[]
				);
			}
		});
	}
}
