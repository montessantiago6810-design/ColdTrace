import { describe, expect, it } from 'vitest';
import { ago, deadJobLabel, dropShare, formatLag, toPipeline } from './pipeline';

const sample = {
	generatedAt: '2026-12-14T12:00:00Z',
	status: 'warning',
	checks: [
		{ id: 'ingest_lag', status: 'ok', message: '95% of 40 live readings arrived within 2 s of being measured.' },
		{ id: 'dead_jobs', status: 'warning', message: '1 notifications failed every attempt.' },
		{ id: 'broken', status: 'purple', message: 'x' }
	],
	policy: { liveWindowSeconds: 900, staleAfterSeconds: 900, ingestLagWarnSeconds: 120, ingestLagCriticalSeconds: 600 },
	ingest: {
		lastReceivedAt: '2026-12-14T11:59:40Z',
		liveReadings: 40,
		lagP50Ms: 800,
		lagP95Ms: 1500,
		last24h: { received: 41, inserted: 39, duplicates: 1, dropped: 1 },
		hours: [{ hour: '2026-12-14T11:00:00Z', received: 41, inserted: 39, duplicates: 1, dropped: 1 }, { hour: 3 }]
	},
	evaluator: { liveAssignments: 2, neverChecked: 0, oldestCheckAt: '2026-12-14T11:59:55Z', maxWatermarkLagSeconds: 300 },
	jobs: {
		queued: 1,
		retrying: 1,
		running: 0,
		dead: 1,
		oldestDueAt: null,
		recentDead: [
			{ id: 7, kind: 'notify', event: 'alert.opened', attempts: 8, lastError: 'smtp down', createdAt: '2026-12-14T10:00:00Z', finishedAt: '2026-12-14T11:00:00Z' },
			{ id: 'x' }
		]
	},
	outbox: { pending: 0, oldestAt: null },
	devices: {
		watched: 2,
		staleCount: 1,
		stale: [{ deviceId: 'd1', serial: 'SN-9', shipmentId: 's1', shipmentReference: 'SHP-9', lastReadingAt: null }]
	}
};

describe('toPipeline', () => {
	it('reads the API answer and drops rows that do not parse', () => {
		const p = toPipeline(sample);
		expect(p?.status).toBe('warning');
		expect(p?.checks.map((c) => c.id)).toEqual(['ingest_lag', 'dead_jobs']);
		expect(p?.ingest.hours).toHaveLength(1);
		expect(p?.jobs.recentDead.map((j) => j.id)).toEqual([7]);
		expect(p?.devices.stale[0]?.shipmentReference).toBe('SHP-9');
	});

	it('refuses answers missing a section', () => {
		expect(toPipeline(null)).toBeNull();
		expect(toPipeline({ ...sample, status: 'great' })).toBeNull();
		expect(toPipeline({ ...sample, jobs: { ...sample.jobs, dead: '1' } })).toBeNull();
		expect(toPipeline({ ...sample, devices: undefined })).toBeNull();
		expect(toPipeline({ ...sample, ingest: { ...sample.ingest, lagP95Ms: 'slow' } })).toBeNull();
	});
});

describe('formatting', () => {
	it('formats lag', () => {
		expect(formatLag(null)).toBe('—');
		expect(formatLag(820)).toBe('820 ms');
		expect(formatLag(1500)).toBe('1.5 s');
		expect(formatLag(180_000)).toBe('3 min');
	});

	it('tells how long ago', () => {
		const now = '2026-12-14T12:00:00Z';
		expect(ago(null, now)).toBe('never');
		expect(ago('2026-12-14T12:00:00Z', now)).toBe('just now');
		expect(ago('2026-12-14T11:58:00Z', now)).toBe('2 min ago');
		expect(ago('nonsense', now)).toBe('—');
	});

	it('shows the dropped share', () => {
		expect(dropShare({ received: 0, inserted: 0, duplicates: 0, dropped: 0 })).toBe('0 %');
		expect(dropShare({ received: 41, inserted: 39, duplicates: 1, dropped: 1 })).toBe('2.4 %');
		expect(dropShare({ received: 10_000, inserted: 9999, duplicates: 0, dropped: 1 })).toBe('<0.1 %');
	});

	it('names dead jobs', () => {
		const j = { id: 1, kind: 'notify', event: 'alert.escalated', attempts: 8, lastError: '', createdAt: '', finishedAt: '' };
		expect(deadJobLabel(j)).toBe('Escalation notification');
		expect(deadJobLabel({ ...j, event: 'device.new_thing' })).toBe('device.new_thing notification');
		expect(deadJobLabel({ ...j, kind: 'export' })).toBe('export');
	});
});
