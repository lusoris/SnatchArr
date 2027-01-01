// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

// covers: #1356
// covers: 4e0c9ce6a4da1837dd0f5a2d6098ca0a8bb4f696

import {
	expect,
	request,
	test,
	type APIRequestContext,
	type APIResponse,
	type Page
} from '@playwright/test';
import { proxyHeaders, proxySecret, useThenClose } from './feature-helpers.js';
import { createInstance, deleteRows, signIn, uniqueSuffix } from './layout-fixtures.js';

const REQUEST_TIMEOUT_MS = 10_000;
const MODULE_ID = 'library_processing';

interface RuleInput {
	scope: 'library' | 'item_override';
	instance_id: string;
	root_path?: string;
	item_id?: string;
	rule: { track: { languages: string[] } };
}

interface StoredRule extends RuleInput {
	id: string;
}

// Read the module state before changing it so the test can restore the original state.
async function getModule(
	page: Page
): Promise<{ enabled: boolean; config: Record<string, unknown> }> {
	const res = await page.request.get(`/api/v1/system/modules/${MODULE_ID}`, {
		timeout: REQUEST_TIMEOUT_MS
	});
	expect(res.status(), await res.text()).toBe(200);
	return (await res.json()) as { enabled: boolean; config: Record<string, unknown> };
}

// Change the module state through the served admin API with its current configuration.
async function setModule(page: Page, csrf: string, enabled: boolean): Promise<void> {
	const current = await getModule(page);
	const res = await page.request.put(`/api/v1/system/modules/${MODULE_ID}`, {
		headers: { 'X-CSRF-Token': csrf },
		data: { enabled, config: current.config },
		timeout: REQUEST_TIMEOUT_MS
	});
	expect(res.status(), await res.text()).toBe(200);
}

// Enable the optional module through the same Modules tab that exposes its rules editor.
async function enableModuleInUi(page: Page): Promise<void> {
	await page.goto('/system?tab=modules', {
		timeout: REQUEST_TIMEOUT_MS,
		waitUntil: 'domcontentloaded'
	});
	const row = page.locator('tbody tr').filter({ hasText: MODULE_ID });
	await expect(row).toBeVisible();
	const [response] = await Promise.all([
		page.waitForResponse(
			(res) =>
				res.url().endsWith(`/api/v1/system/modules/${MODULE_ID}`) &&
				res.request().method() === 'PUT',
			{ timeout: REQUEST_TIMEOUT_MS }
		),
		row.getByRole('button', { name: /^enable$|^aktivieren$/i }).click()
	]);
	expect(response.status(), await response.text()).toBe(200);
}

// Build a rule document accepted by both the UI editor and the OpenAPI payload.
function ruleDocument(input: RuleInput, languages: string[]): string {
	return JSON.stringify({ ...input, rule: { track: { languages } } }, null, 2);
}

// Create a rule through the UI and return the stored rule ID from the POST response.
async function importRule(page: Page, input: RuleInput): Promise<string> {
	const document = page.locator('#modules-rules-document');
	await document.fill(ruleDocument(input, input.rule.track.languages));
	const [response] = await Promise.all([
		page.waitForResponse(
			(res) =>
				res.url().endsWith('/api/v1/library-processing/rules') && res.request().method() === 'POST',
			{ timeout: REQUEST_TIMEOUT_MS }
		),
		page.getByRole('button', { name: /import rule|regel importieren/i }).click()
	]);
	expect(response.status(), await response.text()).toBe(201);
	return ((await response.json()) as { id: string }).id;
}

// Edit the imported rule through the UI and verify the persisted API representation.
async function editGeneralRule(page: Page, input: RuleInput): Promise<string> {
	const id = await importRule(page, input);
	await expect(page.locator('#modules-rules-select')).toHaveValue(id);
	await page
		.getByRole('button', { name: /export selected rule|ausgewählte regel exportieren/i })
		.click();
	await page.locator('#modules-rules-document').fill(ruleDocument(input, ['de']));
	const [response] = await Promise.all([
		page.waitForResponse(
			(res) =>
				res.url().endsWith(`/api/v1/library-processing/rules/${id}`) &&
				res.request().method() === 'PUT',
			{ timeout: REQUEST_TIMEOUT_MS }
		),
		page.getByRole('button', { name: /save changes|änderungen speichern/i }).click()
	]);
	expect(response.status(), await response.text()).toBe(200);
	const stored = await page.request.get(`/api/v1/library-processing/rules/${id}`, {
		timeout: REQUEST_TIMEOUT_MS
	});
	expect(stored.status()).toBe(200);
	expect(((await stored.json()) as StoredRule).rule.track.languages).toEqual(['de']);
	return id;
}

// Delete one rule, accepting 404 so cleanup remains retry-safe.
async function deleteRule(page: Page, csrf: string, id: string): Promise<void> {
	const res = await page.request.delete(`/api/v1/library-processing/rules/${id}`, {
		headers: { 'X-CSRF-Token': csrf },
		timeout: REQUEST_TIMEOUT_MS
	});
	expect([204, 404], `delete rule ${id}`).toContain(res.status());
}

// Assert an RFC 9457 problem response from an admin-only rule endpoint.
function expectProblem(res: APIResponse, status: number): void {
	expect(res.status()).toBe(status);
	expect(res.headers()['content-type']).toContain('application/problem+json');
}

// Sign a separate viewer context through the configured proxy-session fixture.
async function loginViewer(context: APIRequestContext, username: string): Promise<string> {
	expect(proxySecret, 'SNATCHARR_E2E_PROXY_SECRET unset: run through web-e2e-api.sh').not.toBe('');
	const login = await context.post('/api/v1/auth/proxy-session', {
		headers: proxyHeaders(username, 'e2e-viewers'),
		timeout: REQUEST_TIMEOUT_MS
	});
	expect(login.status(), await login.text()).toBe(200);
	return ((await login.json()) as { csrf_token: string }).csrf_token;
}

// Create the specific rule, verify the duplicate conflict, and return its ID.
async function createSpecificRule(page: Page, csrf: string, input: RuleInput): Promise<string> {
	const created = await page.request.post('/api/v1/library-processing/rules', {
		headers: { 'X-CSRF-Token': csrf },
		data: input,
		timeout: REQUEST_TIMEOUT_MS
	});
	expect(created.status(), await created.text()).toBe(201);
	const id = ((await created.json()) as { id: string }).id;
	const duplicate = await page.request.post('/api/v1/library-processing/rules', {
		headers: { 'X-CSRF-Token': csrf },
		data: input,
		timeout: REQUEST_TIMEOUT_MS
	});
	expectProblem(duplicate, 409);
	return id;
}

// Resolve one item target and assert the winning rule ID and provenance scope.
async function expectResolved(
	page: Page,
	instanceId: string,
	itemId: string,
	rootPath: string,
	id: string,
	scope: string
): Promise<void> {
	const url = `/api/v1/library-processing/resolve?instance_id=${instanceId}&item_id=${encodeURIComponent(itemId)}&root_path=${encodeURIComponent(rootPath)}`;
	const res = await page.request.get(url, { timeout: REQUEST_TIMEOUT_MS });
	expect(res.status()).toBe(200);
	expect(await res.json()).toMatchObject({ rule_id: id, scope });
}

// Verify that a proxy-authenticated viewer cannot create a rule.
async function expectViewerDenied(page: Page, suffix: string, input: RuleInput): Promise<void> {
	const context = await request.newContext({ storageState: { cookies: [], origins: [] } });
	await useThenClose(
		() => context.dispose(),
		async () => {
			const csrf = await loginViewer(context, `e2e-viewer-1356-${suffix}`);
			const res = await context.post('/api/v1/library-processing/rules', {
				headers: { 'X-CSRF-Token': csrf },
				data: { ...input, item_id: `${input.item_id}-viewer` },
				timeout: REQUEST_TIMEOUT_MS
			});
			expectProblem(res, 403);
		}
	);
}

// Run every cleanup step even when an earlier one throws, then surface all failures.
async function runCleanup(steps: Array<() => Promise<void>>): Promise<void> {
	const failures: unknown[] = [];
	for (const step of steps) {
		try {
			await step();
		} catch (error) {
			failures.push(error);
		}
	}
	if (failures.length === 0) return;
	throw new AggregateError(failures, failures.map(String).join('\n'));
}

// Remove what the test created (empty ids were never created) and restore a module state that was read.
async function removeFixtures(
	page: Page,
	csrf: string,
	ruleIds: string[],
	instanceId: string,
	originalEnabled: boolean | undefined
): Promise<void> {
	const steps = ruleIds.filter(Boolean).map((id) => () => deleteRule(page, csrf, id));
	if (instanceId) steps.push(() => deleteRows(page, csrf, 'instances', [instanceId]));
	if (originalEnabled !== undefined) {
		steps.push(() => setModule(page, csrf, originalEnabled));
	}
	await runCleanup(steps);
}

// Open the Modules tab and wait for the rules editor of the enabled module.
async function openRulesEditor(page: Page): Promise<void> {
	await page.goto('/system?tab=modules', {
		timeout: REQUEST_TIMEOUT_MS,
		waitUntil: 'domcontentloaded'
	});
	await expect(
		page.getByRole('heading', {
			level: 3,
			name: /library processing rules|regeln für die bibliotheksverarbeitung/i
		})
	).toBeVisible();
}

test('1356: library rules edit, resolve precedence, conflict, and viewer denial', async ({
	page
}) => {
	test.setTimeout(90_000);
	const suffix = uniqueSuffix();
	const instanceName = `e2e-1356-${suffix}`;
	const rootPath = `/e2e-1356-${suffix}`;
	const itemId = `e2e-item-1356-${suffix}`;
	const csrf = await signIn(page);
	let instanceId = '';
	let generalId = '';
	let specificId = '';
	let originalEnabled: boolean | undefined;
	try {
		originalEnabled = (await getModule(page)).enabled;
		if (originalEnabled) await setModule(page, csrf, false);
		expect((await getModule(page)).enabled).toBe(false);
		instanceId = await createInstance(page, csrf, instanceName);
		await enableModuleInUi(page);
		await openRulesEditor(page);

		const general: RuleInput = {
			scope: 'library',
			instance_id: instanceId,
			root_path: rootPath,
			rule: { track: { languages: ['en'] } }
		};
		generalId = await editGeneralRule(page, general);

		const specific: RuleInput = {
			scope: 'item_override',
			instance_id: instanceId,
			item_id: itemId,
			rule: { track: { languages: ['fr'] } }
		};
		specificId = await createSpecificRule(page, csrf, specific);
		await expectResolved(page, instanceId, itemId, rootPath, specificId, 'item_override');
		await deleteRule(page, csrf, specificId);
		specificId = '';
		await expectResolved(page, instanceId, itemId, rootPath, generalId, 'library');
		await expectViewerDenied(page, suffix, specific);
	} finally {
		const ruleIds = [specificId, generalId];
		await removeFixtures(page, csrf, ruleIds, instanceId, originalEnabled);
	}
});
