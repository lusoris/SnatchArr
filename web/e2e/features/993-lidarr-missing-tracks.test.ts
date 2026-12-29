// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

// covers: #993

import http from 'node:http';
import { expect, test, type Page } from '@playwright/test';
import { createRow, deleteRows, signIn, uniqueSuffix } from './layout-fixtures.js';
import { listenStub, type StubHandle } from './feature-helpers.js';

const REQUEST_TIMEOUT_MS = 10_000;
const MISSING_TRACKS =
	'One or more tracks expected in this release were not imported or missing from the release';

interface DeleteRecord {
	blocklist: boolean;
	removeFromClient: boolean;
	skipRedownload: boolean;
}

interface LidarrStub {
	stub: StubHandle;
	deletes: DeleteRecord[];
	commands: string[];
}

// Write a JSON response with the content type expected from a *arr API.
function writeJson(res: http.ServerResponse, value: unknown): void {
	res.writeHead(200, { 'Content-Type': 'application/json' });
	res.end(JSON.stringify(value));
}

const LIDARR_QUEUE_RESPONSE = {
	page: 1,
	pageSize: 200,
	totalRecords: 1,
	records: [
		{
			id: 1,
			downloadId: 'lidarr-993-download',
			title: 'Foreign.Album.Release',
			status: 'warning',
			trackedDownloadStatus: 'warning',
			trackedDownloadState: 'importPending',
			protocol: 'usenet',
			size: 1000,
			sizeleft: 0,
			added: '2020-01-01T00:00:00Z',
			albumId: 88,
			artistId: 77,
			album: { id: 88, monitored: true },
			artist: { id: 77, monitored: true },
			statusMessages: [{ title: 'Foreign.Album.Release', messages: [MISSING_TRACKS] }]
		}
	]
};

// Fully mapped and rejection-free: a fixable queue message could import this file.
const LIDARR_IMPORT_CANDIDATE = {
	id: 1,
	path: '/downloads/Foreign.Album.Release/01-track.flac',
	name: '01-track.flac',
	size: 1000,
	downloadId: 'lidarr-993-download',
	artist: { id: 77 },
	album: { id: 88 },
	albumReleaseId: 89,
	tracks: [{ id: 99 }],
	quality: { quality: { id: 4, name: 'FLAC' } },
	rejections: []
};

// The queue is empty once the stub has accepted a removal.
function queueAfter(removals: number): object {
	if (removals === 0) return LIDARR_QUEUE_RESPONSE;
	return { ...LIDARR_QUEUE_RESPONSE, totalRecords: 0, records: [] };
}

// Start a Lidarr-shaped queue stub that records removals and commands.
async function startLidarrStub(): Promise<LidarrStub> {
	const deletes: DeleteRecord[] = [];
	const commands: string[] = [];
	const server = http.createServer((req, res) => {
		const url = new URL(req.url ?? '/', 'http://127.0.0.1');
		if (req.method === 'GET' && url.pathname === '/api/v1/queue') {
			writeJson(res, queueAfter(deletes.length));
			return;
		}
		if (req.method === 'GET' && url.pathname === '/api/v1/manualimport') {
			writeJson(res, [LIDARR_IMPORT_CANDIDATE]);
			return;
		}
		if (req.method === 'DELETE' && url.pathname === '/api/v1/queue/1') {
			deletes.push({
				blocklist: url.searchParams.get('blocklist') === 'true',
				removeFromClient: url.searchParams.get('removeFromClient') === 'true',
				skipRedownload: url.searchParams.get('skipRedownload') === 'true'
			});
			res.writeHead(200);
			res.end();
			return;
		}
		if (req.method === 'POST' && url.pathname === '/api/v1/command') {
			let raw = '';
			req.on('data', (chunk: Buffer) => {
				raw += chunk.toString();
			});
			req.on('end', () => {
				const body = JSON.parse(raw) as { name?: string };
				commands.push(body.name ?? '');
				writeJson(res, { id: 1, name: body.name, status: 'queued' });
			});
			return;
		}
		res.writeHead(404);
		res.end();
	});
	return { stub: await listenStub(server), deletes, commands };
}

// Save the queue policy with no grace period and an acting import_broken rule.
async function setBrokenPolicy(page: Page, csrf: string, instanceId: string): Promise<void> {
	const url = `/api/v1/instances/${instanceId}/queue-policy`;
	const getRes = await page.request.get(url, { timeout: REQUEST_TIMEOUT_MS });
	expect(getRes.status()).toBe(200);
	const policy = (await getRes.json()) as {
		enabled: boolean;
		grace_seconds: number;
		rules: Record<string, unknown>;
	};
	policy.enabled = true;
	policy.grace_seconds = 0;
	policy.rules.import_broken = { mode: 'act', threshold: 1, blocklist: true };
	const putRes = await page.request.put(url, {
		headers: { 'X-CSRF-Token': csrf },
		data: policy,
		timeout: REQUEST_TIMEOUT_MS
	});
	expect(putRes.status()).toBe(200);
}

// 993: the broken Lidarr missing-track message is removed and never force-imported.
test('993: Lidarr missing tracks are blocklisted without a ManualImport command', async ({
	page
}) => {
	const csrf = await signIn(page);
	const suffix = uniqueSuffix();
	const fake = await startLidarrStub();
	let instanceId = '';
	const errors: unknown[] = [];
	try {
		instanceId = await createRow(page, csrf, 'instances', {
			name: `e2e-993-lidarr-${suffix}`,
			kind: 'lidarr',
			base_url: fake.stub.url,
			api_key: 'fake-api-key-0123456789',
			enabled: true
		});
		await setBrokenPolicy(page, csrf, instanceId);
		const sweep = await page.request.post(`/api/v1/instances/${instanceId}/queue/sweep`, {
			headers: { 'X-CSRF-Token': csrf },
			timeout: REQUEST_TIMEOUT_MS
		});
		expect(sweep.status()).toBe(204);
		expect(fake.deletes).toEqual([
			{ blocklist: true, removeFromClient: true, skipRedownload: false }
		]);
		expect(fake.commands).not.toContain('ManualImport');
	} catch (err) {
		errors.push(err);
	} finally {
		try {
			if (instanceId) await deleteRows(page, csrf, 'instances', [instanceId]);
		} catch (err) {
			errors.push(err);
		}
		try {
			await fake.stub.close();
		} catch (err) {
			errors.push(err);
		}
	}
	if (errors.length > 0) throw errors[0];
});
