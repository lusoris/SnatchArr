// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

// covers: #1014

import http from 'node:http';
import { expect, test, type Page } from '@playwright/test';
import { listenStub, type StubHandle } from './feature-helpers.js';
import { createRow, deleteRows, signIn, uniqueSuffix } from './layout-fixtures.js';

const REQUEST_TIMEOUT_MS = 10_000;
const RECONCILE_TIMEOUT_MS = 60_000;
const FAKE_API_KEY = 'fake-api-key-0123456789';

interface PriorityStub extends StubHandle {
	state: { high: string; low: string };
	observations: number;
	writes: Array<{ path: string; hashes: string[] }>;
}

interface DownloadClientRow {
	id: string;
	instance_id?: string;
	kind: string;
	name: string;
	base_url: string;
}

// Record qBittorrent stop and start requests and update the observed torrent state.
function recordPriorityWrite(
	req: http.IncomingMessage,
	res: http.ServerResponse,
	pathname: string,
	state: PriorityStub['state'],
	writes: PriorityStub['writes'],
	highHash: string,
	lowHash: string
): void {
	let raw = '';
	req.on('data', (chunk: Buffer) => {
		raw += chunk.toString();
	});
	req.on('end', () => {
		const hashes = (new URLSearchParams(raw).get('hashes') ?? '').split('|').filter(Boolean);
		writes.push({ path: pathname, hashes });
		if (pathname === '/api/v2/torrents/stop' || pathname === '/api/v2/torrents/start') {
			const nextState = pathname.endsWith('/stop') ? 'stoppedDL' : 'downloading';
			if (hashes.includes(highHash)) state.high = nextState;
			if (hashes.includes(lowHash)) state.low = nextState;
		}
		res.end('{}');
	});
}

// Starts a qBittorrent wire stub that exposes two categorized torrents and records writes.
async function startPriorityStub(highCategory: string, lowCategory: string): Promise<PriorityStub> {
	const state = { high: 'queuedDL', low: 'downloading' };
	const writes: Array<{ path: string; hashes: string[] }> = [];
	let observations = 0;
	const highHash = 'a'.repeat(40);
	const lowHash = 'b'.repeat(40);
	const server = http.createServer((req, res) => {
		const url = new URL(req.url ?? '/', 'http://127.0.0.1');
		res.setHeader('Content-Type', 'application/json');
		if (req.method === 'POST' && url.pathname === '/api/v2/auth/login') {
			res.setHeader('Set-Cookie', 'SID=e2e-session');
			res.end('Ok.');
			return;
		}
		if (req.method === 'GET' && url.pathname === '/api/v2/app/preferences') {
			res.end(JSON.stringify({ queueing_enabled: true }));
			return;
		}
		if (req.method === 'GET' && url.pathname === '/api/v2/torrents/info') {
			observations += 1;
			res.end(
				JSON.stringify([
					{ hash: highHash, category: highCategory, state: state.high, priority: 1, added_on: 100 },
					{ hash: lowHash, category: lowCategory, state: state.low, priority: 1, added_on: 200 }
				])
			);
			return;
		}
		if (
			req.method === 'POST' &&
			['/api/v2/torrents/stop', '/api/v2/torrents/start', '/api/v2/torrents/topPrio'].includes(
				url.pathname
			)
		) {
			recordPriorityWrite(req, res, url.pathname, state, writes, highHash, lowHash);
			return;
		}
		res.writeHead(404);
		res.end('{}');
	});
	const handle = await listenStub(server);
	return {
		...handle,
		state,
		writes,
		get observations() {
			return observations;
		}
	};
}

// Starts an *arr discovery stub whose provider points at the qBittorrent stub.
async function startDiscoveryStub(
	qbitURL: string,
	name: string,
	category: string
): Promise<StubHandle> {
	const qbit = new URL(qbitURL);
	const server = http.createServer((_req, res) => {
		res.setHeader('Content-Type', 'application/json');
		res.end(
			JSON.stringify([
				{
					id: 7,
					name,
					implementation: 'QBittorrent',
					implementationName: 'QBittorrent',
					enable: true,
					fields: [
						{ name: 'host', value: qbit.hostname },
						{ name: 'port', value: Number(qbit.port) },
						{ name: 'useSsl', value: false },
						{ name: 'username', value: 'admin' },
						{ name: 'password', value: 'fake-qbit-password' },
						{ name: 'tvCategory', value: category }
					]
				}
			])
		);
	});
	return listenStub(server);
}

// Creates one *arr instance whose served discovery endpoint points at a categorized client.
async function createDiscoveryInstance(
	page: Page,
	csrf: string,
	name: string,
	url: string
): Promise<string> {
	return createRow(page, csrf, 'instances', {
		kind: 'sonarr',
		name,
		base_url: url,
		api_key: FAKE_API_KEY,
		enabled: true
	});
}

// Imports the one client advertised by an *arr discovery endpoint.
async function discover(page: Page, csrf: string, instanceId: string): Promise<void> {
	const response = await page.request.post(
		`/api/v1/instances/${instanceId}/download-clients/discover`,
		{ headers: { 'X-CSRF-Token': csrf }, timeout: REQUEST_TIMEOUT_MS }
	);
	expect(response.status()).toBe(200);
	expect(((await response.json()) as { imported: number }).imported).toBe(1);
}

// Enables act mode on a discovered client without replacing its stored secret.
async function enableAct(page: Page, csrf: string, client: DownloadClientRow): Promise<void> {
	const response = await page.request.put(`/api/v1/download-clients/${client.id}`, {
		headers: { 'X-CSRF-Token': csrf },
		data: {
			kind: client.kind,
			name: client.name,
			base_url: client.base_url,
			instance_id: client.instance_id,
			username: 'admin',
			priority_mode: 'act'
		},
		timeout: REQUEST_TIMEOUT_MS
	});
	expect(response.status()).toBe(200);
}

// Set one instance priority and fail at the write instead of a later reconciliation symptom.
async function setInstancePriority(
	page: Page,
	csrf: string,
	instanceId: string,
	priority: number
): Promise<void> {
	const response = await page.request.put(`/api/v1/instances/${instanceId}/priority`, {
		headers: { 'X-CSRF-Token': csrf },
		data: { download_priority: priority },
		timeout: REQUEST_TIMEOUT_MS
	});
	expect(response.status(), await response.text()).toBe(200);
}

// Waits for enough completed observations to cover a bounded number of reconciler ticks.
async function waitForObservations(stub: PriorityStub, minimum: number): Promise<void> {
	await expect
		.poll(() => stub.observations, {
			timeout: RECONCILE_TIMEOUT_MS,
			intervals: [1_000]
		})
		.toBeGreaterThanOrEqual(minimum);
}

// Deletes created rows and closes every stub even when an assertion fails.
async function cleanup(
	page: Page,
	csrf: string,
	instanceIds: string[],
	clientIds: string[],
	stubs: StubHandle[]
): Promise<void> {
	try {
		if (clientIds.length > 0) await deleteRows(page, csrf, 'download-clients', clientIds);
		if (instanceIds.length > 0) await deleteRows(page, csrf, 'instances', instanceIds);
	} finally {
		await Promise.allSettled(stubs.map((stub) => stub.close()));
	}
}

test('1014: a manual resume releases SnatchArr pause ownership', async ({ page }) => {
	test.setTimeout(180_000);
	const suffix = uniqueSuffix();
	const highCategory = `e2e-1014-high-${suffix}`;
	const lowCategory = `e2e-1014-low-${suffix}`;
	const qbit = await startPriorityStub(highCategory, lowCategory);
	const highDiscovery = await startDiscoveryStub(qbit.url, `e2e-1014-high-${suffix}`, highCategory);
	const lowDiscovery = await startDiscoveryStub(qbit.url, `e2e-1014-low-${suffix}`, lowCategory);
	let csrf = '';
	const instanceIds: string[] = [];
	const clientIds: string[] = [];
	try {
		csrf = await signIn(page);
		instanceIds.push(
			await createDiscoveryInstance(page, csrf, `e2e-1014-high-${suffix}`, highDiscovery.url)
		);
		instanceIds.push(
			await createDiscoveryInstance(page, csrf, `e2e-1014-low-${suffix}`, lowDiscovery.url)
		);
		await setInstancePriority(page, csrf, instanceIds[0], 10);
		await setInstancePriority(page, csrf, instanceIds[1], 90);
		await discover(page, csrf, instanceIds[0]);
		await discover(page, csrf, instanceIds[1]);
		const clientsResponse = await page.request.get('/api/v1/download-clients', {
			timeout: REQUEST_TIMEOUT_MS
		});
		expect(clientsResponse.status()).toBe(200);
		const clients = (await clientsResponse.json()) as DownloadClientRow[];
		for (const client of clients.filter((row) => row.name.endsWith(suffix))) {
			clientIds.push(client.id);
			await enableAct(page, csrf, client);
		}
		expect(clientIds).toHaveLength(2);
		await waitForObservations(qbit, 2);
		const stops = () => qbit.writes.filter((write) => write.path.endsWith('/stop'));
		const starts = () => qbit.writes.filter((write) => write.path.endsWith('/start'));
		expect(stops()).toEqual([{ path: '/api/v2/torrents/stop', hashes: ['b'.repeat(40)] }]);

		const afterPause = qbit.observations;
		qbit.state.high = 'stoppedUP';
		await waitForObservations(qbit, afterPause + 2);
		expect(starts()).toEqual([{ path: '/api/v2/torrents/start', hashes: ['b'.repeat(40)] }]);

		const afterResume = qbit.observations;
		qbit.state.high = 'queuedDL';
		await waitForObservations(qbit, afterResume + 2);
		expect(stops()).toHaveLength(2);
		expect(stops()[1]).toEqual({ path: '/api/v2/torrents/stop', hashes: ['b'.repeat(40)] });

		const afterSecondPause = qbit.observations;
		qbit.state.high = 'stoppedUP';
		qbit.state.low = 'downloading';
		await waitForObservations(qbit, afterSecondPause + 1);

		const afterUserResume = qbit.observations;
		qbit.state.low = 'stoppedDL';
		await waitForObservations(qbit, afterUserResume + 2);
		expect(starts()).toHaveLength(1);
	} finally {
		await cleanup(page, csrf, instanceIds, clientIds, [qbit, highDiscovery, lowDiscovery]);
	}
});
