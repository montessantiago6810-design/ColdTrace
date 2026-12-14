/** Pipeline health shapes (internal/api.PipelineJSON) and their labels. */
import { formatAge } from './board.ts';

export const statusValues = ['ok', 'idle', 'warning', 'critical'] as const;
export type Status = (typeof statusValues)[number];

export interface Check {
	id: string;
	status: Status;
	message: string;
}

export interface Counts {
	received: number;
	inserted: number;
	duplicates: number;
	dropped: number;
}

export interface DeadJob {
	id: number;
	kind: string;
	event: string;
	attempts: number;
	lastError: string;
	createdAt: string;
	finishedAt: string;
}

export interface StaleDevice {
	deviceId: string;
	serial: string;
	shipmentId: string;
	shipmentReference: string;
	lastReadingAt: string | null;
}

export interface Pipeline {
	generatedAt: string;
	status: Status;
	checks: Check[];
	policy: { liveWindowSeconds: number; staleAfterSeconds: number };
	ingest: {
		lastReceivedAt: string | null;
		liveReadings: number;
		lagP50Ms: number | null;
		lagP95Ms: number | null;
		last24h: Counts;
		hours: (Counts & { hour: string })[];
	};
	evaluator: { liveAssignments: number; neverChecked: number; oldestCheckAt: string | null; maxWatermarkLagSeconds: number | null };
	jobs: { queued: number; retrying: number; running: number; dead: number; oldestDueAt: string | null; recentDead: DeadJob[] };
	outbox: { pending: number; oldestAt: string | null };
	devices: { watched: number; staleCount: number; stale: StaleDevice[] };
}

export const statusLabels: Record<Status, string> = {
	ok: 'Healthy',
	idle: 'Nothing to check',
	warning: 'Needs attention',
	critical: 'Not working'
};

export const checkLabels: Record<string, string> = {
	ingest_lag: 'Live data delay',
	dropped_readings: 'Readings dropped',
	evaluator: 'Rule evaluation',
	notification_delivery: 'Notification delivery',
	dead_jobs: 'Failed notifications',
	stale_sensors: 'Quiet sensors'
};

export const eventLabels: Record<string, string> = {
	'alert.opened': 'New alert',
	'alert.escalated': 'Escalation',
	'alert.acknowledged': 'Acknowledgment',
	'alert.resolved': 'Resolution',
	'shipment.post_close_data': 'Readings after close',
	'case.opened': 'Case opened'
};

const isObj = (v: unknown): v is Record<string, unknown> => typeof v === 'object' && v !== null;
const isStr = (v: unknown): v is string => typeof v === 'string';
const isNum = (v: unknown): v is number => typeof v === 'number' && Number.isFinite(v);
const isNullable = <T>(v: unknown, f: (x: unknown) => x is T): v is T | null => v === null || f(v);
const isStatus = (v: unknown): v is Status => (statusValues as readonly unknown[]).includes(v);

function isCounts(v: unknown): v is Counts {
	return isObj(v) && isNum(v.received) && isNum(v.inserted) && isNum(v.duplicates) && isNum(v.dropped);
}

function isCheck(v: unknown): v is Check {
	return isObj(v) && isStr(v.id) && isStatus(v.status) && isStr(v.message);
}

function isDeadJob(v: unknown): v is DeadJob {
	return (
		isObj(v) && isNum(v.id) && isStr(v.kind) && (v.event === undefined || isStr(v.event)) && isNum(v.attempts) &&
		isStr(v.lastError) && isStr(v.createdAt) && isStr(v.finishedAt)
	);
}

function isStaleDevice(v: unknown): v is StaleDevice {
	return (
		isObj(v) && isStr(v.deviceId) && isStr(v.serial) && isStr(v.shipmentId) && isStr(v.shipmentReference) &&
		isNullable(v.lastReadingAt, isStr)
	);
}

/** Validates GET /pipeline; list rows that do not parse are dropped. */
export function toPipeline(v: unknown): Pipeline | null {
	if (!isObj(v) || !isStr(v.generatedAt) || !isStatus(v.status) || !Array.isArray(v.checks)) return null;
	const { policy: p, ingest: i, evaluator: e, jobs: j, outbox: o, devices: d } = v;
	if (!isObj(p) || !isNum(p.liveWindowSeconds) || !isNum(p.staleAfterSeconds)) return null;
	if (!isObj(i) || !isNullable(i.lastReceivedAt, isStr) || !isNum(i.liveReadings) || !isNullable(i.lagP50Ms, isNum) ||
		!isNullable(i.lagP95Ms, isNum) || !isCounts(i.last24h) || !Array.isArray(i.hours)) return null;
	if (!isObj(e) || !isNum(e.liveAssignments) || !isNum(e.neverChecked) || !isNullable(e.oldestCheckAt, isStr) ||
		!isNullable(e.maxWatermarkLagSeconds, isNum)) return null;
	if (!isObj(j) || !isNum(j.queued) || !isNum(j.retrying) || !isNum(j.running) || !isNum(j.dead) ||
		!isNullable(j.oldestDueAt, isStr) || !Array.isArray(j.recentDead)) return null;
	if (!isObj(o) || !isNum(o.pending) || !isNullable(o.oldestAt, isStr)) return null;
	if (!isObj(d) || !isNum(d.watched) || !isNum(d.staleCount) || !Array.isArray(d.stale)) return null;
	return {
		generatedAt: v.generatedAt,
		status: v.status,
		checks: v.checks.filter(isCheck),
		policy: { liveWindowSeconds: p.liveWindowSeconds, staleAfterSeconds: p.staleAfterSeconds },
		ingest: {
			lastReceivedAt: i.lastReceivedAt,
			liveReadings: i.liveReadings,
			lagP50Ms: i.lagP50Ms,
			lagP95Ms: i.lagP95Ms,
			last24h: i.last24h,
			hours: i.hours.filter((h: unknown): h is Counts & { hour: string } => isCounts(h) && isStr((h as { hour?: unknown }).hour))
		},
		evaluator: { liveAssignments: e.liveAssignments, neverChecked: e.neverChecked, oldestCheckAt: e.oldestCheckAt, maxWatermarkLagSeconds: e.maxWatermarkLagSeconds },
		jobs: {
			queued: j.queued,
			retrying: j.retrying,
			running: j.running,
			dead: j.dead,
			oldestDueAt: j.oldestDueAt,
			recentDead: j.recentDead.filter(isDeadJob).map((x) => ({ ...x, event: x.event ?? '' }))
		},
		outbox: { pending: o.pending, oldestAt: o.oldestAt },
		devices: { watched: d.watched, staleCount: d.staleCount, stale: d.stale.filter(isStaleDevice) }
	};
}

/** "1.5 s", "820 ms", "3 min"; "—" when unknown. */
export function formatLag(ms: number | null): string {
	if (ms === null) return '—';
	if (ms < 1000) return `${Math.round(ms)} ms`;
	if (ms < 60_000) return `${(Math.round(ms / 100) / 10).toString()} s`;
	return formatAge(ms / 1000);
}

/** How long ago an instant was, relative to the report time ("never" when null). */
export function ago(at: string | null, now: string): string {
	if (at === null) return 'never';
	const s = (Date.parse(now) - Date.parse(at)) / 1000;
	if (!Number.isFinite(s)) return '—';
	return s < 1 ? 'just now' : `${formatAge(s)} ago`;
}

/** Share of dropped readings, e.g. "0.8 %", for the 24-hour summary. */
export function dropShare(c: Counts): string {
	if (c.received === 0) return '0 %';
	const pct = (c.dropped / c.received) * 100;
	return `${pct < 0.1 && pct > 0 ? '<0.1' : (Math.round(pct * 10) / 10).toString()} %`;
}

/** What a dead job was about, in words. */
export function deadJobLabel(j: DeadJob): string {
	if (j.kind === 'notify') return `${eventLabels[j.event] ?? j.event ?? 'Event'} notification`;
	return j.kind;
}
