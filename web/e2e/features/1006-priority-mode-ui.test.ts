// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

// covers: #1006

import http from 'node:http';
import { expect, test, type Page } from '@playwright/test';
import { listenStub, type StubHandle } from './feature-helpers.js';
import { createRow, deleteRows, signIn, uniqueSuffix } from './layout-fixtures.js';

const REQUEST_TIMEOUT_MS = 10_000;
const RECONCILE_TIMEOUT_MS = 60_000;

interface PriorityPlan {
	mode: string;
	observedAt: string;
}

interface ClientStub extends StubHandle {
	calls: Array<{ method: string; mode: string | null; name: string | null }>;
}

const SAB_QUEUE = {
	queue: {
		paused: false,
		paused_all: false,
		noofslots: 1,
		slots: [
			{
				nzo_id: 'sab-1006-job',
				filename: 'Foreign.Show.S01E01',
				status: 'Queued',
				cat: 'e2e-1006',
				priority: 'Normal',
				index: 0,
				size: '100 MB',
				sizeleft: '100 MB',
				mb: '100',
				mbleft: '100',
				percentage: '0'
			}
		]
	}
};

// Record SABnzbd query actions as well as methods: writes also use GET.
async function startClientStub(): Promise<ClientStub> {
	const calls: ClientStub['calls'] = [];
	const server = http.createServer((req, res) => {
		const params = new URL(req.url ?? '', 'http://127.0.0.1').searchParams;
		const mode = params.get('mode');
		calls.push({ method: req.method ?? '', mode, name: params.get('name') });
		const body = mode === 'version' ? { version: '4.2.0' } : SAB_QUEUE;
		res.writeHead(200, { 'Content-Type': 'application/json' });
		res.end(JSON.stringify(body));
	});
	return { ...(await listenStub(server)), calls };
}

// Allow only known SABnzbd read calls, rejecting every name action and unknown mode.
function expectOnlySabReadCalls(stub: ClientStub): void {
	expect(stub.calls.length).toBeGreaterThan(0);
	expect(stub.calls.length).toBeLessThanOrEqual(200);
	for (const call of stub.calls) {
		const description = `SABnzbd call ${JSON.stringify(call)}`;
		expect(['GET', 'HEAD'], description).toContain(call.method);
		expect(['version', 'queue'], description).toContain(call.mode);
		expect(call.name, description).toBeNull();
	}
}

// Read the latest finished plan; the API answers 404 until the reconciler stored one.
async function readPlan(page: Page, clientId: string): Promise<PriorityPlan | undefined> {
	const res = await page.request.get(`/api/v1/download-clients/${clientId}/priority-plan`, {
		timeout: REQUEST_TIMEOUT_MS
	});
	if (res.status() === 404) return undefined;
	expect(res.status(), await res.text()).toBe(200);
	return (await res.json()) as PriorityPlan;
}

// Wait for a plan in `mode` observed after `after` (server clock) and return its observation time.
async function waitForPlan(
	page: Page,
	clientId: string,
	mode: 'observe' | 'act',
	after = 0
): Promise<number> {
	let observedAt = 0;
	await expect
		.poll(
			async () => {
				const plan = await readPlan(page, clientId);
				if (!plan) return false;
				observedAt = Date.parse(plan.observedAt);
				return plan.mode === mode && observedAt > after;
			},
			{ timeout: RECONCILE_TIMEOUT_MS, intervals: [1_000] }
		)
		.toBe(true);
	return observedAt;
}

// Show the client's plan dialog and close it again.
async function checkPlanDialog(page: Page, name: string): Promise<void> {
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
		/No priority, queue order, pause or resume changes planned\.|Keine Änderungen an Prioritäten, Reihenfolge, Pausen oder Fortsetzungen geplant\./
	);
	await dialog.getByRole('button', { name: /^close$|^schließen$/i }).click();
}

// Switch the client from observe to act in the edit form and verify the stored mode.
async function switchToAct(page: Page, clientId: string, name: string): Promise<void> {
	const row = page.locator('tbody tr').filter({ hasText: name });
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
	await row.getByRole('button', { name: /edit|bearbeiten/i }).click();
	await expect(page.locator('#dlclient-priority-mode')).toHaveValue('act');
	const stored = await page.request.get(`/api/v1/download-clients/${clientId}`, {
		timeout: REQUEST_TIMEOUT_MS
	});
	expect(stored.status()).toBe(200);
	expect(((await stored.json()) as { priority_mode: string }).priority_mode).toBe('act');
}

test('1006: new clients observe by default and mode changes persist without client writes', async ({
	page
}) => {
	test.setTimeout(255_000); // 75 s for the page flow plus three reconciler waits of 60 s.
	const name = `e2e-1006-sab-${uniqueSuffix()}`;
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
		await waitForPlan(page, clientId, 'observe');
		await checkPlanDialog(page, name);
		expectOnlySabReadCalls(stub);

		await switchToAct(page, clientId, name);
		const firstActPlan = await waitForPlan(page, clientId, 'act');
		await waitForPlan(page, clientId, 'act', firstActPlan);
		expectOnlySabReadCalls(stub);
	} finally {
		try {
			if (clientId) await deleteRows(page, csrf, 'download-clients', [clientId]);
		} finally {
			await stub.close();
		}
	}
});
