// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

// covers: #1359

import http from 'node:http';
import { expect, test, type Page } from '@playwright/test';
import { listenStub, type StubHandle } from './feature-helpers.js';
import { createRow, deleteRows, signIn, uniqueSuffix } from './layout-fixtures.js';

const REQUEST_TIMEOUT_MS = 10_000;
const ARR_API_KEYS = {
	sonarr: 'fake-sonarr-key-0123456789',
	whisparr_v2: 'fake-whisparr-key-0123456789'
};
const SEERR_API_KEY = 'fake-seerr-key-123456';

const SEERR_REQUESTS = {
	pageInfo: { pages: 1, results: 2 },
	results: [
		{
			id: 101,
			type: 'tv',
			status: 2,
			is4k: false,
			serverId: 1,
			createdAt: '2026-01-01T00:00:00.000Z',
			requestedBy: { displayName: 'E2E Sonarr User' },
			media: { id: 501, mediaType: 'tv', tmdbId: 5001, tvdbId: 1234, status: 3 }
		},
		{
			id: 102,
			type: 'tv',
			status: 2,
			is4k: false,
			serverId: 999,
			createdAt: '2026-01-02T00:00:00.000Z',
			requestedBy: { displayName: 'E2E Whisparr User' },
			media: { id: 502, mediaType: 'tv', tmdbId: 5002, tvdbId: 2345, status: 3 }
		}
	]
};

interface ArrStub extends StubHandle {
	requests: string[];
}

// Starts an *arr stub that records external-id lookups for one instance.
async function startArrStub(): Promise<ArrStub> {
	const requests: string[] = [];
	const server = http.createServer((req, res) => {
		const requestURL = new URL(req.url ?? '/', 'http://127.0.0.1');
		requests.push(requestURL.pathname + requestURL.search);
		res.setHeader('Content-Type', 'application/json');
		if (requestURL.pathname.endsWith('/api/v3/series')) {
			res.end(JSON.stringify([{ id: 42 }]));
			return;
		}
		res.writeHead(404);
		res.end('{}');
	});
	const handle = await listenStub(server);
	return { ...handle, requests };
}

// Starts a Seerr stub with one Sonarr server and two approved TV requests.
async function startSeerrStub(sonarrURL: string): Promise<StubHandle> {
	const sonarr = new URL(sonarrURL);
	const server = http.createServer((req, res) => {
		const path = new URL(req.url ?? '/', 'http://127.0.0.1').pathname;
		res.setHeader('Content-Type', 'application/json');
		if (req.headers['x-api-key'] !== SEERR_API_KEY) {
			res.writeHead(401);
			res.end('{}');
			return;
		}
		if (path === '/api/v1/settings/sonarr') {
			res.end(
				JSON.stringify([
					{
						id: 1,
						name: 'e2e-sonarr',
						hostname: sonarr.hostname,
						port: Number(sonarr.port),
						useSsl: false,
						baseUrl: sonarr.pathname,
						apiKey: ARR_API_KEYS.sonarr,
						is4k: false,
						isDefault: false
					}
				])
			);
			return;
		}
		if (path === '/api/v1/settings/radarr') {
			res.end('[]');
			return;
		}
		if (path === '/api/v1/request') {
			res.end(JSON.stringify(SEERR_REQUESTS));
			return;
		}
		if (path === '/api/v1/tv/5001') {
			res.end(JSON.stringify({ name: 'E2E Sonarr Show' }));
			return;
		}
		if (path === '/api/v1/tv/5002') {
			res.end(JSON.stringify({ name: 'E2E Whisparr Show' }));
			return;
		}
		res.writeHead(404);
		res.end('{}');
	});
	return listenStub(server);
}

// Creates one instance on the shared arr stub without invoking a credential probe endpoint.
async function createInstance(
	page: Page,
	csrf: string,
	name: string,
	kind: 'sonarr' | 'whisparr_v2',
	baseURL: string,
	apiKey: string
): Promise<string> {
	return createRow(page, csrf, 'instances', {
		kind,
		name,
		base_url: baseURL,
		api_key: apiKey,
		enabled: true
	});
}

// Creates the Seerr link used by the served sync operation.
async function createSeerrLink(
	page: Page,
	csrf: string,
	name: string,
	baseURL: string,
	fallbackID: string
): Promise<string> {
	const response = await page.request.post('/api/v1/seerr', {
		headers: { 'X-CSRF-Token': csrf },
		data: {
			name,
			base_url: baseURL,
			api_key: SEERR_API_KEY,
			enabled: true,
			sonarr_instance_id: fallbackID
		},
		timeout: REQUEST_TIMEOUT_MS
	});
	expect(response.status()).toBe(201);
	return ((await response.json()) as { id: string }).id;
}

// Deletes the Seerr link and ignores only the already-cleaned 404 response.
async function deleteSeerrLink(page: Page, csrf: string, linkID: string): Promise<void> {
	const response = await page.request.delete(`/api/v1/seerr/${linkID}`, {
		headers: { 'X-CSRF-Token': csrf },
		timeout: REQUEST_TIMEOUT_MS
	});
	expect([204, 404]).toContain(response.status());
}

// Run one sync on the link and assert that only the Sonarr instance resolved its request.
async function checkSync(page: Page, csrf: string, linkID: string): Promise<void> {
	const response = await page.request.post(`/api/v1/seerr/${linkID}/sync`, {
		headers: { 'X-CSRF-Token': csrf },
		timeout: REQUEST_TIMEOUT_MS
	});
	expect(response.status()).toBe(200);
	const result = (await response.json()) as {
		seen: number;
		resolved: number;
		unresolved: number;
	};
	expect(result.seen).toBe(2);
	expect(result.resolved).toBe(1);
	expect(result.unresolved).toBe(1);
}

// Attempt every cleanup step and append each failure after any test body error.
async function cleanupSeerrTest(
	page: Page,
	csrf: string,
	linkID: string | undefined,
	instanceIDs: readonly string[],
	stubs: readonly StubHandle[],
	errors: unknown[]
): Promise<void> {
	if (linkID) {
		try {
			await deleteSeerrLink(page, csrf, linkID);
		} catch (error) {
			errors.push(error);
		}
	}
	try {
		await deleteRows(page, csrf, 'instances', instanceIDs);
	} catch (error) {
		errors.push(error);
	}
	for (const stub of stubs) {
		try {
			await stub.close();
		} catch (error) {
			errors.push(error);
		}
	}
}

// Verify resolution and preserve body, partial-startup and cleanup failures together.
test('1359: a TVDB Seerr request skips Whisparr v2 and queries Sonarr', async ({ page }) => {
	test.setTimeout(60_000);
	const suffix = uniqueSuffix();
	let csrf = '';
	let linkID: string | undefined;
	const instanceIDs: string[] = [];
	const stubs: StubHandle[] = [];
	const errors: unknown[] = [];
	const sonarr = await startArrStub();
	try {
		stubs.push(sonarr);
		const whisparr = await startArrStub();
		stubs.push(whisparr);
		const seerr = await startSeerrStub(sonarr.url);
		stubs.push(seerr);
		csrf = await signIn(page);
		for (const [kind, stub, apiKey] of [
			['sonarr', sonarr, ARR_API_KEYS.sonarr],
			['whisparr_v2', whisparr, ARR_API_KEYS.whisparr_v2]
		] as const) {
			instanceIDs.push(
				await createInstance(page, csrf, `e2e-1359-${kind}-${suffix}`, kind, stub.url, apiKey)
			);
		}
		linkID = await createSeerrLink(
			page,
			csrf,
			`e2e-1359-seerr-${suffix}`,
			seerr.url,
			instanceIDs[1]
		);
		await checkSync(page, csrf, linkID);
		expect(sonarr.requests).toContain('/api/v3/series?tvdbId=1234');
		expect(sonarr.requests).not.toContain('/api/v3/series?tvdbId=2345');
		expect(whisparr.requests).not.toContain('/api/v3/series?tvdbId=1234');
		expect(whisparr.requests).not.toContain('/api/v3/series?tvdbId=2345');
	} catch (error) {
		errors.push(error);
	} finally {
		await cleanupSeerrTest(page, csrf, linkID, instanceIDs, stubs, errors);
	}
	if (errors.length === 0) return;
	throw errors.length === 1
		? errors[0]
		: new AggregateError(errors, 'Seerr test and cleanup failed');
});
