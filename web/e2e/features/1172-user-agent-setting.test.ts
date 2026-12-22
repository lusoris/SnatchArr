// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

// covers: #1172 #1487

import { expect, test, type Page } from '@playwright/test';
import { signIn, uniqueSuffix } from './layout-fixtures.js';

const REQUEST_TIMEOUT_MS = 10_000;

interface Settings {
	history_retention_days: number;
	user_agent: string;
	global_hourly_cap: number;
	search_priority_preset: Record<string, number>;
	download_priority_preset: Record<string, number>;
	[key: string]: unknown;
}

// Read the complete settings object before a whole-object PUT.
async function getSettings(page: Page): Promise<Settings> {
	const res = await page.request.get('/api/v1/settings', { timeout: REQUEST_TIMEOUT_MS });
	expect(res.status(), await res.text()).toBe(200);
	return (await res.json()) as Settings;
}

// Replace only user_agent in a freshly read settings object to preserve concurrent changes.
async function putUserAgent(page: Page, csrf: string, userAgent: string): Promise<void> {
	const current = await getSettings(page);
	const res = await page.request.put('/api/v1/settings', {
		headers: { 'X-CSRF-Token': csrf },
		data: { ...current, user_agent: userAgent },
		timeout: REQUEST_TIMEOUT_MS
	});
	expect(res.status(), await res.text()).toBe(200);
}

// Save the General settings form and wait for its bounded whole-object PUT.
async function saveGeneralSettings(page: Page): Promise<void> {
	const save = page.getByRole('button', { name: /^save$|^speichern$/i });
	const [response] = await Promise.all([
		page.waitForResponse(
			(res) => res.url().endsWith('/api/v1/settings') && res.request().method() === 'PUT',
			{ timeout: REQUEST_TIMEOUT_MS }
		),
		save.click()
	]);
	expect(response.status(), await response.text()).toBe(200);
}

test('1172/1487: user-agent saves trimmed, clears, rejects controls, and restores', async ({
	page
}) => {
	test.setTimeout(60_000);
	const csrf = await signIn(page);
	const original = await getSettings(page);
	const custom = `e2e-1172-${uniqueSuffix()}`;
	try {
		await page.goto('/system', { timeout: REQUEST_TIMEOUT_MS, waitUntil: 'domcontentloaded' });
		const field = page.locator('input[data-field="user_agent"]');
		await expect(field).toBeVisible();
		await field.fill(`  ${custom}  `);
		await saveGeneralSettings(page);
		await page.reload({ timeout: REQUEST_TIMEOUT_MS, waitUntil: 'domcontentloaded' });
		await expect(page.locator('input[data-field="user_agent"]')).toHaveValue(custom);
		expect((await getSettings(page)).user_agent).toBe(custom);

		await page.locator('input[data-field="user_agent"]').fill('');
		await saveGeneralSettings(page);
		expect((await getSettings(page)).user_agent).toBe('');

		const invalid = await getSettings(page);
		const invalidRes = await page.request.put('/api/v1/settings', {
			headers: { 'X-CSRF-Token': csrf },
			data: { ...invalid, user_agent: `kept-${custom}\u0001` },
			timeout: REQUEST_TIMEOUT_MS
		});
		expect(invalidRes.status()).toBe(422);
		expect(invalidRes.headers()['content-type']).toContain('application/problem+json');
		expect((await getSettings(page)).user_agent).toBe('');
	} finally {
		await putUserAgent(page, csrf, original.user_agent);
	}
});
