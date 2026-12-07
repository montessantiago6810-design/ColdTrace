/** Shipment shapes (internal/api.ShipmentJSON, ShipmentDetailJSON, AssignmentJSON). */
export const shipmentStatuses = ['planned', 'in_transit', 'delivered', 'closed', 'canceled'] as const;
export type ShipmentStatus = (typeof shipmentStatuses)[number];

export const statusLabels: Record<ShipmentStatus, string> = {
	planned: 'Planned',
	in_transit: 'In transit',
	delivered: 'Delivered',
	closed: 'Closed',
	canceled: 'Canceled'
};

export interface Limits {
	minCMilli: number;
	maxCMilli: number;
	maxExcursionMin: number;
	maxCumulativeMin: number;
	mktLimitCMilli: number | null;
	activationEnergyJPerMol: number;
}

export interface Shipment {
	id: string;
	reference: string;
	status: ShipmentStatus;
	profileId: string;
	profileVersion: number;
	plannedStart: string;
	plannedEnd: string;
	actualStart: string | null;
	actualEnd: string | null;
	closedAt: string | null;
	canceledAt: string | null;
	cancelReason?: string;
	version: number;
	createdAt: string;
}

export interface Leg {
	seq: number;
	origin: string;
	destination: string;
	mode: string;
	plannedDeparture: string;
	plannedArrival: string;
}

export interface ShipmentEvent {
	version: number;
	action: string;
	from?: string;
	to: string;
	reason?: string;
	at: string;
}

export interface Assignment {
	id: string;
	shipmentId: string;
	shipmentReference: string;
	deviceId: string;
	deviceSerial: string;
	deviceName: string;
	from: string;
	to: string | null;
	status: 'active' | 'withdrawn';
	createdAt: string;
	endedAt: string | null;
}

export interface ShipmentDetail extends Shipment {
	profile: { id: string; code: string; name: string; version: number; latestVersion: number; limits: Limits };
	legs: Leg[];
	events: ShipmentEvent[];
	assignments: Assignment[];
	canAssign: boolean;
}

const isObj = (v: unknown): v is Record<string, unknown> => typeof v === 'object' && v !== null;
const isStatus = (v: unknown): v is ShipmentStatus => (shipmentStatuses as readonly unknown[]).includes(v);

export function isShipment(v: unknown): v is Shipment {
	return (
		isObj(v) &&
		typeof v.id === 'string' &&
		typeof v.reference === 'string' &&
		isStatus(v.status) &&
		typeof v.plannedStart === 'string' &&
		typeof v.plannedEnd === 'string' &&
		typeof v.version === 'number'
	);
}

export function isShipmentDetail(v: unknown): v is ShipmentDetail {
	return (
		isShipment(v) &&
		isObj((v as unknown as Record<string, unknown>).profile) &&
		Array.isArray((v as unknown as Record<string, unknown>).legs) &&
		Array.isArray((v as unknown as Record<string, unknown>).events) &&
		Array.isArray((v as unknown as Record<string, unknown>).assignments)
	);
}

/** Reads a status filter from the URL; anything unknown means "all". */
export function statusFilter(raw: string | null): ShipmentStatus | '' {
	return isStatus(raw) ? raw : '';
}

/** Milli-degrees to "4.5 °C" (one decimal, a real minus sign). */
export function formatTemp(milli: number): string {
	const v = (milli / 1000).toFixed(1);
	return (v.startsWith('-') ? '−' + v.slice(1) : v) + ' °C';
}

/** An ISO time as "2026-12-08 06:00 UTC". */
export function formatUtc(iso: string | null | undefined): string {
	if (!iso) return '—';
	const d = new Date(iso);
	if (Number.isNaN(d.getTime())) return '—';
	return d.toISOString().slice(0, 16).replace('T', ' ') + ' UTC';
}

/** Assignment period in words. */
export function periodLabel(a: Pick<Assignment, 'from' | 'to' | 'status'>): string {
	const span = `${formatUtc(a.from)} → ${a.to ? formatUtc(a.to) : 'open'}`;
	return a.status === 'withdrawn' ? `${span} (withdrawn before it started)` : span;
}

/** The assignment form. Times are UTC (datetime-local inputs carry no zone). */
export interface AssignmentForm {
	deviceId: string;
	from: string;
	to: string;
}

const uuidRe = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;
const localRe = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}(:\d{2})?$/;

export function readAssignmentForm(form: FormData): AssignmentForm {
	const get = (k: string) => String(form.get(k) ?? '').trim();
	return { deviceId: get('deviceId'), from: get('from'), to: get('to') };
}

/** "2026-12-08T06:00" (UTC) → "2026-12-08T06:00:00Z"; "" stays "" (now / open). */
export function utcInputToRfc3339(value: string): string | null {
	if (value === '') return '';
	if (!localRe.test(value)) return null;
	const iso = (value.length === 16 ? value + ':00' : value) + 'Z';
	const d = new Date(iso);
	return Number.isNaN(d.getTime()) || d.toISOString().slice(0, 19) !== iso.slice(0, 19) ? null : iso;
}

/**
 * Checks the form before it is sent and returns the API body. The API
 * applies the real rules (no backdating, overlaps) again.
 */
export function assignmentRequest(f: AssignmentForm): { body: AssignmentForm; fields: Record<string, string> } {
	const fields: Record<string, string> = {};
	if (!uuidRe.test(f.deviceId)) fields.deviceId = 'choose a sensor';
	const from = utcInputToRfc3339(f.from);
	const to = utcInputToRfc3339(f.to);
	if (from === null) fields.from = 'must be a date and time (UTC)';
	if (to === null) fields.to = 'must be a date and time (UTC)';
	if (from && to && Date.parse(to) <= Date.parse(from)) fields.to = 'must be after the start';
	return { body: { deviceId: f.deviceId, from: from ?? '', to: to ?? '' }, fields };
}

/** Readings answer (internal/api.ShipmentReadingsJSON). */
export const resolutions = ['auto', 'raw', '1m', '15m'] as const;
export type Resolution = (typeof resolutions)[number];

export const resolutionLabels: Record<Resolution, string> = {
	auto: 'Automatic',
	raw: 'Every reading',
	'1m': '1-minute buckets',
	'15m': '15-minute buckets'
};

export function resolutionParam(raw: string | null): Resolution {
	return (resolutions as readonly unknown[]).includes(raw) ? (raw as Resolution) : 'auto';
}

export interface ReadingPoint {
	t: string;
	minCMilli: number;
	maxCMilli: number;
	avgCMilli: number;
	n: number;
	doorOpen: number;
}

export interface Series {
	deviceId: string;
	deviceSerial: string;
	deviceName: string;
	points: ReadingPoint[];
}

export interface ShipmentReadings {
	shipmentId: string;
	limits: Limits;
	resolution: Exclude<Resolution, 'auto'>;
	from: string;
	to: string;
	truncated: boolean;
	series: Series[];
}

export function isShipmentReadings(v: unknown): v is ShipmentReadings {
	return (
		isObj(v) &&
		isObj(v.limits) &&
		typeof v.from === 'string' &&
		typeof v.to === 'string' &&
		typeof v.resolution === 'string' &&
		Array.isArray(v.series) &&
		v.series.every((s) => isObj(s) && typeof s.deviceSerial === 'string' && Array.isArray(s.points))
	);
}

/** Per-series summary for the table under the chart. */
export interface SeriesSummary {
	serial: string;
	name: string;
	readings: number;
	min: number | null;
	max: number | null;
	outside: number;
}

/**
 * Counts readings and buckets outside the limits. For buckets, a bucket
 * counts as outside when its min or max is outside (the raw readings
 * decide the exact minutes later, in the rule engine).
 */
export function summarize(r: ShipmentReadings): SeriesSummary[] {
	return r.series.map((s) => {
		let min: number | null = null;
		let max: number | null = null;
		let readings = 0;
		let outside = 0;
		for (const p of s.points) {
			readings += p.n;
			min = min === null ? p.minCMilli : Math.min(min, p.minCMilli);
			max = max === null ? p.maxCMilli : Math.max(max, p.maxCMilli);
			if (p.minCMilli < r.limits.minCMilli || p.maxCMilli > r.limits.maxCMilli) outside++;
		}
		return { serial: s.deviceSerial, name: s.deviceName, readings, min, max, outside };
	});
}
