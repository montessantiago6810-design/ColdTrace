/**
 * QA dispositions of case files (internal/api.DispositionJSON). A quality
 * reviewer records one decision per case after re-entering their password;
 * the record can never change. The API reports whether the record still
 * matches its SHA-256 (recordIntact).
 */

export type Decision = 'release' | 'quarantine' | 'reject';

export const decisions: readonly { value: Decision; label: string; hint: string }[] = [
	{ value: 'release', label: 'Release', hint: 'The product may be used.' },
	{ value: 'quarantine', label: 'Quarantine', hint: 'Hold the product until further testing or a stability assessment.' },
	{ value: 'reject', label: 'Reject', hint: 'The product must not be used.' }
];

export interface Disposition {
	id: string;
	decision: Decision;
	rationale: string;
	snapshotSha256: string;
	reauthenticatedAt: string;
	decidedByName: string;
	decidedAt: string;
	recordSha256: string;
	recordIntact: boolean;
}

const isObj = (v: unknown): v is Record<string, unknown> => typeof v === 'object' && v !== null && !Array.isArray(v);
const isStr = (v: unknown): v is string => typeof v === 'string';

export function isDecision(v: unknown): v is Decision {
	return decisions.some((d) => d.value === v);
}

export function decisionLabel(d: Decision): string {
	return decisions.find((x) => x.value === d)?.label ?? d;
}

/** Reads a disposition from the API, or null when the shape is wrong. */
export function toDisposition(v: unknown): Disposition | null {
	if (!isObj(v)) return null;
	const { id, decision, rationale, snapshotSha256, reauthenticatedAt, decidedByName, decidedAt, recordSha256, recordIntact } = v;
	if (
		!isStr(id) ||
		!isDecision(decision) ||
		!isStr(rationale) ||
		!isStr(snapshotSha256) ||
		!isStr(reauthenticatedAt) ||
		!isStr(decidedByName) ||
		!isStr(decidedAt) ||
		!isStr(recordSha256) ||
		typeof recordIntact !== 'boolean'
	) {
		return null;
	}
	return { id, decision, rationale, snapshotSha256, reauthenticatedAt, decidedByName, decidedAt, recordSha256, recordIntact };
}

/** Messages for the API's refusal codes. */
export const dispositionMessages: Record<string, string> = {
	reauthentication_failed: 'The password is wrong. The decision was not recorded.',
	too_many_attempts: 'Too many wrong passwords. Wait a few minutes before trying again.',
	disposition_exists: 'This case already has its disposition; reload the page to see it.',
	snapshot_mismatch: 'The evidence snapshot you decided on is not the one stored with the case. Reload the page.',
	snapshot_not_verified: 'The evidence snapshot does not match its hash, so no decision can be recorded on it.',
	validation_failed: 'Choose a decision and write the rationale.'
};
