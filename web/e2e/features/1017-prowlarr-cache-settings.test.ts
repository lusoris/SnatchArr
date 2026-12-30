// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

// covers: #1017

import { expect, test, type Page } from '@playwright/test';
import { signIn } from './layout-fixtures.js';

const REQUEST_TIMEOUT_MS = 10_000;

interface RuntimeSetting {
	key: string;
	default: string;
	source: string;
	value?: string;
}

interface RuntimeCase {
	key: string;
	defaultValue: string;
	validValue: string;
	invalidValues: string[];
}

const CASES: RuntimeCase[] = [
	{
		key: 'snatcharr.prowlarr.search_db_timeout',
		defaultValue: '10s',
		validValue: '11s',
		invalidValues: ['999ms', '61s']
	},
	{
		key: 'snatcharr.prowlarr.max_cached_releases',
		defaultValue: '1000',
		validValue: '1001',
		invalidValues: ['0', '10001']
	},
	{
		key: 'snatcharr.metadata.cache.l2',
		defaultValue: 'none',
		validValue: 'redis',
		invalidValues: ['memcached']
	},
	{
		key: 'snatcharr.metadata.cache.redis_plaintext',
		defaultValue: 'false',
		validValue: 'true',
		invalidValues: []
	}
];

// Reads the complete runtime registry so the original values can be restored.
async function readSettings(page: Page): Promise<RuntimeSetting[]> {
	const res = await page.request.get('/api/v1/settings/runtime', { timeout: REQUEST_TIMEOUT_MS });
	expect(res.status()).toBe(200);
	return (await res.json()) as RuntimeSetting[];
}

// Returns one runtime setting from the live registry.
async function readSetting(page: Page, key: string): Promise<RuntimeSetting> {
	const setting = (await readSettings(page)).find((candidate) => candidate.key === key);
	expect(setting, `runtime setting ${key} is listed`).toBeDefined();
	return setting as RuntimeSetting;
}

// Writes one runtime override through the served HTTP contract.
async function putSetting(page: Page, csrf: string, key: string, value: string) {
	return page.request.put('/api/v1/settings/runtime', {
		headers: { 'X-CSRF-Token': csrf },
		data: { values: { [key]: value } },
		timeout: REQUEST_TIMEOUT_MS
	});
}

// Checks that a rejected runtime value is an RFC 9457 problem document.
async function expectProblem(response: Awaited<ReturnType<typeof putSetting>>): Promise<void> {
	expect([400, 422]).toContain(response.status());
	expect(response.headers()['content-type']).toContain('application/problem+json');
	const problem = (await response.json()) as { status: number };
	expect(problem.status).toBe(response.status());
}

// Try to restore every setting to its original value, then report all failures together.
async function restoreSettings(
	page: Page,
	csrf: string,
	original: Map<string, RuntimeSetting>
): Promise<void> {
	const failures: unknown[] = [];
	for (const setting of original.values()) {
		try {
			const value = setting.source === 'db' ? (setting.value ?? '') : '';
			const response = await putSetting(page, csrf, setting.key, value);
			expect(response.status(), `restore ${setting.key}`).toBe(200);
		} catch (error) {
			failures.push(error);
		}
	}
	if (failures.length === 0) return;
	throw new AggregateError(failures, failures.map(String).join('\n'));
}

test.describe.configure({ mode: 'serial' });

// The served surface of #1017 is the two runtime settings (default, bounds, persist, clear); the
// values are read when the API starts, and the cached variant search has no HTTP or MCP route, so
// its effect is proven in api/internal/prowlarr tests. The two metadata.cache rows are checked as
// settings only and claim no coverage of the TVDB transport.
test('1017: runtime cache settings validate, persist and clear', async ({ page }) => {
	const csrf = await signIn(page);
	const original = new Map<string, RuntimeSetting>();
	for (const setting of CASES) original.set(setting.key, await readSetting(page, setting.key));

	try {
		for (const settingCase of CASES) {
			const listed = await readSetting(page, settingCase.key);
			expect(listed.default).toBe(settingCase.defaultValue);
			expect(listed.source).toBe('default');

			const stored = await putSetting(page, csrf, settingCase.key, settingCase.validValue);
			expect(stored.status(), `store ${settingCase.key}`).toBe(200);
			const afterStore = await readSetting(page, settingCase.key);
			expect(afterStore.source).toBe('db');
			expect(afterStore.value).toBe(settingCase.validValue);

			for (const invalidValue of settingCase.invalidValues) {
				await expectProblem(await putSetting(page, csrf, settingCase.key, invalidValue));
				const unchanged = await readSetting(page, settingCase.key);
				expect(unchanged.source).toBe('db');
				expect(unchanged.value).toBe(settingCase.validValue);
			}

			const cleared = await putSetting(page, csrf, settingCase.key, '');
			expect(cleared.status(), `clear ${settingCase.key}`).toBe(200);
			const afterClear = await readSetting(page, settingCase.key);
			expect(afterClear.source).toBe('default');
			expect(afterClear.value).toBe(settingCase.defaultValue);
		}
	} finally {
		await restoreSettings(page, csrf, original);
	}
});
