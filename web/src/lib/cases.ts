/**
 * Case file shapes (internal/api.CaseJSON, CaseDetailJSON and the
 * internal/cases.Snapshot it carries) and the geometry of the case chart.
 *
 * The chart is drawn only from the frozen snapshot: the in-range band from
 * the pinned profile limits, one line per sensor that breaks wherever the
 * evaluator found a gap, gaps shaded as unknown time, door-open stretches
 * and excursion episodes as strips under the plot.
 */
import { splitRuns, type ChartBox, type Tick } from './chart.ts';
import { formatTemp, formatUtc } from './shipments.ts';

export interface CaseSummary {
	id: string;
	reference: string;
	shipmentId: string;
	shipmentReference: string;
	alertId: string | null;
	title: string;
	note?: string;
	snapshotFormat: string;
	snapshotSha256: string;
	snapshotBytes: number;
	readings: number;
	createdBy: string;
	createdByName: string;
	createdAt: string;
}

export interface SnapshotReading {
	at: string;
	seq: number;
	tempCMilli: number;
	doorOpen: boolean | null;
}

export interface SnapshotGap {
	kind: string;
	from: string;
	to: string;
	durationMs: number;
}

export interface SnapshotEpisode {
	direction: 'high' | 'low';
	start: string;
	end: string;
	durationMs: number;
	open: boolean;
	peakCMilli: number;
}

export interface SnapshotAssignment {
	id: string;
	deviceId: string;
	deviceSerial: string;
	deviceName: string;
	from: string;
	to: string | null;
	readings: SnapshotReading[];
	evaluation: {
		id: number;
		gapThresholdMin: number;
		result: { engineVersion: string; windowStart: string; windowEnd: string; episodes: SnapshotEpisode[] | null; gaps: SnapshotGap[] | null };
	} | null;
}

export interface SnapshotAlert {
	id: string;
	assignmentId: string;
	ruleId: string;
	rule: string;
	direction?: string;
	episodeStart: string;
	episodeEnd: string;
	status: string;
	escalationLevel: number;
	openedAt: string;
}

export interface Snapshot {
	format: string;
	caseId: string;
	reference: string;
	alertId: string | null;
	title: string;
	capturedAt: string;
	capturedBy: string;
	shipment: { id: string; reference: string; status: string; plannedStart: string; plannedEnd: string; actualStart: string | null; actualEnd: string | null };
	profile: { code: string; name: string; version: number; minCMilli: number; maxCMilli: number; maxExcursionMin: number; maxCumulativeMin: number };
	assignments: SnapshotAssignment[];
	alerts: SnapshotAlert[];
}

export interface CaseDetail extends CaseSummary {
	verified: boolean;
	snapshot: Snapshot | null;
}

export const snapshotFormat = 'coldtrace-case-snapshot/1';

const isObj = (v: unknown): v is Record<string, unknown> => typeof v === 'object' && v !== null;
const isStr = (v: unknown): v is string => typeof v === 'string';
const isNum = (v: unknown): v is number => typeof v === 'number' && Number.isFinite(v);

export function isCaseSummary(v: unknown): v is CaseSummary {
	return (
		isObj(v) &&
		isStr(v.id) &&
		isStr(v.reference) &&
		isStr(v.shipmentId) &&
		isStr(v.shipmentReference) &&
		(v.alertId === null || isStr(v.alertId)) &&
		isStr(v.title) &&
		isStr(v.snapshotSha256) &&
		/^[0-9a-f]{64}$/.test(v.snapshotSha256) &&
		isNum(v.snapshotBytes) &&
		isNum(v.readings) &&
		isStr(v.createdByName) &&
		isStr(v.createdAt)
	);
}

function isReading(v: unknown): v is SnapshotReading {
	return isObj(v) && isStr(v.at) && isNum(v.seq) && isNum(v.tempCMilli) && (v.doorOpen === null || typeof v.doorOpen === 'boolean');
}

function isAssignment(v: unknown): v is SnapshotAssignment {
	return (
		isObj(v) &&
		isStr(v.id) &&
		isStr(v.deviceSerial) &&
		isStr(v.from) &&
		(v.to === null || isStr(v.to)) &&
		Array.isArray(v.readings) &&
		v.readings.every(isReading) &&
		(v.evaluation === null || (isObj(v.evaluation) && isNum(v.evaluation.gapThresholdMin) && isObj(v.evaluation.result)))
	);
}

export function isSnapshot(v: unknown): v is Snapshot {
	if (!isObj(v) || v.format !== snapshotFormat || !isStr(v.capturedAt) || !isObj(v.shipment) || !isObj(v.profile)) return false;
	const p = v.profile;
	return (
		isNum(p.minCMilli) &&
		isNum(p.maxCMilli) &&
		Array.isArray(v.assignments) &&
		v.assignments.every(isAssignment) &&
		Array.isArray(v.alerts)
	);
}

/** Validates GET /cases/{id}. A snapshot that fails the shape check counts as not verified. */
export function toCaseDetail(v: unknown): CaseDetail | null {
	if (!isCaseSummary(v)) return null;
	const raw = v as unknown as Record<string, unknown>;
	const snapshot = raw.verified === true && isSnapshot(raw.snapshot) ? raw.snapshot : null;
	return { ...v, verified: snapshot !== null, snapshot };
}

/** Where a temperature sits against the profile limits (limits are exclusive). */
export function rangeOf(milli: number, minCMilli: number, maxCMilli: number): 'above' | 'below' | 'in' {
	if (milli > maxCMilli) return 'above';
	if (milli < minCMilli) return 'below';
	return 'in';
}

export interface Span {
	x: number;
	width: number;
	label: string;
}

export interface CaseSeries {
	serial: string;
	line: string;
	points: number;
}

export interface CaseChartModel {
	box: ChartBox;
	/** In-range band between the profile limits. */
	band: { y: number; height: number };
	maxLimitY: number;
	minLimitY: number;
	xTicks: Tick[];
	yTicks: Tick[];
	series: CaseSeries[];
	gaps: Span[];
	doors: Span[];
	episodes: (Span & { direction: 'high' | 'low' })[];
	/** y of the door and episode strips under the plot. */
	doorY: number;
	episodeY: number;
	empty: boolean;
}

export const caseBox: ChartBox = { width: 760, height: 320, left: 56, right: 12, top: 12, bottom: 56 };

const round1 = (v: number) => Math.round(v * 10) / 10;

function niceStep(span: number, target: number): number {
	const raw = span / Math.max(1, target);
	const mag = 10 ** Math.floor(Math.log10(raw));
	for (const m of [1, 2, 2.5, 5, 10]) if (m * mag >= raw) return m * mag;
	return 10 * mag;
}

/** Consecutive door-open readings of one sensor as [start, end) stretches. */
export function doorStretches(readings: readonly SnapshotReading[]): { from: string; to: string }[] {
	const out: { from: string; to: string }[] = [];
	let open: string | null = null;
	for (let i = 0; i < readings.length; i++) {
		const r = readings[i]!;
		if (r.doorOpen === true && open === null) open = r.at;
		if (r.doorOpen !== true && open !== null) {
			out.push({ from: open, to: r.at });
			open = null;
		}
	}
	if (open !== null) out.push({ from: open, to: readings[readings.length - 1]!.at });
	return out;
}

/** Time span drawn: assignment starts to the last reading or the capture time. */
export function chartWindow(s: Snapshot): { from: number; to: number } {
	let from = Number.POSITIVE_INFINITY;
	let to = Number.NEGATIVE_INFINITY;
	const captured = Date.parse(s.capturedAt);
	for (const a of s.assignments) {
		from = Math.min(from, Date.parse(a.from));
		to = Math.max(to, Math.min(a.to ? Date.parse(a.to) : captured, captured));
		for (const r of a.readings) {
			const t = Date.parse(r.at);
			from = Math.min(from, t);
			to = Math.max(to, t);
		}
	}
	if (!Number.isFinite(from) || !Number.isFinite(to) || to <= from) {
		const start = Date.parse(s.shipment.actualStart ?? s.shipment.plannedStart);
		return { from: start, to: Math.max(start + 3_600_000, captured) };
	}
	return { from, to };
}

export function buildCaseChart(s: Snapshot, box: ChartBox = caseBox): CaseChartModel {
	const { from: x0, to: x1 } = chartWindow(s);
	let lo = s.profile.minCMilli;
	let hi = s.profile.maxCMilli;
	for (const a of s.assignments) {
		for (const r of a.readings) {
			lo = Math.min(lo, r.tempCMilli);
			hi = Math.max(hi, r.tempCMilli);
		}
	}
	const pad = Math.max(500, (hi - lo) * 0.1);
	lo -= pad;
	hi += pad;
	const plotW = box.width - box.left - box.right;
	const plotBottom = box.height - box.bottom;
	const plotH = plotBottom - box.top;
	const clampT = (t: number) => Math.min(Math.max(t, x0), x1);
	const x = (t: number) => round1(box.left + ((clampT(t) - x0) / Math.max(1, x1 - x0)) * plotW);
	const y = (milli: number) => round1(box.top + ((hi - milli) / (hi - lo)) * plotH);
	const span = (from: string, to: string, label: string): Span => {
		const a = x(Date.parse(from));
		const b = x(Date.parse(to));
		return { x: a, width: Math.max(1, round1(b - a)), label };
	};

	const step = niceStep(hi - lo, 5);
	const yTicks: Tick[] = [];
	for (let v = Math.ceil(lo / step) * step; v <= hi; v += step) {
		yTicks.push({ pos: y(v), label: (v / 1000).toFixed(step < 1000 ? 1 : 0).replace(/^-/, '−') });
	}
	const xTicks: Tick[] = [];
	const hourMs = 3_600_000;
	const xStep = niceStep((x1 - x0) / hourMs, 6) * hourMs;
	const sameDay = new Date(x0).toISOString().slice(0, 10) === new Date(x1).toISOString().slice(0, 10);
	if (Number.isFinite(xStep) && xStep > 0) {
		for (let t = Math.ceil(x0 / xStep) * xStep; t <= x1; t += xStep) {
			const iso = new Date(t).toISOString();
			xTicks.push({ pos: x(t), label: sameDay ? iso.slice(11, 16) : iso.slice(5, 10) + ' ' + iso.slice(11, 16) });
		}
	}

	const series: CaseSeries[] = [];
	const gaps: Span[] = [];
	const doors: Span[] = [];
	const episodes: CaseChartModel['episodes'] = [];
	for (const a of s.assignments) {
		const gapMs = (a.evaluation?.gapThresholdMin ?? 15) * 60_000;
		const runs = splitRuns(
			a.readings.map((r) => ({ t: r.at, v: r.tempCMilli })),
			gapMs
		);
		series.push({
			serial: a.deviceSerial,
			points: a.readings.length,
			line: runs.map((run) => run.map((p, i) => `${i === 0 ? 'M' : 'L'}${x(Date.parse(p.t))} ${y(p.v)}`).join(' ')).join(' ')
		});
		for (const g of a.evaluation?.result.gaps ?? []) {
			gaps.push(span(g.from, g.to, `${a.deviceSerial}: no readings ${formatUtc(g.from)} → ${formatUtc(g.to)}`));
		}
		for (const d of doorStretches(a.readings)) {
			doors.push(span(d.from, d.to, `${a.deviceSerial}: door open ${formatUtc(d.from)} → ${formatUtc(d.to)}`));
		}
		for (const e of a.evaluation?.result.episodes ?? []) {
			const words = e.direction === 'high' ? 'above range' : 'below range';
			episodes.push({
				...span(e.start, e.end, `${a.deviceSerial}: ${words} ${formatUtc(e.start)} → ${formatUtc(e.end)}, peak ${formatTemp(e.peakCMilli)}`),
				direction: e.direction
			});
		}
	}

	const maxLimitY = y(s.profile.maxCMilli);
	const minLimitY = y(s.profile.minCMilli);
	return {
		box,
		band: { y: maxLimitY, height: round1(minLimitY - maxLimitY) },
		maxLimitY,
		minLimitY,
		xTicks,
		yTicks,
		series,
		gaps,
		doors,
		episodes,
		doorY: plotBottom + 22,
		episodeY: plotBottom + 36,
		empty: series.every((sr) => sr.points === 0)
	};
}

export interface TableRow {
	at: string;
	serial: string;
	seq: number;
	temp: string;
	range: 'above' | 'below' | 'in';
	door: string;
}

/** The table alternative to the chart: every reading, oldest first. */
export function readingRows(s: Snapshot): TableRow[] {
	const rows: (TableRow & { t: number })[] = [];
	for (const a of s.assignments) {
		for (const r of a.readings) {
			rows.push({
				t: Date.parse(r.at),
				at: r.at,
				serial: a.deviceSerial,
				seq: r.seq,
				temp: formatTemp(r.tempCMilli),
				range: rangeOf(r.tempCMilli, s.profile.minCMilli, s.profile.maxCMilli),
				door: r.doorOpen === null ? '—' : r.doorOpen ? 'open' : 'closed'
			});
		}
	}
	rows.sort((a, b) => a.t - b.t || a.serial.localeCompare(b.serial) || a.seq - b.seq);
	return rows.map(({ t: _t, ...row }) => row);
}

export const rangeLabels = { above: 'Above range', below: 'Below range', in: 'In range' } as const;

/** Short form of a SHA-256 for headings: first and last 8 hex digits. */
export function shortHash(hex: string): string {
	return hex.length === 64 ? `${hex.slice(0, 8)}…${hex.slice(-8)}` : hex;
}

/** An ISO time to the second, e.g. "2026-12-08 06:00:30 UTC". */
export function formatUtcSeconds(iso: string): string {
	const d = new Date(iso);
	if (Number.isNaN(d.getTime())) return '—';
	return d.toISOString().slice(0, 19).replace('T', ' ') + ' UTC';
}

/** An alert offered in the "open a case" form (from GET /alerts?shipmentId=). */
export interface AlertOption {
	id: string;
	ruleId: string;
	ruleText: string;
	status: string;
	episodeStart: string;
}

export function toAlertOption(v: unknown): AlertOption | null {
	if (!isObj(v) || !isStr(v.id) || !isStr(v.ruleId) || !isStr(v.status) || !isStr(v.episodeStart)) return null;
	return { id: v.id, ruleId: v.ruleId, ruleText: isStr(v.ruleText) ? v.ruleText : v.ruleId, status: v.status, episodeStart: v.episodeStart };
}

export interface CaseForm {
	alertId: string;
	title: string;
	note: string;
}

const uuidRe = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

export function readCaseForm(form: FormData): CaseForm {
	const str = (k: string) => String(form.get(k) ?? '');
	return { alertId: str('alertId'), title: str('title'), note: str('note') };
}

/** Checks the form like the API does and builds the request body. */
export function caseRequest(shipmentId: string, f: CaseForm): { body: Record<string, unknown>; fields: Record<string, string> } {
	const fields: Record<string, string> = {};
	const title = f.title.trim();
	if (!title) fields.title = 'Give the case a title.';
	else if ([...title].length > 200) fields.title = 'Keep the title to 200 characters.';
	else if (/[\u0000-\u001f\u007f]/.test(title)) fields.title = 'The title must be one line.';
	const note = f.note.trim();
	if ([...note].length > 2000) fields.note = 'Keep the note to 2,000 characters.';
	if (f.alertId && !uuidRe.test(f.alertId)) fields.alertId = 'Choose an alert from the list.';
	const body: Record<string, unknown> = { shipmentId, title };
	if (note) body.note = note;
	if (f.alertId) body.alertId = f.alertId;
	return { body, fields };
}
