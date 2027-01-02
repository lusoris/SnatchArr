// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

// Shared helpers for e2e feature tests (auth, MCP toggling, stub servers, proxy auth).
// Not a test file: the features project matches `*.test.ts` only.
import type http from 'node:http';
import type net from 'node:net';
import { expect, type Page } from '@playwright/test';

export interface StubHandle {
	url: string;
	close: () => Promise<void>;
}

// Run use, then always run close. Either rejection rejects; close's error wins if both reject.
export async function useThenClose(
	close: () => Promise<void>,
	use: () => Promise<void>
): Promise<void> {
	const [used] = await Promise.allSettled([Promise.resolve().then(use)]);
	await close();
	if (used.status === 'rejected') throw used.reason;
}

// Switches the MCP route on in runtime settings when it is off. mcp-sweep.test.ts also switches
// it on and leaves it on; restoring the flag afterwards would race with that project, which runs
// beside the feature tests.
export async function enableMcp(page: Page, csrf: string): Promise<void> {
	const settingsRes = await page.request.get('/api/v1/settings');
	expect(settingsRes.ok()).toBeTruthy();
	const settings = (await settingsRes.json()) as Record<string, unknown>;
	if (settings.llm_enabled) return;
	settings.llm_enabled = true;
	const putRes = await page.request.put('/api/v1/settings', {
		data: settings,
		headers: { 'X-CSRF-Token': csrf }
	});
	expect(putRes.ok()).toBeTruthy();
}

/**
 * Bind a server to 127.0.0.1:0, resolve its assigned port on listening, or reject on error or when
 * `timeout` milliseconds pass first (default 10000).
 */
export function listenLocal(server: net.Server, port = 0, timeout = 10_000): Promise<number> {
	return new Promise<number>((resolve, reject) => {
		// Handle successful server bind by clearing the deadline and resolving the assigned port.
		const onListening = () => {
			clearTimeout(timer);
			server.off('error', onError);
			const addr = server.address() as net.AddressInfo;
			resolve(addr.port);
		};
		// Handle server bind failure by clearing the deadline and rejecting with the error.
		const onError = (err: Error) => {
			clearTimeout(timer);
			server.off('listening', onListening);
			reject(err);
		};
		const timer = setTimeout(() => {
			server.off('listening', onListening);
			server.off('error', onError);
			const message = `listenLocal timed out after ${timeout}ms`;
			try {
				server.close();
			} catch (closeErr) {
				reject(new Error(message, { cause: closeErr }));
				return;
			}
			reject(new Error(message));
		}, timeout);
		server.once('listening', onListening);
		server.once('error', onError);
		try {
			server.listen(port, '127.0.0.1');
		} catch (err) {
			clearTimeout(timer);
			server.off('listening', onListening);
			server.off('error', onError);
			// A thrown non-Error value is wrapped so the promise always rejects with an Error.
			reject(err instanceof Error ? err : new Error(`listenLocal: listen threw ${String(err)}`));
		}
	});
}

// Bind an HTTP server to 127.0.0.1:0 via listenLocal and return its URL and close handle.
export async function listenStub(server: http.Server, path = ''): Promise<StubHandle> {
	const port = await listenLocal(server);
	const suffix = path && !path.startsWith('/') ? `/${path}` : path;
	// Close the server and resolve once all connections terminate.
	const close = () =>
		new Promise<void>((resolve, reject) => {
			server.close((err?: Error) => {
				if (err) {
					reject(err instanceof Error ? err : new Error(String(err)));
				} else {
					resolve();
				}
			});
		});
	return {
		url: `http://127.0.0.1:${port}${suffix}`,
		close
	};
}

export const proxySecret = process.env.SNATCHARR_E2E_PROXY_SECRET ?? '';
export const proxyUserHeader = process.env.SNATCHARR_E2E_PROXY_HEADER ?? 'Remote-User';
export const proxyGroupsHeader =
	process.env.SNATCHARR_E2E_PROXY_GROUPS_HEADER ?? 'X-authentik-groups';
export const proxySecretHeader =
	process.env.SNATCHARR_E2E_PROXY_SECRET_HEADER ?? 'X-SnatchArr-Proxy-Secret';

// Build HTTP headers for proxy authentication tests.
export function proxyHeaders(
	user: string,
	groups: string,
	secret = proxySecret
): Record<string, string> {
	return {
		[proxyUserHeader]: user,
		[proxyGroupsHeader]: groups,
		[proxySecretHeader]: secret
	};
}
