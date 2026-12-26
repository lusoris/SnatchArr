// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

// covers: #1010

import http from 'node:http';
import { expect, test, type Page } from '@playwright/test';
import { proxyHeaders, proxySecret, listenStub, type StubHandle } from './feature-helpers.js';
import { createRow, deleteRows, signIn, uniqueSuffix } from './layout-fixtures.js';

const REQUEST_TIMEOUT_MS = 10_000;
const PROFILE_RESPONSE = [
	{ id: 1, name: 'Any language', language: { id: -1, name: 'Any' } },
	{ id: 2, name: 'Original language', language: { id: -2, name: 'Original' } },
	{ id: 3, name: 'German only', language: { id: 4, name: 'German' } }
];

// Start a Radarr-shaped stub that serves quality profiles and empty tags.
async function startProfileStub(status = 200): Promise<StubHandle> {
	const server = http.createServer((request, response) => {
		response.writeHead(status, { 'Content-Type': 'application/json' });
		if (status !== 200) {
			response.end(JSON.stringify({ error: 'upstream unavailable' }));
		} else if (request.url?.endsWith('/qualityprofile')) {
			response.end(JSON.stringify(PROFILE_RESPONSE));
		} else {
			response.end('[]');
		}
	});
	return listenStub(server);
}

// Create the Radarr instance row that points at a test-owned HTTP stub.
async function createRadarr(page: Page, csrf: string, baseUrl: string): Promise<string> {
	return createRow(page, csrf, 'instances', {
		kind: 'radarr',
		name: `e2e-1010-${uniqueSuffix()}`,
		base_url: baseUrl,
		api_key: 'fake-api-key-0123456789',
		enabled: true
	});
}

// Open the policy tab and wait for its primary heading.
async function openPolicy(page: Page, instanceId: string): Promise<void> {
	await page.goto(`/instances/${instanceId}/policy`, { timeout: REQUEST_TIMEOUT_MS });
	await expect(page.locator('#policy-title')).toBeVisible({ timeout: REQUEST_TIMEOUT_MS });
}

// Authenticate the current browser context as a viewer through the shared proxy helper.
async function signInAsViewer(page: Page, username: string): Promise<void> {
	if (!proxySecret) throw new Error('SNATCHARR_E2E_PROXY_SECRET unset: run through web-e2e-api.sh');
	const response = await page.request.post('/api/v1/auth/proxy-session', {
		headers: proxyHeaders(username, 'e2e-viewers'),
		timeout: REQUEST_TIMEOUT_MS
	});
	expect(response.status()).toBe(200);
}

test('1010: Radarr policy preflight table shows allowed, original-only and skipped profile results', async ({
	page
}) => {
	const stub = await startProfileStub();
	let csrf = '';
	let instanceId: string | undefined;
	try {
		csrf = await signIn(page);
		instanceId = await createRadarr(page, csrf, stub.url);
		await openPolicy(page, instanceId);
		const table = page.getByRole('table', {
			name: /foreign-title search check|prüfung der fremdtitelsuche/i
		});
		await expect(table).toBeVisible({ timeout: REQUEST_TIMEOUT_MS });
		const anyRow = table.getByRole('row', { name: /Any language/ });
		const originalRow = table.getByRole('row', { name: /Original language/ });
		const fixedRow = table.getByRole('row', { name: /German only/ });
		await expect(anyRow).toContainText(/Allowed|Erlaubt/, { timeout: REQUEST_TIMEOUT_MS });
		await expect(originalRow).toContainText(/Original language only|Nur Originalsprache/, {
			timeout: REQUEST_TIMEOUT_MS
		});
		await expect(fixedRow).toContainText(/Skipped|Übersprungen/, { timeout: REQUEST_TIMEOUT_MS });
	} finally {
		try {
			if (instanceId) await deleteRows(page, csrf, 'instances', [instanceId]);
		} finally {
			await stub.close();
		}
	}
});

test('1010: a viewer gets 403 for foreign-search preflight', async ({ page }) => {
	const stub = await startProfileStub();
	let instanceId: string | undefined;
	try {
		const adminCsrf = await signIn(page);
		instanceId = await createRadarr(page, adminCsrf, stub.url);
		await signInAsViewer(page, `e2e-viewer-1010-${uniqueSuffix()}`);
		const response = await page.request.get(
			`/api/v1/instances/${instanceId}/foreign-search/preflight`,
			{ timeout: REQUEST_TIMEOUT_MS }
		);
		expect(response.status()).toBe(403);
		expect(response.headers()['content-type']).toContain('application/problem+json');
	} finally {
		try {
			if (instanceId) {
				const csrf = await signIn(page);
				await deleteRows(page, csrf, 'instances', [instanceId]);
			}
		} finally {
			await stub.close();
		}
	}
});

test('1010: upstream preflight failure shows an error instead of an empty table', async ({
	page
}) => {
	const stub = await startProfileStub(503);
	let csrf = '';
	let instanceId: string | undefined;
	try {
		csrf = await signIn(page);
		instanceId = await createRadarr(page, csrf, stub.url);
		await openPolicy(page, instanceId);
		const preflightAlert = page
			.locator('p[role="alert"]')
			.filter({ hasText: 'policies: foreign preflight:' });
		await expect(preflightAlert).toHaveCount(1, { timeout: REQUEST_TIMEOUT_MS });
		await expect(preflightAlert).toBeVisible({ timeout: REQUEST_TIMEOUT_MS });
		await expect(
			page.getByRole('table', { name: /foreign-title search check|prüfung der fremdtitelsuche/i })
		).toHaveCount(0, { timeout: REQUEST_TIMEOUT_MS });
		await expect(page.getByText(/No quality profiles|Keine Qualitätsprofile/i)).toHaveCount(0, {
			timeout: REQUEST_TIMEOUT_MS
		});
	} finally {
		try {
			if (instanceId) await deleteRows(page, csrf, 'instances', [instanceId]);
		} finally {
			await stub.close();
		}
	}
});
