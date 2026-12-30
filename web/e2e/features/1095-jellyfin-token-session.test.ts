// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

// covers: #1095

import http from 'node:http';
import { expect, test, type Browser } from '@playwright/test';
import { listenLocal, useThenClose } from './feature-helpers.js';
import { requireEnv, uniqueSuffix } from './layout-fixtures.js';

const REQUEST_TIMEOUT_MS = 10_000;
const VALID_TOKEN = 'e2e-jellyfin-valid-token';

interface JellyfinStub {
	requests: string[];
	close: () => Promise<void>;
}

// Start the Jellyfin /Users/Me stub on the port reserved by web-e2e-api.sh.
async function startJellyfinStub(
	port: number,
	memberId: string,
	memberName: string
): Promise<JellyfinStub> {
	const requests: string[] = [];
	const server = http.createServer((req, res) => {
		if (req.method !== 'GET' || req.url !== '/Users/Me') {
			res.writeHead(404).end();
			return;
		}
		const authorization = req.headers.authorization ?? '';
		requests.push(authorization);
		if (!authorization.includes(`Token="${VALID_TOKEN}"`)) {
			res.writeHead(401, { 'Content-Type': 'application/json' }).end('{"message":"Unauthorized"}');
			return;
		}
		res.writeHead(200, { 'Content-Type': 'application/json' }).end(
			JSON.stringify({
				Id: memberId,
				Name: memberName,
				Policy: { IsAdministrator: false, IsDisabled: false }
			})
		);
	});

	await listenLocal(server, port, REQUEST_TIMEOUT_MS);

	// Close the stub and bound the shutdown wait so cleanup cannot hang the test.
	const close = () =>
		new Promise<void>((resolve, reject) => {
			const timer = setTimeout(() => {
				reject(new Error(`Jellyfin stub did not close within ${REQUEST_TIMEOUT_MS}ms`));
			}, REQUEST_TIMEOUT_MS);
			server.close((error) => {
				clearTimeout(timer);
				if (error) reject(new Error('Jellyfin stub did not close cleanly', { cause: error }));
				else resolve();
			});
		});
	return { requests, close };
}

// Bootstrap a fresh API database in an isolated context; leave completed setup untouched.
async function ensureSetupComplete(browser: Browser, baseURL: string): Promise<void> {
	const context = await browser.newContext({ baseURL, storageState: { cookies: [], origins: [] } });
	await useThenClose(
		() => context.close(),
		async () => {
			const status = await context.request.get('/api/v1/auth/setup/status', {
				timeout: REQUEST_TIMEOUT_MS
			});
			expect(status.status()).toBe(200);
			const body = (await status.json()) as { setup_complete: boolean; secret_required: boolean };
			if (body.setup_complete) return;
			expect(body.secret_required).toBe(false);
			const response = await context.request.post('/api/v1/auth/setup', {
				data: { username: 'e2e-jellyfin-admin', password: 'e2e-jellyfin-admin-password' },
				timeout: REQUEST_TIMEOUT_MS
			});
			expect(response.status()).toBe(201);
		}
	);
}

// Start an anonymous context and verify token sign-in creates only the default-role session.
async function assertTokenSession(
	browser: Browser,
	baseURL: string,
	memberName: string
): Promise<void> {
	const storageState = { cookies: [], origins: [] };
	const validContext = await browser.newContext({ baseURL, storageState });
	await useThenClose(
		() => validContext.close(),
		async () => {
			const response = await validContext.request.post('/api/v1/auth/jellyfin', {
				data: { access_token: VALID_TOKEN },
				timeout: REQUEST_TIMEOUT_MS
			});
			expect(response.status()).toBe(200);
			const body = (await response.json()) as { user: { role: string; username: string } };
			expect(body.user.role).toBe('requester');
			expect(body.user.username).toBe(`jf-${memberName}`);
			expect(
				(await validContext.cookies()).some((cookie) => cookie.name === 'snatcharr_session')
			).toBe(true);
		}
	);
}

test('1095: Jellyfin access token starts the default-role session and validates input before upstream', async ({
	browser
}) => {
	const port = Number(requireEnv('SNATCHARR_E2E_JELLYFIN_PORT'));
	const suffix = uniqueSuffix();
	const memberId = `e2e-jellyfin-${suffix}`;
	const memberName = `e2e-jellyfin-${suffix}`;
	const stub = await startJellyfinStub(port, memberId, memberName);
	try {
		const baseURL = requireEnv('SNATCHARR_E2E_API_JELLYFIN');
		await ensureSetupComplete(browser, baseURL);
		const storageState = { cookies: [], origins: [] };
		await assertTokenSession(browser, baseURL, memberName);

		const refusedContext = await browser.newContext({ baseURL, storageState });
		try {
			const response = await refusedContext.request.post('/api/v1/auth/jellyfin', {
				data: { access_token: 'e2e-jellyfin-refused-token' },
				timeout: REQUEST_TIMEOUT_MS
			});
			expect(response.status()).toBe(401);
			expect(response.headers()['content-type']).toContain('application/problem+json');
			expect(
				(await refusedContext.cookies()).some((cookie) => cookie.name === 'snatcharr_session')
			).toBe(false);
		} finally {
			await refusedContext.close();
		}

		const requestsBeforeMixed = stub.requests.length;
		const mixedContext = await browser.newContext({ baseURL, storageState });
		try {
			const response = await mixedContext.request.post('/api/v1/auth/jellyfin', {
				data: { access_token: VALID_TOKEN, password: 'must-not-reach-jellyfin' },
				timeout: REQUEST_TIMEOUT_MS
			});
			expect(response.status()).toBe(400);
			expect(response.headers()['content-type']).toContain('application/problem+json');
			expect(stub.requests).toHaveLength(requestsBeforeMixed);
		} finally {
			await mixedContext.close();
		}
	} finally {
		await stub.close();
	}
});
