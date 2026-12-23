// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

// covers: #1031 #1035

import { expect, test, type Page } from '@playwright/test';
import type { components } from '../../src/lib/api/schema.js';
import { createInstance, deleteRows, signIn, uniqueSuffix } from './layout-fixtures.js';

const REQUEST_TIMEOUT_MS = 10_000;
type Policy = components['schemas']['SnatchPolicy'];
type Preset = components['schemas']['SnatchPolicyPreset'];

// Read the shipped preset response through the real API.
async function readPresets(page: Page): Promise<Preset[]> {
	const response = await page.request.get('/api/v1/snatch-policy-presets', {
		timeout: REQUEST_TIMEOUT_MS
	});
	expect(response.status()).toBe(200);
	return (await response.json()) as Preset[];
}

// Read one instance policy through the real API.
async function readPolicy(page: Page, instanceId: string): Promise<Policy> {
	const response = await page.request.get(`/api/v1/instances/${instanceId}/policy`, {
		timeout: REQUEST_TIMEOUT_MS
	});
	expect(response.status()).toBe(200);
	return (await response.json()) as Policy;
}

// Save the form and return the policy body accepted by the API.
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

test('1031/1035: presets are served, new Sonarr policies default correctly, and a preset saves its API values', async ({
	page
}) => {
	const csrf = await signIn(page);
	const instanceId = await createInstance(page, csrf, `e2e-1031-${uniqueSuffix()}`);
	try {
		const presets = await readPresets(page);
		expect(presets).toHaveLength(4);
		for (const preset of presets) {
			expect(preset).toEqual(
				expect.objectContaining({
					key: expect.any(String),
					missing_per_cycle: expect.any(Number),
					upgrade_per_cycle: expect.any(Number),
					cycle_interval_s: expect.any(Number),
					hourly_cap: expect.any(Number),
					selection: expect.any(String),
					sonarr_missing_mode: expect.any(String),
					sonarr_upgrade_mode: expect.any(String)
				})
			);
		}

		const initial = await readPolicy(page, instanceId);
		expect(initial.sonarr_missing_mode).toBe('dynamic');
		expect(initial.sonarr_upgrade_mode).toBe('episodes');

		await page.goto(`/instances/${instanceId}/policy`, { timeout: REQUEST_TIMEOUT_MS });
		await expect(page.locator('#policy-title')).toBeVisible({ timeout: REQUEST_TIMEOUT_MS });
		await expect(page.locator('#sonarr-missing-mode')).toHaveValue('dynamic', {
			timeout: REQUEST_TIMEOUT_MS
		});
		await expect(page.locator('#sonarr-upgrade-mode')).toHaveValue('episodes', {
			timeout: REQUEST_TIMEOUT_MS
		});

		const firstPreset = presets.at(0);
		if (!firstPreset) throw new Error('preset endpoint returned no first preset');
		const presetButton = page.locator('div.card:has([data-testid="estimate-text"]) button').first();
		await expect(presetButton).toBeVisible({ timeout: REQUEST_TIMEOUT_MS });
		await presetButton.click({ timeout: REQUEST_TIMEOUT_MS });
		const saved = await savePolicy(page, instanceId);
		expect(saved.missing_per_cycle).toBe(firstPreset.missing_per_cycle);
		expect(saved.upgrade_per_cycle).toBe(firstPreset.upgrade_per_cycle);
		expect(saved.cycle_interval_s).toBe(firstPreset.cycle_interval_s);
		expect(saved.hourly_cap).toBe(firstPreset.hourly_cap);
		expect(saved.selection).toBe(firstPreset.selection);
		expect(saved.sonarr_missing_mode).toBe(firstPreset.sonarr_missing_mode);
		expect(saved.sonarr_upgrade_mode).toBe(firstPreset.sonarr_upgrade_mode);
	} finally {
		await deleteRows(page, csrf, 'instances', [instanceId]);
	}
});
