/**
 * Geometry for the readings chart: plain SVG paths, no chart library.
 * Times are on x, temperatures (milli-°C) on y. Lines break across gaps
 * so missing data never looks like a smooth reading.
 */
import type { ShipmentReadings } from './shipments.ts';

export interface ChartBox {
	width: number;
	height: number;
	left: number;
	right: number;
	top: number;
	bottom: number;
}

export const defaultBox: ChartBox = { width: 720, height: 280, left: 56, right: 12, top: 12, bottom: 28 };

export interface Tick {
	pos: number;
	label: string;
}

export interface SeriesPaths {
	serial: string;
	/** Average line, one "M…L…" run per stretch without gaps. */
	line: string;
	/** Min–max band (buckets only), one closed polygon per stretch. */
	band: string;
	points: number;
}

export interface ChartModel {
	box: ChartBox;
	minLimitY: number;
	maxLimitY: number;
	xTicks: Tick[];
	yTicks: Tick[];
	series: SeriesPaths[];
	empty: boolean;
}

const bucketMs: Record<string, number> = { raw: 0, '1m': 60_000, '15m': 900_000 };

/** A gap is longer than 3 buckets (or 5 minutes for raw readings). */
export function gapThresholdMs(resolution: string): number {
	return Math.max(3 * (bucketMs[resolution] ?? 0), 5 * 60_000);
}

/** Splits points into runs whose neighbours are at most `gapMs` apart. */
export function splitRuns<T extends { t: string }>(points: readonly T[], gapMs: number): T[][] {
	const runs: T[][] = [];
	let prev = Number.NaN;
	for (const p of points) {
		const t = Date.parse(p.t);
		if (runs.length === 0 || !(t - prev <= gapMs)) runs.push([]);
		runs[runs.length - 1]!.push(p);
		prev = t;
	}
	return runs;
}

function niceStep(span: number, target: number): number {
	const raw = span / Math.max(1, target);
	const mag = 10 ** Math.floor(Math.log10(raw));
	for (const m of [1, 2, 2.5, 5, 10]) if (m * mag >= raw) return m * mag;
	return 10 * mag;
}

const round1 = (v: number) => Math.round(v * 10) / 10;

export function buildChart(r: ShipmentReadings, box: ChartBox = defaultBox): ChartModel {
	const x0 = Date.parse(r.from);
	const x1 = Date.parse(r.to);
	let lo = r.limits.minCMilli;
	let hi = r.limits.maxCMilli;
	for (const s of r.series) {
		for (const p of s.points) {
			lo = Math.min(lo, p.minCMilli);
			hi = Math.max(hi, p.maxCMilli);
		}
	}
	const pad = Math.max(500, (hi - lo) * 0.1);
	lo -= pad;
	hi += pad;
	const plotW = box.width - box.left - box.right;
	const plotH = box.height - box.top - box.bottom;
	const x = (t: number) => round1(box.left + ((t - x0) / Math.max(1, x1 - x0)) * plotW);
	const y = (milli: number) => round1(box.top + ((hi - milli) / (hi - lo)) * plotH);

	const step = niceStep(hi - lo, 5);
	const yTicks: Tick[] = [];
	for (let v = Math.ceil(lo / step) * step; v <= hi; v += step) {
		yTicks.push({ pos: y(v), label: (v / 1000).toFixed(step < 1000 ? 1 : 0).replace(/^-/, '−') });
	}
	const xTicks: Tick[] = [];
	const hourMs = 3_600_000;
	const xStep = niceStep((x1 - x0) / hourMs, 6) * hourMs;
	if (Number.isFinite(xStep) && xStep > 0) {
		for (let t = Math.ceil(x0 / xStep) * xStep; t <= x1; t += xStep) {
			const iso = new Date(t).toISOString();
			const sameDay = new Date(x0).toISOString().slice(0, 10) === new Date(x1).toISOString().slice(0, 10);
			xTicks.push({ pos: x(t), label: sameDay ? iso.slice(11, 16) : iso.slice(5, 10) + ' ' + iso.slice(11, 16) });
		}
	}

	const gap = gapThresholdMs(r.resolution);
	const series = r.series.map((s) => {
		const runs = splitRuns(s.points, gap);
		const line = runs
			.map((run) => run.map((p, i) => `${i === 0 ? 'M' : 'L'}${x(Date.parse(p.t))} ${y(p.avgCMilli)}`).join(' '))
			.join(' ');
		const band =
			r.resolution === 'raw'
				? ''
				: runs
						.map((run) => {
							const top = run.map((p, i) => `${i === 0 ? 'M' : 'L'}${x(Date.parse(p.t))} ${y(p.maxCMilli)}`);
							const bottom = [...run].reverse().map((p) => `L${x(Date.parse(p.t))} ${y(p.minCMilli)}`);
							return [...top, ...bottom, 'Z'].join(' ');
						})
						.join(' ');
		return { serial: s.deviceSerial, line, band, points: s.points.length };
	});
	return {
		box,
		minLimitY: y(r.limits.minCMilli),
		maxLimitY: y(r.limits.maxCMilli),
		xTicks,
		yTicks,
		series,
		empty: series.every((s) => s.points === 0)
	};
}
