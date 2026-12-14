import { describe, expect, it } from 'vitest';
import {
	buildCaseChart,
	caseRequest,
	chartWindow,
	doorStretches,
	rangeOf,
	readingRows,
	shortHash,
	toCaseDetail,
	type Snapshot,
	type SnapshotReading
} from './cases.ts';

const t = (min: number) => new Date(Date.UTC(2026, 11, 1, 8, min)).toISOString();
const reading = (min: number, temp: number, door: boolean | null = false): SnapshotReading => ({ at: t(min), seq: min, tempCMilli: temp, doorOpen: door });

function snapshot(): Snapshot {
	return {
		format: 'coldtrace-case-snapshot/1',
		caseId: 'c1',
		reference: 'CASE-000001',
		alertId: null,
		title: 'Excursion',
		capturedAt: t(90),
		capturedBy: 'u1',
		shipment: { id: 's1', reference: 'SHP-1', status: 'in_transit', plannedStart: t(0), plannedEnd: t(600), actualStart: t(0), actualEnd: null },
		profile: { code: 'VAX', name: 'Vaccines', version: 1, minCMilli: 2000, maxCMilli: 8000, maxExcursionMin: 10, maxCumulativeMin: 60 },
		assignments: [
			{
				id: 'a1',
				deviceId: 'd1',
				deviceSerial: 'SN-1',
				deviceName: 'Rear',
				from: t(0),
				to: null,
				readings: [reading(0, 5000), reading(1, 8500, true), reading(2, 8600, true), reading(3, 5000), reading(40, 1500, null)],
				evaluation: {
					id: 7,
					gapThresholdMin: 15,
					result: {
						engineVersion: 'rules-1.0.0',
						windowStart: t(0),
						windowEnd: t(60),
						episodes: [{ direction: 'high', start: t(1), end: t(3), durationMs: 120000, open: false, peakCMilli: 8600 }],
						gaps: [{ kind: 'between', from: t(3), to: t(40), durationMs: 37 * 60000 }]
					}
				}
			}
		],
		alerts: []
	};
}

const summary = {
	id: 'c1',
	reference: 'CASE-000001',
	shipmentId: 's1',
	shipmentReference: 'SHP-1',
	alertId: null,
	title: 'Excursion',
	snapshotFormat: 'coldtrace-case-snapshot/1',
	snapshotSha256: 'a'.repeat(64),
	snapshotBytes: 1234,
	readings: 5,
	createdBy: 'u1',
	createdByName: 'Quinn',
	createdAt: t(90)
};

describe('toCaseDetail', () => {
	it('keeps a verified snapshot', () => {
		const d = toCaseDetail({ ...summary, verified: true, snapshot: snapshot() });
		expect(d?.verified).toBe(true);
		expect(d?.snapshot?.assignments).toHaveLength(1);
	});

	it('never shows a snapshot the API did not verify', () => {
		const d = toCaseDetail({ ...summary, verified: false, snapshot: snapshot() });
		expect(d?.verified).toBe(false);
		expect(d?.snapshot).toBeNull();
	});

	it('treats a snapshot of another shape as not verified', () => {
		const d = toCaseDetail({ ...summary, verified: true, snapshot: { ...snapshot(), format: 'other/1' } });
		expect(d?.verified).toBe(false);
		expect(toCaseDetail({ ...summary, snapshotSha256: 'nothex' })).toBeNull();
	});
});

describe('case chart', () => {
	it('classifies against exclusive limits', () => {
		expect(rangeOf(8000, 2000, 8000)).toBe('in');
		expect(rangeOf(8001, 2000, 8000)).toBe('above');
		expect(rangeOf(1999, 2000, 8000)).toBe('below');
	});

	it('merges consecutive door-open readings', () => {
		expect(doorStretches(snapshot().assignments[0]!.readings)).toEqual([{ from: t(1), to: t(3) }]);
		expect(doorStretches([reading(0, 5000, true), reading(1, 5000, true)])).toEqual([{ from: t(0), to: t(1) }]);
		expect(doorStretches([reading(0, 5000, null)])).toEqual([]);
	});

	it('spans assignments and readings up to the capture time', () => {
		const w = chartWindow(snapshot());
		expect(new Date(w.from).toISOString()).toBe(t(0));
		expect(new Date(w.to).toISOString()).toBe(t(90));
	});

	it('draws the band, breaks the line at gaps and marks doors and episodes', () => {
		const m = buildCaseChart(snapshot());
		expect(m.band.y).toBe(m.maxLimitY);
		expect(m.band.height).toBeCloseTo(m.minLimitY - m.maxLimitY, 5);
		expect(m.series[0]!.line.match(/M/g)).toHaveLength(2);
		expect(m.gaps).toHaveLength(1);
		expect(m.gaps[0]!.label).toContain('no readings');
		expect(m.doors).toHaveLength(1);
		expect(m.episodes).toEqual([expect.objectContaining({ direction: 'high' })]);
		expect(m.episodes[0]!.label).toContain('8.6 °C');
		expect(m.empty).toBe(false);
	});

	it('handles a snapshot without readings', () => {
		const s = snapshot();
		s.assignments = [];
		const m = buildCaseChart(s);
		expect(m.empty).toBe(true);
		expect(m.series).toEqual([]);
	});

	it('lists every reading in time order for the table', () => {
		const rows = readingRows(snapshot());
		expect(rows.map((r) => r.range)).toEqual(['in', 'above', 'above', 'in', 'below']);
		expect(rows[1]).toMatchObject({ serial: 'SN-1', temp: '8.5 °C', door: 'open' });
		expect(rows[4]!.door).toBe('—');
	});
});

describe('caseRequest', () => {
	it('builds the body and mirrors the API checks', () => {
		expect(caseRequest('s1', { alertId: '', title: '  Door  ', note: '' })).toEqual({ body: { shipmentId: 's1', title: 'Door' }, fields: {} });
		const id = '00000000-0000-4000-8000-000000000001';
		expect(caseRequest('s1', { alertId: id, title: 'x', note: ' n ' }).body).toEqual({ shipmentId: 's1', title: 'x', note: 'n', alertId: id });
		expect(Object.keys(caseRequest('s1', { alertId: 'nope', title: '', note: 'x'.repeat(2001) }).fields).sort()).toEqual([
			'alertId',
			'note',
			'title'
		]);
		expect(caseRequest('s1', { alertId: '', title: 'two\nlines', note: '' }).fields.title).toBeDefined();
	});

	it('shortens hashes', () => {
		expect(shortHash('0123456789abcdef'.repeat(4))).toBe('01234567…89abcdef');
	});
});
