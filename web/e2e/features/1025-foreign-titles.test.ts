// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

// covers: #1025 #1149

import http from 'node:http';
import { expect, request, test, type APIResponse } from '@playwright/test';
import { createRow, deleteRows, signIn, uniqueSuffix } from './layout-fixtures.js';
import { listenStub, proxyHeaders, type StubHandle } from './feature-helpers.js';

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
	try {
		const login = await viewer.post('/api/v1/auth/proxy-session', {
			headers: proxyHeaders('e2e-viewer-1025', 'e2e-viewers'),
			timeout: REQUEST_TIMEOUT_MS
		});
		expect(login.status()).toBe(200);
		await expectProblem(await viewer.get(instanceId, { timeout: REQUEST_TIMEOUT_MS }), 403);
	} finally {
		await viewer.dispose();
	}
}

// 1025 and 1149: aliases are language-filtered, admin-only, and use problem documents on errors.
test('1025/1149: foreign titles returns local aliases and validates access and IDs', async ({
	page
}) => {
	const csrf = await signIn(page);
	const suffix = uniqueSuffix();
	const stub = await startSonarrStub();
	const otherStub = await startSonarrStub();
	const instanceIds: string[] = [];
	try {
		const sonarrId = await createRow(page, csrf, 'instances', {
			name: `e2e-1025-sonarr-${suffix}`,
			kind: 'sonarr',
			base_url: stub.url,
			api_key: 'fake-api-key-0123456789',
			enabled: true
		});
		instanceIds.push(sonarrId);
		const adminRes = await page.request.get(foreignTitlesUrl(sonarrId, 7), {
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
		await assertViewerForbidden(foreignTitlesUrl(sonarrId, 7));
		await expectProblem(
			await page.request.get(foreignTitlesUrl(sonarrId, 0), { timeout: REQUEST_TIMEOUT_MS }),
			400
		);
		const otherKindId = await createRow(page, csrf, 'instances', {
			name: `e2e-1025-lidarr-${suffix}`,
			kind: 'lidarr',
			base_url: otherStub.url,
			api_key: 'fake-api-key-0123456789',
			enabled: true
		});
		instanceIds.push(otherKindId);
		await expectProblem(
			await page.request.get(foreignTitlesUrl(otherKindId, 7), { timeout: REQUEST_TIMEOUT_MS }),
			422
		);
	} finally {
		await deleteRows(page, csrf, 'instances', instanceIds);
		await Promise.all([stub.close(), otherStub.close()]);
	}
});
