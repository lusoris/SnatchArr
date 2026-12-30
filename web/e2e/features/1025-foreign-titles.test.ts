// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

// covers: #1025 #1149

import http from 'node:http';
import { expect, request, test, type APIResponse, type Page } from '@playwright/test';
import { createRow, deleteRows, signIn, uniqueSuffix } from './layout-fixtures.js';
import { listenStub, proxyHeaders, type StubHandle, useThenClose } from './feature-helpers.js';

const REQUEST_TIMEOUT_MS = 10_000;

// Write a JSON response with the content type expected from a *arr API.
function writeJson(res: http.ServerResponse, value: unknown): void {
	res.writeHead(200, { 'Content-Type': 'application/json' });
	res.end(JSON.stringify(value));
}

// Start a Sonarr stub returning aliases in German and in another language.
async function startSonarrStub(): Promise<StubHandle> {
	const server = http.createServer((req, res) => {
		const url = new URL(req.url ?? '/', 'http://127.0.0.1');
		if (req.method === 'GET' && url.pathname === '/api/v3/series/7') {
			writeJson(res, {
				id: 7,
				title: 'Example Show',
				year: 2020,
				originalLanguage: { name: 'English' },
				tvdbId: 12345,
				tmdbId: 67890,
				alternateTitles: [
					{ title: 'Der Titel', seasonNumber: null, sceneSeasonNumber: null },
					{ title: 'Le Titre', seasonNumber: null, sceneSeasonNumber: null }
				]
			});
			return;
		}
		res.writeHead(404);
		res.end();
	});
	return listenStub(server);
}

// Assert that a failed API response is an RFC 9457 problem document.
async function expectProblem(res: APIResponse, status: number): Promise<void> {
	expect(res.status()).toBe(status);
	expect(res.headers()['content-type']).toContain('application/problem+json');
	const body = (await res.json()) as { status?: number };
	expect(body.status).toBe(status);
}

// Create the foreign-title request URL for one instance and item.
function foreignTitlesUrl(instanceId: string, itemId: number): string {
	return `/api/v1/instances/${instanceId}/items/${itemId}/foreign-titles?language=de`;
}

// Sign in through the configured proxy as a viewer and assert the admin-only response.
async function assertViewerForbidden(instanceId: string): Promise<void> {
	const viewer = await request.newContext({ storageState: { cookies: [], origins: [] } });
	await useThenClose(
		() => viewer.dispose(),
		async () => {
			const login = await viewer.post('/api/v1/auth/proxy-session', {
				headers: proxyHeaders('e2e-viewer-1025', 'e2e-viewers'),
				timeout: REQUEST_TIMEOUT_MS
			});
			expect(login.status()).toBe(200);
			await expectProblem(await viewer.get(instanceId, { timeout: REQUEST_TIMEOUT_MS }), 403);
		}
	);
}

// Create one enabled instance on a test-owned stub.
async function createStubInstance(
	page: Page,
	csrf: string,
	kind: 'sonarr' | 'lidarr',
	suffix: string,
	baseUrl: string
): Promise<string> {
	return createRow(page, csrf, 'instances', {
		name: `e2e-1025-${kind}-${suffix}`,
		kind,
		base_url: baseUrl,
		api_key: 'fake-api-key-0123456789',
		enabled: true
	});
}

// Assert the admin result, the viewer denial and the invalid item ID on a Sonarr instance.
async function checkSonarrTitles(page: Page, instanceId: string): Promise<void> {
	const adminRes = await page.request.get(foreignTitlesUrl(instanceId, 7), {
		timeout: REQUEST_TIMEOUT_MS
	});
	expect(adminRes.status()).toBe(200);
	const body = (await adminRes.json()) as {
		language: string;
		titles: Array<{ title: string; source: string }>;
		tvdb: string;
	};
	expect(body.language).toBe('de');
	expect(body.titles).toEqual([{ title: 'Der Titel', source: 'arr' }]);
	expect(body.tvdb).toBe('disabled');
	await assertViewerForbidden(foreignTitlesUrl(instanceId, 7));
	await expectProblem(
		await page.request.get(foreignTitlesUrl(instanceId, 0), { timeout: REQUEST_TIMEOUT_MS }),
		400
	);
}

// 1025 and 1149: aliases are language-filtered, admin-only, and use problem documents on errors.
test('1025/1149: foreign titles returns local aliases and validates access and IDs', async ({
	page
}) => {
	const suffix = uniqueSuffix();
	const stub = await startSonarrStub();
	let otherStub: StubHandle | undefined;
	let csrf = '';
	const instanceIds: string[] = [];
	try {
		csrf = await signIn(page);
		otherStub = await startSonarrStub();
		const sonarrId = await createStubInstance(page, csrf, 'sonarr', suffix, stub.url);
		instanceIds.push(sonarrId);
		await checkSonarrTitles(page, sonarrId);
		const otherKindId = await createStubInstance(page, csrf, 'lidarr', suffix, otherStub.url);
		instanceIds.push(otherKindId);
		await expectProblem(
			await page.request.get(foreignTitlesUrl(otherKindId, 7), { timeout: REQUEST_TIMEOUT_MS }),
			422
		);
	} finally {
		try {
			await deleteRows(page, csrf, 'instances', instanceIds);
		} finally {
			await Promise.all([stub.close(), otherStub?.close()]);
		}
	}
});
