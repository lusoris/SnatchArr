// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

// covers: #1032

import { expect, test, type Page } from '@playwright/test';
import type { components } from '../../src/lib/api/schema.js';
import { createInstance, deleteRows, signIn, uniqueSuffix } from './layout-fixtures.js';

const REQUEST_TIMEOUT_MS = 10_000;
type Policy = components['schemas']['SnatchPolicy'];

// Save the currently rendered policy and return the response body.
async function savePolicy(page: Page, instanceId: string): Promise<Policy> {
	const [response] = await Promise.all([
		page.waitForResponse(
			(result) =>
				result.url().includes(`/api/v1/instances/${instanceId}/policy`) &&
				result.request().method() === 'PUT',
			{ timeout: REQUEST_TIMEOUT_MS }
		),
		page.getByRole('button', { name: /^save$|^speichern$/i }).click({ timeout: REQUEST_TIMEOUT_MS })
	]);
	expect(response.status()).toBe(200);
	return (await response.json()) as Policy;
}

// Assert that an invalid policy response is an RFC 9457 problem document.
async function expectInvalidMode(
	page: Page,
	csrf: string,
	instanceId: string,
	policy: Policy
): Promise<void> {
	const response = await page.request.put(`/api/v1/instances/${instanceId}/policy`, {
		headers: { 'X-CSRF-Token': csrf },
		data: { ...policy, sonarr_upgrade_mode: 'unknown-mode' },
		timeout: REQUEST_TIMEOUT_MS
	});
	expect([400, 422]).toContain(response.status());
	expect(response.headers()['content-type']).toContain('application/problem+json');
	expect(((await response.json()) as { status: number }).status).toBe(response.status());
}

test('1032: dynamic Sonarr upgrade mode survives UI save and API validation rejects unknown modes', async ({
	page
}) => {
	const csrf = await signIn(page);
	const instanceId = await createInstance(page, csrf, `e2e-1032-${uniqueSuffix()}`);
	try {
		await page.goto(`/instances/${instanceId}/policy`, { timeout: REQUEST_TIMEOUT_MS });
		await expect(page.locator('#policy-title')).toBeVisible({ timeout: REQUEST_TIMEOUT_MS });
		const upgradeMode = page.locator('select[data-field="sonarr_upgrade_mode"]');
		await expect(upgradeMode).toHaveValue('episodes', { timeout: REQUEST_TIMEOUT_MS });
		await upgradeMode.selectOption('dynamic', { timeout: REQUEST_TIMEOUT_MS });
		const saved = await savePolicy(page, instanceId);
		expect(saved.sonarr_upgrade_mode).toBe('dynamic');

		await page.reload({ timeout: REQUEST_TIMEOUT_MS });
		await expect(upgradeMode).toHaveValue('dynamic', { timeout: REQUEST_TIMEOUT_MS });
		const persisted = await page.request.get(`/api/v1/instances/${instanceId}/policy`, {
			timeout: REQUEST_TIMEOUT_MS
		});
		expect(persisted.status()).toBe(200);
		const persistedPolicy = (await persisted.json()) as Policy;
		expect(persistedPolicy.sonarr_upgrade_mode).toBe('dynamic');

		await expectInvalidMode(page, csrf, instanceId, persistedPolicy);
		const unchangedResponse = await page.request.get(`/api/v1/instances/${instanceId}/policy`, {
			timeout: REQUEST_TIMEOUT_MS
		});
		expect(unchangedResponse.status()).toBe(200);
		expect(await unchangedResponse.json()).toEqual(persistedPolicy);
	} finally {
		await deleteRows(page, csrf, 'instances', [instanceId]);
	}
});
