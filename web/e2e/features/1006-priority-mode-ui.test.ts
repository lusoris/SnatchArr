// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

// covers: #1006

import http from 'node:http';
import { expect, test } from '@playwright/test';
import { listenStub, type StubHandle } from './feature-helpers.js';
import { createRow, deleteRows, signIn, uniqueSuffix } from './layout-fixtures.js';

const REQUEST_TIMEOUT_MS = 10_000;

interface ClientStub extends StubHandle {
	methods: string[];
}

// Start a read-only SABnzbd-shaped stub so no priority write can reach a real client.
async function startClientStub(): Promise<ClientStub> {
	const methods: string[] = [];
	const server = http.createServer((req, res) => {
		methods.push(req.method ?? '');
		const mode = new URL(req.url ?? '', 'http://127.0.0.1').searchParams.get('mode');
		const body =
			mode === 'version' ? { version: '4.2.0' } : { queue: { slots: [], paused: false } };
		res.writeHead(200, { 'Content-Type': 'application/json' });
		res.end(JSON.stringify(body));
	});
	return { ...(await listenStub(server)), methods };
}

// Assert the stub received only read requests from observation and plan refreshes.
async function expectReadOnly(stub: ClientStub): Promise<void> {
	await expect
		.poll(() => stub.methods.length, {
			timeout: REQUEST_TIMEOUT_MS,
			intervals: [100, 250, 500]
		})
		.toBeGreaterThan(0);
	expect(stub.methods.length).toBeLessThanOrEqual(200);
	expect(stub.methods.every((method) => method === 'GET' || method === 'HEAD')).toBe(true);
}

test('1006: new clients observe by default and mode changes persist without client writes', async ({
	page
}) => {
	test.setTimeout(75_000);
	const suffix = uniqueSuffix();
	const name = `e2e-1006-sab-${suffix}`;
	const csrf = await signIn(page);
	const stub = await startClientStub();
	let clientId = '';
	try {
		clientId = await createRow(page, csrf, 'download-clients', {
			kind: 'sabnzbd',
			name,
			base_url: stub.url,
			secret: 'fake-sab-api-key',
			enabled: true
		});
		await page.goto('/connections/download-clients', {
			timeout: REQUEST_TIMEOUT_MS,
			waitUntil: 'domcontentloaded'
		});
		const row = page.locator('tbody tr').filter({ hasText: name });
		await expect(row).toBeVisible();
		await row.getByRole('button', { name: /priority plan|prioritätsplan/i }).click();
		const dialog = page.getByRole('dialog');
		await expect(dialog).toBeVisible();
		await expect(dialog).toContainText(
			/no observation yet|noch keine beobachtung|no priority.*planned|keine .*änderungen.*geplant/i
		);
		await dialog.getByRole('button', { name: /^close$|^schließen$/i }).click();

		await row.getByRole('button', { name: /edit|bearbeiten/i }).click();
		const mode = page.locator('#dlclient-priority-mode');
		await expect(mode).toHaveValue('observe');
		await mode.selectOption('act');
		const [putResponse] = await Promise.all([
			page.waitForResponse(
				(res) =>
					res.url().endsWith(`/api/v1/download-clients/${clientId}`) &&
					res.request().method() === 'PUT',
				{ timeout: REQUEST_TIMEOUT_MS }
			),
			page.getByRole('button', { name: /^save$|^speichern$/i }).click()
		]);
		expect(putResponse.status(), await putResponse.text()).toBe(200);
		await page.reload({ timeout: REQUEST_TIMEOUT_MS, waitUntil: 'domcontentloaded' });
		const reloadedRow = page.locator('tbody tr').filter({ hasText: name });
		await reloadedRow.getByRole('button', { name: /edit|bearbeiten/i }).click();
		await expect(page.locator('#dlclient-priority-mode')).toHaveValue('act');
		const stored = await page.request.get(`/api/v1/download-clients/${clientId}`, {
			timeout: REQUEST_TIMEOUT_MS
		});
		expect(stored.status()).toBe(200);
		expect(((await stored.json()) as { priority_mode: string }).priority_mode).toBe('act');
		await expectReadOnly(stub);
	} finally {
		if (clientId) await deleteRows(page, csrf, 'download-clients', [clientId]);
		await stub.close();
	}
});
