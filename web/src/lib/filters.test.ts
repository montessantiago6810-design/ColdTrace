import { describe, expect, it } from 'vitest';
import { chipsFor, emptyFilter, fieldProblem, filterParams, readFilter, toSuggestion } from './filters.ts';

describe('readFilter', () => {
	it('keeps valid allowlisted fields and trims sites', () => {
		const { filter, dropped } = readFilter(
			new URLSearchParams('status=in_transit&mode=road&destination=+Site+B+&plannedFrom=2026-12-14&plannedTo=2026-12-14&alert=data_gap&sql=x')
		);
		expect(dropped).toEqual([]);
		expect(filterParams(filter).toString()).toBe(
			'status=in_transit&mode=road&destination=Site+B&plannedFrom=2026-12-14&plannedTo=2026-12-14&alert=data_gap'
		);
	});

	it('drops invalid fields and names them', () => {
		const { filter, dropped } = readFilter(
			new URLSearchParams('status=lost&mode=boat&plannedFrom=2026-02-30&alert=late&origin=a%E2%80%8Bb&destination=' + 'x'.repeat(121))
		);
		expect(dropped).toEqual(['status', 'mode', 'origin', 'destination', 'plannedFrom', 'alert']);
		expect(filterParams(filter).toString()).toBe('');
	});

	it('checks the date range like the API', () => {
		expect(readFilter(new URLSearchParams('plannedFrom=2026-12-15&plannedTo=2026-12-14')).dropped).toEqual(['plannedTo']);
		expect(readFilter(new URLSearchParams('plannedFrom=2025-12-15&plannedTo=2026-12-15')).dropped).toEqual([]);
		expect(readFilter(new URLSearchParams('plannedFrom=2025-12-14&plannedTo=2026-12-15')).dropped).toEqual(['plannedTo']);
	});
});

describe('chips', () => {
	it('labels values in allowlist order', () => {
		const f = { ...emptyFilter(), alert: 'data_gap', mode: 'road', destination: 'Site B' };
		expect(chipsFor(f)).toEqual([
			{ field: 'mode', label: 'Mode', value: 'Road' },
			{ field: 'destination', label: 'To site', value: 'Site B' },
			{ field: 'alert', label: 'Has alert', value: 'Data gap' }
		]);
		expect(fieldProblem('mode', 'reefer')).toBe('Unknown mode.');
	});
});

describe('toSuggestion', () => {
	const ok = {
		aiGenerated: true,
		filter: { mode: 'road', destination: 'Site B', plannedFrom: '2026-12-14', plannedTo: '2026-12-14', alert: 'data_gap' },
		unparsed: ['urgent'],
		provider: 'mock',
		model: 'm',
		promptVersion: 'shipment-filter.v1',
		today: '2026-12-15',
		chips: [{ field: 'x', label: '<b>', value: 'y' }]
	};

	it('accepts a checked suggestion and ignores other keys', () => {
		const s = toSuggestion({ ...ok, filter: { ...ok.filter, orgId: 'other' } });
		expect(s?.filter.destination).toBe('Site B');
		expect(s?.filter).not.toHaveProperty('orgId');
		expect(s?.unparsed).toEqual(['urgent']);
	});

	it('refuses unlabelled or invalid suggestions', () => {
		expect(toSuggestion({ ...ok, aiGenerated: false })).toBeNull();
		expect(toSuggestion({ ...ok, filter: { mode: 'boat' } })).toBeNull();
		expect(toSuggestion({ ...ok, filter: { plannedFrom: 20261214 } })).toBeNull();
		expect(toSuggestion(null)).toBeNull();
	});
});
