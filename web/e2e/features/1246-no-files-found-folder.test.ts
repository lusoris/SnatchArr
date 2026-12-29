// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

// covers: #1246

import http from 'node:http';
import { expect, test, type Page } from '@playwright/test';
import { createRow, deleteRows, signIn, uniqueSuffix } from './layout-fixtures.js';
import { listenStub, type StubHandle } from './feature-helpers.js';

const REQUEST_TIMEOUT_MS = 10_000;
const OUTPUT_PARENT = '/downloads/';
const OUTPUT_NAME = 'job-1246';
const NO_FILES = 'No files found are eligible for import in /downloads/job-1246';

interface QueueStub {
	stub: StubHandle;
	deletes: number[];
}

// Write a JSON response with the content type expected from a *arr API.
function writeJson(res: http.ServerResponse, value: unknown): void {
	res.writeHead(200, { 'Content-Type': 'application/json' });
	res.end(JSON.stringify(value));
}

// The single queue item: a finished download that failed import with the no-files message.
function blockedRecord(): Record<string, unknown> {
	return {
		id: 1,
		downloadId: 'sonarr-1246-download',
		title: 'Foreign.Show.S01E01',
		status: 'warning',
		trackedDownloadStatus: 'warning',
		trackedDownloadState: 'importPending',
		protocol: 'usenet',
		size: 1000,
		sizeleft: 0,
		added: '2020-01-01T00:00:00Z',
		outputPath: `${OUTPUT_PARENT}${OUTPUT_NAME}`,
		episodeId: 101,
		seriesId: 10,
		episode: { id: 101, monitored: true },
		series: { id: 10, monitored: true },
		statusMessages: [{ title: 'Foreign.Show.S01E01', messages: [NO_FILES] }]
	};
}

// One queue page holding exactly the given records.
function queuePage(records: unknown[]): Record<string, unknown> {
	return { page: 1, pageSize: 200, totalRecords: records.length, records };
}

// Start a Sonarr-shaped stub whose filesystem listing either includes the job folder or does not.
async function startQueueStub(listsJobFolder: boolean): Promise<QueueStub> {
	const deletes: number[] = [];
	const server = http.createServer((req, res) => {
		const url = new URL(req.url ?? '/', 'http://127.0.0.1');
		if (req.method === 'GET' && url.pathname === '/api/v3/queue') {
			// A removed item is gone, so a later sweep cannot delete it again.
			writeJson(res, queuePage(deletes.length > 0 ? [] : [blockedRecord()]));
			return;
		}
		if (req.method === 'GET' && url.pathname === '/api/v3/filesystem') {
			const names = listsJobFolder
				? [{ name: OUTPUT_NAME, path: `${OUTPUT_PARENT}${OUTPUT_NAME}` }]
				: [];
			writeJson(res, { directories: names, files: [] });
			return;
		}
		if (req.method === 'DELETE' && url.pathname === '/api/v3/queue/1') {
			deletes.push(1);
			res.writeHead(200);
			res.end();
			return;
		}
		res.writeHead(404);
		res.end();
	});
	return { stub: await listenStub(server), deletes };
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

// Trigger one bounded queue sweep through the served API.
async function sweep(page: Page, csrf: string, instanceId: string): Promise<void> {
	const res = await page.request.post(`/api/v1/instances/${instanceId}/queue/sweep`, {
		headers: { 'X-CSRF-Token': csrf },
		timeout: REQUEST_TIMEOUT_MS
	});
	expect(res.status()).toBe(204);
}

// Delete any created instances, close all started stubs, and record any errors in order.
async function cleanupQueueTest(
	page: Page,
	csrf: string,
	instanceIds: readonly string[],
	stubs: readonly StubHandle[],
	errors: unknown[]
): Promise<void> {
	if (instanceIds.length > 0) {
		try {
			await deleteRows(page, csrf, 'instances', instanceIds);
		} catch (err) {
			errors.push(err);
		}
	}
	for (const stub of stubs) {
		try {
			await stub.close();
		} catch (err) {
			errors.push(err);
		}
	}
}

// 1246: output visibility decides whether the no-files message may strike or remove.
test('1246: no-files items act only when the parent lists the job folder', async ({ page }) => {
	const csrf = await signIn(page);
	const suffix = uniqueSuffix();
	const stubs: StubHandle[] = [];
	const instanceIds: string[] = [];
	const errors: unknown[] = [];
	try {
		const listed = await startQueueStub(true);
		stubs.push(listed.stub);
		const missing = await startQueueStub(false);
		stubs.push(missing.stub);
		for (const [label, stub] of [
			['listed', listed],
			['missing', missing]
		] as const) {
			instanceIds.push(
				await createRow(page, csrf, 'instances', {
					name: `e2e-1246-${label}-${suffix}`,
					kind: 'sonarr',
					base_url: stub.stub.url,
					api_key: 'fake-api-key-0123456789',
					enabled: true
				})
			);
		}
		for (const instanceId of instanceIds) await setBrokenPolicy(page, csrf, instanceId);
		for (const instanceId of instanceIds) await sweep(page, csrf, instanceId);
		const listedStrikes = await page.request.get(
			`/api/v1/instances/${instanceIds[0]}/queue-strikes`,
			{ timeout: REQUEST_TIMEOUT_MS }
		);
		const missingStrikes = await page.request.get(
			`/api/v1/instances/${instanceIds[1]}/queue-strikes`,
			{ timeout: REQUEST_TIMEOUT_MS }
		);
		expect(listedStrikes.status()).toBe(200);
		expect(missingStrikes.status()).toBe(200);
		expect(listed.deletes).toEqual([1]);
		expect((await missingStrikes.json()).length).toBe(0);
		expect(missing.deletes).toEqual([]);
	} catch (err) {
		errors.push(err);
	} finally {
		await cleanupQueueTest(page, csrf, instanceIds, stubs, errors);
	}
	if (errors.length > 0) throw errors[0];
});
