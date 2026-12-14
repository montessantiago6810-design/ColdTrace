import { describe, expect, it } from 'vitest';
import { formatAge, lastReadingText, needsRefresh, summarize, toBoard, urgency, type BoardEntry } from './board.ts';

const entry = (over: Partial<BoardEntry> = {}): BoardEntry => ({
	shipmentId: 's1',
	reference: 'SHP-1',
	status: 'in_transit',
	profileCode: 'VAX',
	profileName: 'Vaccines',
	plannedStart: '2026-12-11T08:00:00Z',
	plannedEnd: '2026-12-12T08:00:00Z',
	actualStart: '2026-12-11T08:05:00Z',
	openAlerts: 0,
	acknowledgedAlerts: 0,
	maxEscalation: 0,
	oldestOpenAlertAt: null,
	activeSensors: 1,
	lastReadingAt: '2026-12-11T11:59:00Z',
	lastTempCMilli: 5200,
	dataAgeSeconds: 60,
	freshness: 'fresh',
	tier: 5,
	reasons: [],
	cases: 0,
	...over
});

describe('toBoard', () => {
	it('keeps valid entries and drops malformed ones', () => {
		const b = toBoard({
			generatedAt: '2026-12-11T12:00:00Z',
			policy: { freshWithinSeconds: 180, staleAfterSeconds: 900 },
			truncated: false,
			entries: [entry(), { ...entry(), freshness: 'sparkly' }, { ...entry(), reasons: ['open_alert', 'made_up'] }, null]
		});
		expect(b?.entries).toHaveLength(1);
		expect(b?.policy.staleAfterSeconds).toBe(900);
	});

	it('refuses bodies without the board shape', () => {
		expect(toBoard(null)).toBeNull();
		expect(toBoard({ generatedAt: 'x', entries: [] })).toBeNull();
		expect(toBoard({ generatedAt: 'x', policy: {}, entries: [] })).toBeNull();
	});
});

describe('labels and summary', () => {
	it('formats ages', () => {
		expect(formatAge(null)).toBe('—');
		expect(formatAge(-5)).toBe('0 s');
		expect(formatAge(45)).toBe('45 s');
		expect(formatAge(12 * 60 + 30)).toBe('12 min');
		expect(formatAge(3 * 3600)).toBe('3 h');
		expect(formatAge(3 * 3600 + 5 * 60)).toBe('3 h 5 min');
		expect(formatAge(52 * 3600)).toBe('2 d 4 h');
	});

	it('describes the newest reading', () => {
		expect(lastReadingText(entry())).toBe('5.2 °C, 1 min ago');
		expect(lastReadingText(entry({ lastTempCMilli: -18500, dataAgeSeconds: 30 }))).toBe('−18.5 °C, 30 s ago');
		expect(lastReadingText(entry({ activeSensors: 0 }))).toBe('No sensor assigned now');
		expect(lastReadingText(entry({ lastReadingAt: null, lastTempCMilli: null }))).toBe('No readings yet');
	});

	it('groups tiers by urgency', () => {
		expect([0, 1, 2, 3, 4, 5, 6, 7].map(urgency)).toEqual(['critical', 'critical', 'warning', 'watch', 'watch', 'calm', 'calm', 'calm']);
		expect(summarize([entry({ tier: 0 }), entry({ tier: 2 }), entry({ tier: 2 }), entry({ tier: 7 })])).toEqual({
			critical: 1,
			warning: 2,
			watch: 0,
			calm: 1
		});
	});

	it('refreshes on change notices, not on heartbeats', () => {
		expect(needsRefresh('ready')).toBe(true);
		expect(needsRefresh('change')).toBe(true);
		expect(needsRefresh('resync')).toBe(true);
		expect(needsRefresh('heartbeat')).toBe(false);
		expect(needsRefresh('end')).toBe(false);
	});
});
