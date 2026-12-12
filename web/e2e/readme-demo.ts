// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

// Demo state of the README screenshots (issue 688): a small fleet with invented names, films in
// the public domain (released before 1929) and made-up series and albums. Every URL uses the
// reserved .example.invalid domain, the only user name is admin, no adult module is enabled, the
// installation brand mark is the neutral hand and the page clock stands still at DEMO_NOW, so a
// capture never depends on the day it runs.
import type { Page } from '@playwright/test';
import type { components } from '../src/lib/api/schema.js';
import { json, mockSettingsApi, sampleSettingsData } from './mocks.js';

type Schemas = components['schemas'];

export const DEMO_NOW = '2026-06-15T12:00:00Z';
const CHECKED = '2026-06-15T11:58:00Z';
const CREATED = '2026-05-02T09:00:00Z';
const RESETS = '2026-06-15T13:00:00Z';

const SERIES_ID = '00000000-0000-4000-8000-000000000101';
const FILMS_ID = '00000000-0000-4000-8000-000000000102';
const MUSIC_ID = '00000000-0000-4000-8000-000000000103';
const PROWLARR_ID = '00000000-0000-4000-8000-000000000201';
const TORRENT_ID = '00000000-0000-4000-8000-000000000301';
const USENET_ID = '00000000-0000-4000-8000-000000000302';

function instance(
	id: string,
	kind: Schemas['AppKind'],
	name: string,
	version: string
): Schemas['Instance'] {
	return {
		id,
		kind,
		name,
		base_url: `https://${kind}.example.invalid`,
		enabled: true,
		source: 'manual',
		last_seen_version: version,
		last_check_at: CHECKED,
		created_at: CREATED,
		updated_at: CHECKED
	};
}

const INSTANCES = [
	instance(SERIES_ID, 'sonarr', 'Series', '4.0.15'),
	instance(FILMS_ID, 'radarr', 'Films', '5.26.2'),
	instance(MUSIC_ID, 'lidarr', 'Music', '2.13.1')
] satisfies Schemas['Instance'][];

const CAPS = [
	{ scope: 'global', used: 38, cap: 100, resets_at: RESETS },
	{ scope: 'instance', instance_id: SERIES_ID, used: 14, cap: 30, resets_at: RESETS },
	{ scope: 'instance', instance_id: FILMS_ID, used: 21, cap: 25, resets_at: RESETS },
	{ scope: 'instance', instance_id: MUSIC_ID, used: 3, cap: 15, resets_at: RESETS }
] satisfies Schemas['CapStatus'][];

const PROWLARR_LINKS = [
	{
		id: PROWLARR_ID,
		name: 'Prowlarr',
		base_url: 'https://prowlarr.example.invalid',
		hourly_cap: 60,
		enabled: true,
		last_seen_version: '2.0.5',
		last_check_at: CHECKED,
		created_at: CREATED,
		updated_at: CHECKED
	}
] satisfies Schemas['ProwlarrLink'][];

const PROWLARR_STATUS = [
	{
		link_id: PROWLARR_ID,
		name: 'Prowlarr',
		reachable: true,
		version: '2.0.5',
		checked_at: CHECKED,
		indexers: [
			{
				id: 1,
				name: 'Archive Tracker',
				query_limit: 100,
				grab_limit: 25,
				limits_unit: 0,
				used_queries: 41,
				used_grabs: 6,
				exhausted: false
			},
			{
				id: 2,
				name: 'Example Usenet',
				query_limit: 50,
				limits_unit: 0,
				used_queries: 50,
				used_grabs: 3,
				exhausted: true,
				exhausted_by: 'query_limit'
			},
			{
				id: 3,
				name: 'Open Index',
				limits_unit: 1,
				used_queries: 12,
				used_grabs: 1,
				exhausted: false
			}
		]
	}
] satisfies Schemas['ProwlarrStatus'][];

function client(
	id: string,
	kind: Schemas['DownloadClientKind'],
	name: string
): Schemas['DownloadClient'] {
	return {
		id,
		kind,
		protocol: kind === 'sabnzbd' ? 'usenet' : 'torrent',
		name,
		base_url: `https://${kind}.example.invalid`,
		username: 'admin',
		enabled: true,
		source: 'discovered',
		priority_mode: 'observe',
		max_active: 5,
		max_queued: 50,
		bandwidth_budget_bps: 0,
		last_check_at: CHECKED,
		created_at: CREATED,
		updated_at: CHECKED
	};
}

const CLIENTS = [
	client(TORRENT_ID, 'qbittorrent', 'qBittorrent'),
	client(USENET_ID, 'sabnzbd', 'SABnzbd')
] satisfies Schemas['DownloadClient'][];

const CLIENT_STATUS = [
	{
		client_id: TORRENT_ID,
		name: 'qBittorrent',
		kind: 'qbittorrent',
		reachable: true,
		paused: false,
		active: 2,
		queued: 4,
		download_rate_bps: 6_291_456,
		upload_rate_bps: 524_288,
		version: '5.1.2',
		checked_at: CHECKED
	},
	{
		client_id: USENET_ID,
		name: 'SABnzbd',
		kind: 'sabnzbd',
		reachable: true,
		paused: false,
		active: 1,
		queued: 2,
		download_rate_bps: 12_582_912,
		upload_rate_bps: 0,
		version: '4.5.3',
		checked_at: CHECKED
	}
] satisfies Schemas['DownloadClientStatus'][];

const SEERR = [
	{
		id: '00000000-0000-4000-8000-000000000401',
		name: 'Seerr',
		base_url: 'https://seerr.example.invalid',
		enabled: true,
		sonarr_instance_id: SERIES_ID,
		radarr_instance_id: FILMS_ID,
		last_seen_version: '2.7.3',
		last_check_at: CHECKED,
		last_sync_at: CHECKED,
		created_at: CREATED,
		updated_at: CHECKED
	}
] satisfies Schemas['SeerrLink'][];

function run(
	n: number,
	instanceId: string,
	kind: Schemas['SnatchKind'],
	searched: number
): Schemas['Run'] {
	const minute = String(50 - n * 9).padStart(2, '0');
	return {
		id: `00000000-0000-4000-8000-0000000005${String(n).padStart(2, '0')}`,
		instance_id: instanceId,
		kind,
		status: 'done',
		queued_at: `2026-06-15T11:${minute}:00Z`,
		started_at: `2026-06-15T11:${minute}:02Z`,
		finished_at: `2026-06-15T11:${minute}:41Z`,
		searched_count: searched
	};
}

const RUNS = [
	run(0, FILMS_ID, 'missing', 4),
	run(1, SERIES_ID, 'missing', 3),
	run(2, MUSIC_ID, 'missing', 1),
	run(3, FILMS_ID, 'upgrade', 2),
	run(4, SERIES_ID, 'upgrade', 2)
] satisfies Schemas['Run'][];

function event(n: number, instanceId: string, entity: string, title: string): Schemas['Event'] {
	return {
		id: 9000 - n,
		instance_id: instanceId,
		ts: `2026-06-15T11:${String(55 - n * 3).padStart(2, '0')}:10Z`,
		level: 'info',
		type: 'search_dispatched',
		entity_type: entity,
		entity_id: 100 + n,
		title
	};
}

const EVENTS = [
	event(0, FILMS_ID, 'movie', 'Nosferatu (1922)'),
	event(1, FILMS_ID, 'movie', 'Metropolis (1927)'),
	event(2, SERIES_ID, 'episode', 'Harbour Lights S01E03'),
	event(3, FILMS_ID, 'movie', 'The General (1926)'),
	event(4, MUSIC_ID, 'album', 'Morning Tide: Low Water'),
	event(5, SERIES_ID, 'episode', 'Harbour Lights S01E04'),
	event(6, FILMS_ID, 'movie', 'Sherlock Jr. (1924)'),
	event(7, FILMS_ID, 'movie', 'Safety Last! (1923)')
] satisfies Schemas['Event'][];

const SCHEDULES = [
	{
		id: '00000000-0000-4000-8000-000000000601',
		name: 'Quiet nights',
		days: [0, 1, 2, 3, 4, 5, 6],
		start: '01:00',
		end: '07:00',
		tz: 'UTC',
		action: 'cap_override',
		cap_value: 40,
		enabled: true,
		active: false,
		created_at: CREATED,
		updated_at: CREATED
	},
	{
		id: '00000000-0000-4000-8000-000000000602',
		instance_id: MUSIC_ID,
		name: 'Weekend pause',
		days: [0, 6],
		start: '10:00',
		end: '14:00',
		tz: 'UTC',
		action: 'pause',
		enabled: true,
		active: false,
		created_at: CREATED,
		updated_at: CREATED
	}
] satisfies Schemas['Schedule'][];

/** The System page shows the installation brand mark by name: the neutral hand, not the default. */
const SETTINGS = { ...sampleSettingsData, brand_mark: 'hand' } satisfies Schemas['Settings'];

/** Endpoint path below /api/v1 and its demo body; a route matches the path exactly. */
const DEMO_BODIES: [string, unknown][] = [
	['instances', INSTANCES],
	['hourly-caps', CAPS],
	['prowlarr', PROWLARR_LINKS],
	['prowlarr/status', PROWLARR_STATUS],
	['download-clients', CLIENTS],
	['download-clients/status', CLIENT_STATUS],
	['seerr', SEERR],
	['runs', RUNS],
	['events', EVENTS],
	['schedules', SCHEDULES]
];

/**
 * Signed-in admin over the demo fleet. The settings mocks come first; the demo routes are
 * registered after them and win, and each matches its path exactly. The event stream goes to
 * the open stream on 127.0.0.1:streamPort (readme.test.ts), so the live status reads Connected:
 * the empty stream answer of mockSignedInApi ends at once and the Activity page shows
 * Reconnecting.
 */
export async function mockReadmeDemoApi(page: Page, streamPort: number): Promise<void> {
	await page.clock.setFixedTime(DEMO_NOW);
	await mockSettingsApi(page, { settings: SETTINGS });
	for (const [path, body] of DEMO_BODIES) {
		await page.route(
			(url) => url.pathname === `/api/v1/${path}`,
			(route) => route.fulfill(json(body))
		);
	}
	await page.route('**/api/v1/events/stream', (route) =>
		route.continue({ url: `http://127.0.0.1:${streamPort}/api/v1/events/stream` })
	);
}
