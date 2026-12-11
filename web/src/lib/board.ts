/** Dispatcher board shapes (internal/api.BoardJSON) and their labels. */
import { formatTemp } from './shipments.ts';

export const freshnessValues = ['fresh', 'delayed', 'stale', 'no_data', 'no_sensor'] as const;
export type Freshness = (typeof freshnessValues)[number];

export const reasonValues = [
	'escalated_alert',
	'open_alert',
	'stale_data',
	'no_data',
	'no_sensor',
	'acknowledged_alert',
	'delayed_data',
	'awaiting_close'
] as const;
export type Reason = (typeof reasonValues)[number];

export interface BoardEntry {
	shipmentId: string;
	reference: string;
	status: 'planned' | 'in_transit' | 'delivered';
	profileCode: string;
	profileName: string;
	plannedStart: string;
	plannedEnd: string;
	actualStart: string | null;
	openAlerts: number;
	acknowledgedAlerts: number;
	maxEscalation: number;
	oldestOpenAlertAt: string | null;
	activeSensors: number;
	lastReadingAt: string | null;
	lastTempCMilli: number | null;
	dataAgeSeconds: number | null;
	freshness: Freshness;
	tier: number;
	reasons: Reason[];
	cases: number;
}

export interface Board {
	generatedAt: string;
	policy: { freshWithinSeconds: number; staleAfterSeconds: number };
	truncated: boolean;
	entries: BoardEntry[];
}

export const freshnessLabels: Record<Freshness, string> = {
	fresh: 'Live',
	delayed: 'Delayed',
	stale: 'Stale',
	no_data: 'No data yet',
	no_sensor: 'No sensor'
};

export const reasonLabels: Record<Reason, string> = {
	escalated_alert: 'Escalated alert nobody acknowledged',
	open_alert: 'Alert waiting for acknowledgment',
	stale_data: 'Sensor data is stale',
	no_data: 'No readings received yet',
	no_sensor: 'In transit without an assigned sensor',
	acknowledged_alert: 'Alert being handled',
	delayed_data: 'Sensor data is late',
	awaiting_close: 'Delivered, waiting for QA to close'
};

/** Card urgency for styling: lower tiers are more urgent (internal/board.Tier). */
export function urgency(tier: number): 'critical' | 'warning' | 'watch' | 'calm' {
	if (tier <= 1) return 'critical';
	if (tier === 2) return 'warning';
	if (tier <= 4) return 'watch';
	return 'calm';
}

const isObj = (v: unknown): v is Record<string, unknown> => typeof v === 'object' && v !== null;
const isStr = (v: unknown): v is string => typeof v === 'string';
const isNum = (v: unknown): v is number => typeof v === 'number' && Number.isFinite(v);
const isNullable = <T>(v: unknown, f: (x: unknown) => x is T): v is T | null => v === null || f(v);

export function isBoardEntry(v: unknown): v is BoardEntry {
	if (!isObj(v)) return false;
	return (
		isStr(v.shipmentId) &&
		isStr(v.reference) &&
		(v.status === 'planned' || v.status === 'in_transit' || v.status === 'delivered') &&
		isStr(v.profileCode) &&
		isStr(v.profileName) &&
		isStr(v.plannedStart) &&
		isStr(v.plannedEnd) &&
		isNullable(v.actualStart, isStr) &&
		isNum(v.openAlerts) &&
		isNum(v.acknowledgedAlerts) &&
		isNum(v.maxEscalation) &&
		isNullable(v.oldestOpenAlertAt, isStr) &&
		isNum(v.activeSensors) &&
		isNullable(v.lastReadingAt, isStr) &&
		isNullable(v.lastTempCMilli, isNum) &&
		isNullable(v.dataAgeSeconds, isNum) &&
		(freshnessValues as readonly unknown[]).includes(v.freshness) &&
		isNum(v.tier) &&
		Array.isArray(v.reasons) &&
		v.reasons.every((r) => (reasonValues as readonly unknown[]).includes(r)) &&
		isNum(v.cases)
	);
}

/** Validates GET /board; entries that do not parse are dropped. */
export function toBoard(v: unknown): Board | null {
	if (!isObj(v) || !isStr(v.generatedAt) || !Array.isArray(v.entries) || !isObj(v.policy)) return null;
	const p = v.policy;
	if (!isNum(p.freshWithinSeconds) || !isNum(p.staleAfterSeconds)) return null;
	return {
		generatedAt: v.generatedAt,
		policy: { freshWithinSeconds: p.freshWithinSeconds, staleAfterSeconds: p.staleAfterSeconds },
		truncated: v.truncated === true,
		entries: v.entries.filter(isBoardEntry)
	};
}

/** "45 s", "12 min", "3 h 5 min", "2 d 4 h". */
export function formatAge(seconds: number | null): string {
	if (seconds === null || !Number.isFinite(seconds)) return '—';
	const s = Math.max(0, Math.round(seconds));
	if (s < 60) return `${s} s`;
	const m = Math.floor(s / 60);
	if (m < 60) return `${m} min`;
	const h = Math.floor(m / 60);
	if (h < 48) return m % 60 ? `${h} h ${m % 60} min` : `${h} h`;
	const d = Math.floor(h / 24);
	return h % 24 ? `${d} d ${h % 24} h` : `${d} d`;
}

/** One line about the newest reading, e.g. "5.2 °C, 2 min ago". */
export function lastReadingText(e: BoardEntry): string {
	if (e.activeSensors === 0) return 'No sensor assigned now';
	if (e.lastReadingAt === null || e.lastTempCMilli === null) return 'No readings yet';
	return `${formatTemp(e.lastTempCMilli)}, ${formatAge(e.dataAgeSeconds)} ago`;
}

/** Counts per urgency for the summary line. */
export function summarize(entries: readonly BoardEntry[]): Record<'critical' | 'warning' | 'watch' | 'calm', number> {
	const out = { critical: 0, warning: 0, watch: 0, calm: 0 };
	for (const e of entries) out[urgency(e.tier)]++;
	return out;
}

/** Live stream events the board reacts to (internal/api/stream.go). */
export type StreamEvent = 'ready' | 'change' | 'resync' | 'heartbeat' | 'end';

/** True when an event means the board must be fetched again. */
export function needsRefresh(event: StreamEvent): boolean {
	return event === 'ready' || event === 'change' || event === 'resync';
}
