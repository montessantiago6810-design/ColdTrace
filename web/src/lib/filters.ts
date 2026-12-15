/**
 * Shipment list filters (internal/shipments.Query) and AI filter
 * suggestions (internal/api.FilterSuggestionJSON).
 *
 * The URL query string is the filter: the same allowlisted names go to the
 * API. Values are checked here like the API checks them, so a bad link
 * drops the field instead of failing the page.
 */
import { shipmentStatuses, statusLabels, type ShipmentStatus } from './shipments.ts';

export const filterFields = ['status', 'mode', 'origin', 'destination', 'plannedFrom', 'plannedTo', 'alert'] as const;
export type FilterField = (typeof filterFields)[number];
export type Filter = Record<FilterField, string>;

export const modes = ['road', 'air', 'sea', 'rail'] as const;
export const modeLabels: Record<(typeof modes)[number], string> = { road: 'Road', air: 'Air', sea: 'Sea', rail: 'Rail' };

export const alertKinds = ['any', 'threshold', 'excursion_duration', 'cumulative_duration', 'data_gap', 'mean_kinetic_temperature'] as const;
export const alertLabels: Record<(typeof alertKinds)[number], string> = {
	any: 'Any alert',
	threshold: 'Threshold',
	excursion_duration: 'Excursion duration',
	cumulative_duration: 'Cumulative time out of range',
	data_gap: 'Data gap',
	mean_kinetic_temperature: 'Mean kinetic temperature'
};

export const fieldLabels: Record<FilterField, string> = {
	status: 'Status',
	mode: 'Mode',
	origin: 'From site',
	destination: 'To site',
	plannedFrom: 'Planned start from',
	plannedTo: 'Planned start until',
	alert: 'Has alert'
};

export const maxFilterText = 300;
const maxSite = 120;
const maxRangeDays = 366;
const dateRe = /^\d{4}-\d{2}-\d{2}$/;
// Control and format characters (the API refuses them in sites).
const hiddenRe = /[\p{Cc}\p{Cf}]/u;

export function emptyFilter(): Filter {
	return { status: '', mode: '', origin: '', destination: '', plannedFrom: '', plannedTo: '', alert: '' };
}

function validDate(s: string): boolean {
	if (!dateRe.test(s)) return false;
	const d = new Date(s + 'T00:00:00Z');
	return !Number.isNaN(d.getTime()) && d.toISOString().slice(0, 10) === s;
}

function dayNumber(s: string): number {
	return Date.parse(s + 'T00:00:00Z') / 86_400_000;
}

/** The problem with one field ('' when valid or empty). */
export function fieldProblem(field: FilterField, value: string, f?: Filter): string {
	if (value === '') return '';
	switch (field) {
		case 'status':
			return (shipmentStatuses as readonly string[]).includes(value) ? '' : 'Unknown status.';
		case 'mode':
			return (modes as readonly string[]).includes(value) ? '' : 'Unknown mode.';
		case 'alert':
			return (alertKinds as readonly string[]).includes(value) ? '' : 'Unknown alert kind.';
		case 'origin':
		case 'destination':
			if ([...value].length > maxSite) return 'At most 120 characters.';
			return hiddenRe.test(value) ? 'Remove control or hidden characters.' : '';
		case 'plannedFrom':
			return validDate(value) ? '' : 'Use a date like 2026-12-14.';
		case 'plannedTo': {
			if (!validDate(value)) return 'Use a date like 2026-12-14.';
			if (f && validDate(f.plannedFrom)) {
				const days = dayNumber(value) - dayNumber(f.plannedFrom) + 1;
				if (days < 1) return 'Must not be before the start date.';
				if (days > maxRangeDays) return 'The range may span at most 366 days.';
			}
			return '';
		}
	}
}

/** Reads the filter from a query string; invalid fields are dropped and named. */
export function readFilter(params: URLSearchParams): { filter: Filter; dropped: FilterField[] } {
	const filter = emptyFilter();
	for (const k of filterFields) {
		let v = params.get(k) ?? '';
		if (k === 'origin' || k === 'destination') v = v.trim();
		filter[k] = v;
	}
	const dropped: FilterField[] = [];
	for (const k of filterFields) {
		if (fieldProblem(k, filter[k], filter)) dropped.push(k);
	}
	for (const k of dropped) filter[k] = '';
	return { filter, dropped };
}

/** The set fields as query parameters, in allowlist order. */
export function filterParams(f: Filter): URLSearchParams {
	const q = new URLSearchParams();
	for (const k of filterFields) if (f[k]) q.set(k, f[k]);
	return q;
}

export interface FilterChip {
	field: FilterField;
	label: string;
	value: string;
}

/** Human-readable value of one field. */
export function valueLabel(field: FilterField, value: string): string {
	switch (field) {
		case 'status':
			return statusLabels[value as ShipmentStatus] ?? value;
		case 'mode':
			return modeLabels[value as (typeof modes)[number]] ?? value;
		case 'alert':
			return alertLabels[value as (typeof alertKinds)[number]] ?? value;
		default:
			return value;
	}
}

/** One chip per set field, in allowlist order. */
export function chipsFor(f: Filter): FilterChip[] {
	return filterFields.filter((k) => f[k] !== '').map((k) => ({ field: k, label: fieldLabels[k], value: valueLabel(k, f[k]) }));
}

export interface FilterSuggestion {
	aiGenerated: true;
	filter: Filter;
	unparsed: string[];
	provider: string;
	model: string;
	promptVersion: string;
	today: string;
}

/**
 * Checks an API suggestion. Fields outside the allowlist are ignored and
 * a value the dashboard would refuse makes the whole suggestion invalid.
 */
export function toSuggestion(raw: unknown): FilterSuggestion | null {
	if (typeof raw !== 'object' || raw === null) return null;
	const r = raw as Record<string, unknown>;
	if (r.aiGenerated !== true || typeof r.filter !== 'object' || r.filter === null) return null;
	const src = r.filter as Record<string, unknown>;
	const filter = emptyFilter();
	for (const k of filterFields) {
		const v = src[k];
		if (v === undefined) continue;
		if (typeof v !== 'string') return null;
		filter[k] = v;
	}
	for (const k of filterFields) if (fieldProblem(k, filter[k], filter)) return null;
	const unparsed = Array.isArray(r.unparsed) ? r.unparsed.filter((u): u is string => typeof u === 'string').slice(0, 10) : [];
	const str = (v: unknown) => (typeof v === 'string' ? v : '');
	return {
		aiGenerated: true,
		filter,
		unparsed,
		provider: str(r.provider),
		model: str(r.model),
		promptVersion: str(r.promptVersion),
		today: str(r.today)
	};
}

/** Messages for the filter-suggestion API errors. */
export const suggestionMessages: Record<string, string> = {
	validation_failed: `Describe the shipments in 1 to ${maxFilterText} characters.`,
	filter_rejected: 'The suggestion broke the filter rules and was discarded. Set the filters by hand.',
	ai_disabled: 'Natural-language filters are turned off. Set the filters by hand.',
	model_unavailable: 'The filter model did not answer. Try again or set the filters by hand.',
	rate_limited: 'Too many requests for this organization. Try again in a minute.'
};
