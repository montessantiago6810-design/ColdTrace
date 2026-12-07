import { describe, expect, it } from 'vitest';
import { buildChart, gapThresholdMs, splitRuns } from './chart.ts';
import {
	assignmentRequest,
	formatTemp,
	formatUtc,
	isShipmentDetail,
	isShipmentReadings,
	periodLabel,
	resolutionParam,
	statusFilter,
	summarize,
	utcInputToRfc3339,
	type ShipmentReadings
} from './shipments.ts';

const limits = { minCMilli: 2000, maxCMilli: 8000, maxExcursionMin: 30, maxCumulativeMin: 120, mktLimitCMilli: null, activationEnergyJPerMol: 83144 };
const pt = (t: string, avg: number, min = avg, max = avg, n = 1) => ({ t, minCMilli: min, maxCMilli: max, avgCMilli: avg, n, doorOpen: 0 });

function readings(resolution: ShipmentReadings['resolution'], points: ReturnType<typeof pt>[]): ShipmentReadings {
	return {
		shipmentId: 's',
		limits,
		resolution,
		from: '2026-12-08T06:00:00Z',
		to: '2026-12-08T08:00:00Z',
		truncated: false,
		series: [{ deviceId: 'd', deviceSerial: 'S-1', deviceName: 'Pallet 1', points }]
	};
}

describe('formatting', () => {
	it('formats temperatures with a real minus sign', () => {
		expect(formatTemp(4500)).toBe('4.5 °C');
		expect(formatTemp(-18250)).toBe('−18.3 °C');
		expect(formatTemp(0)).toBe('0.0 °C');
	});
	it('formats UTC times and missing values', () => {
		expect(formatUtc('2026-12-08T07:00:00+01:00')).toBe('2026-12-08 06:00 UTC');
		expect(formatUtc(null)).toBe('—');
		expect(formatUtc('nope')).toBe('—');
	});
	it('describes periods', () => {
		expect(periodLabel({ from: '2026-12-08T06:00:00Z', to: null, status: 'active' })).toBe('2026-12-08 06:00 UTC → open');
		expect(periodLabel({ from: '2026-12-08T06:00:00Z', to: '2026-12-08T09:30:00Z', status: 'withdrawn' })).toContain('withdrawn');
	});
	it('reads URL parameters defensively', () => {
		expect(statusFilter('in_transit')).toBe('in_transit');
		expect(statusFilter('lost')).toBe('');
		expect(statusFilter(null)).toBe('');
		expect(resolutionParam('15m')).toBe('15m');
		expect(resolutionParam('5m')).toBe('auto');
	});
});

describe('assignment form', () => {
	const id = '0b1f7f3e-4c5d-4e6f-8a9b-0c1d2e3f4a5b';
	it('turns UTC inputs into RFC 3339', () => {
		expect(utcInputToRfc3339('2026-12-08T06:00')).toBe('2026-12-08T06:00:00Z');
		expect(utcInputToRfc3339('2026-12-08T06:00:30')).toBe('2026-12-08T06:00:30Z');
		expect(utcInputToRfc3339('')).toBe('');
		expect(utcInputToRfc3339('2026-02-30T06:00')).toBeNull();
		expect(utcInputToRfc3339('tomorrow')).toBeNull();
	});
	it('checks the form like the API', () => {
		expect(assignmentRequest({ deviceId: id, from: '', to: '' })).toEqual({ body: { deviceId: id, from: '', to: '' }, fields: {} });
		expect(assignmentRequest({ deviceId: 'S-1', from: 'x', to: '' }).fields).toEqual({ deviceId: 'choose a sensor', from: 'must be a date and time (UTC)' });
		expect(assignmentRequest({ deviceId: id, from: '2026-12-08T08:00', to: '2026-12-08T08:00' }).fields).toEqual({ to: 'must be after the start' });
	});
});

describe('guards', () => {
	it('accepts the API detail and readings shapes only', () => {
		const detail = { id: 'x', reference: 'R', status: 'planned', plannedStart: 'a', plannedEnd: 'b', version: 1, profile: {}, legs: [], events: [], assignments: [] };
		expect(isShipmentDetail(detail)).toBe(true);
		expect(isShipmentDetail({ ...detail, status: 'lost' })).toBe(false);
		expect(isShipmentDetail({ ...detail, assignments: undefined })).toBe(false);
		expect(isShipmentReadings(readings('raw', []))).toBe(true);
		expect(isShipmentReadings({ ...readings('raw', []), series: [{}] })).toBe(false);
	});
});

describe('summaries', () => {
	it('counts readings and points outside the limits', () => {
		const r = readings('15m', [pt('2026-12-08T06:00:00Z', 5000, 4000, 6000, 15), pt('2026-12-08T06:15:00Z', 7000, 5000, 8500, 15), pt('2026-12-08T06:30:00Z', 2500, 1900, 3000, 14)]);
		expect(summarize(r)).toEqual([{ serial: 'S-1', name: 'Pallet 1', readings: 44, min: 1900, max: 8500, outside: 2 }]);
		expect(summarize(readings('raw', []))[0]).toMatchObject({ readings: 0, min: null, max: null, outside: 0 });
	});
});

describe('chart', () => {
	it('splits runs at gaps', () => {
		const pts = [pt('2026-12-08T06:00:00Z', 1), pt('2026-12-08T06:01:00Z', 1), pt('2026-12-08T06:10:00Z', 1), pt('2026-12-08T06:11:00Z', 1)];
		expect(splitRuns(pts, gapThresholdMs('raw')).map((r) => r.length)).toEqual([2, 2]);
		expect(splitRuns(pts, gapThresholdMs('15m')).map((r) => r.length)).toEqual([4]);
		expect(splitRuns([], 1)).toEqual([]);
	});

	it('places limits, points and bands inside the plot', () => {
		const every15 = Array.from({ length: 9 }, (_, i) => pt(new Date(Date.parse('2026-12-08T06:00:00Z') + i * 900_000).toISOString(), 5000, 4000, 6000));
		const r = readings('15m', every15);
		const m = buildChart(r);
		const { left, right, top, bottom, width, height } = m.box;
		expect(m.minLimitY).toBeGreaterThan(m.maxLimitY);
		expect(m.maxLimitY).toBeGreaterThanOrEqual(top);
		expect(m.minLimitY).toBeLessThanOrEqual(height - bottom);
		// One run from the left edge to the right edge; band closed.
		expect(m.series[0]!.line).toMatch(new RegExp(`^M${left} [\\d.]+( L[\\d.]+ [\\d.]+)* L${width - right} [\\d.]+$`));
		// Two hours apart at 15-minute resolution is a gap: two runs.
		const gapped = buildChart(readings('15m', [every15[0]!, every15[8]!]));
		expect(gapped.series[0]!.line).toMatch(new RegExp(`^M${left} [\\d.]+ M${width - right} [\\d.]+$`));
		expect(m.series[0]!.band.endsWith('Z')).toBe(true);
		expect(m.empty).toBe(false);
		expect(m.xTicks.map((t) => t.label)).toContain('07:00');
		expect(m.yTicks.length).toBeGreaterThan(2);
	});

	it('widens the scale for readings beyond the limits and draws no band for raw readings', () => {
		const r = readings('raw', [pt('2026-12-08T06:00:00Z', -5000), pt('2026-12-08T06:01:00Z', 15000)]);
		const m = buildChart(r);
		const ys = m.series[0]!.line.match(/ ([\d.]+)/g)!.map((s) => Number(s.trim()));
		for (const yv of ys) {
			expect(yv).toBeGreaterThanOrEqual(m.box.top);
			expect(yv).toBeLessThanOrEqual(m.box.height - m.box.bottom);
		}
		expect(m.series[0]!.band).toBe('');
		expect(m.yTicks.some((t) => t.label.startsWith('−'))).toBe(true);
	});

	it('reports an empty chart', () => {
		expect(buildChart(readings('raw', [])).empty).toBe(true);
	});
});
