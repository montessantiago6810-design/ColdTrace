/**
 * AI incident summary drafts of a case file (internal/api.DraftJSON) and
 * the facts envelope they were checked against (internal/api.FactsJSON).
 *
 * Every draft is labelled as AI-generated. The API has already checked its
 * numbers, timestamps and fact IDs against the envelope; the panel shows
 * which facts each part cites so the reviewer can compare them side by side.
 */

export interface FactValue {
	name: string;
	unit: string;
	display: string;
}

export interface Fact {
	id: string;
	kind: string;
	text: string;
	values: FactValue[];
}

export interface Facts {
	sha256: string;
	facts: Fact[];
}

export interface DraftContent {
	summary: string;
	timeline: { factId: string; text: string }[];
	openQuestions: string[];
	limitations: string[];
}

export type DraftStatus = 'draft' | 'rejected' | 'accepted' | 'dismissed';

export interface Draft {
	id: string;
	status: DraftStatus;
	aiGenerated: true;
	envelopeSha256: string;
	provider: string;
	model: string;
	promptVersion: string;
	content: DraftContent | null;
	factRefs: string[];
	issues: { code: string; path: string }[];
	usage: { promptTokens: number; completionTokens: number; latencyMs: number };
	createdByName: string;
	createdAt: string;
	decidedByName?: string;
	decidedAt: string | null;
}

const isObj = (v: unknown): v is Record<string, unknown> => typeof v === 'object' && v !== null && !Array.isArray(v);
const isStr = (v: unknown): v is string => typeof v === 'string';
const isNum = (v: unknown): v is number => typeof v === 'number' && Number.isFinite(v);
const strList = (v: unknown): v is string[] => Array.isArray(v) && v.every(isStr);
const statuses: readonly string[] = ['draft', 'rejected', 'accepted', 'dismissed'];

function isFact(v: unknown): v is Fact {
	return (
		isObj(v) &&
		isStr(v.id) &&
		isStr(v.kind) &&
		isStr(v.text) &&
		Array.isArray(v.values) &&
		v.values.every((x) => isObj(x) && isStr(x.name) && isStr(x.unit) && isStr(x.display))
	);
}

/** Reads GET /cases/{id}/facts, or null. */
export function toFacts(v: unknown): Facts | null {
	if (!isObj(v) || !isStr(v.sha256) || !isObj(v.envelope)) return null;
	const facts = v.envelope.facts;
	if (!Array.isArray(facts) || !facts.every(isFact)) return null;
	return { sha256: v.sha256, facts };
}

function isContent(v: unknown): v is DraftContent {
	return (
		isObj(v) &&
		isStr(v.summary) &&
		Array.isArray(v.timeline) &&
		v.timeline.every((t) => isObj(t) && isStr(t.factId) && isStr(t.text)) &&
		strList(v.openQuestions) &&
		strList(v.limitations)
	);
}

/** Reads one DraftJSON, or null when it does not have the expected shape. */
export function toDraft(v: unknown): Draft | null {
	if (!isObj(v) || !isStr(v.id) || !isStr(v.status) || !statuses.includes(v.status) || v.aiGenerated !== true) return null;
	if (!isStr(v.envelopeSha256) || !isStr(v.provider) || !isStr(v.model) || !isStr(v.promptVersion)) return null;
	if (!(v.content === null || isContent(v.content)) || !strList(v.factRefs)) return null;
	if (!Array.isArray(v.issues) || !v.issues.every((i) => isObj(i) && isStr(i.code) && isStr(i.path))) return null;
	const u = v.usage;
	if (!isObj(u) || !isNum(u.promptTokens) || !isNum(u.completionTokens) || !isNum(u.latencyMs)) return null;
	if (!isStr(v.createdByName) || !isStr(v.createdAt) || !(v.decidedAt === null || isStr(v.decidedAt))) return null;
	return v as unknown as Draft;
}

/** Reads GET /cases/{id}/ai-drafts; drafts with an unexpected shape are dropped. */
export function toDraftList(v: unknown): { drafts: Draft[]; enabled: boolean } | null {
	if (!isObj(v) || !Array.isArray(v.drafts) || typeof v.enabled !== 'boolean') return null;
	return { drafts: v.drafts.map(toDraft).filter((d): d is Draft => d !== null), enabled: v.enabled };
}

/** A piece of draft text: plain, or a [FACT-ID] citation. */
export type Segment = { text: string; factId?: undefined } | { text: string; factId: string };

/** Splits text at [ID] citations of known facts; other brackets stay text. */
export function segments(text: string, known: ReadonlySet<string>): Segment[] {
	const out: Segment[] = [];
	const re = /\[([A-Za-z0-9][A-Za-z0-9-]*)\]/g;
	let last = 0;
	for (const m of text.matchAll(re)) {
		const id = m[1] ?? '';
		if (!known.has(id)) continue;
		if (m.index > last) out.push({ text: text.slice(last, m.index) });
		out.push({ text: id, factId: id });
		last = m.index + m[0].length;
	}
	if (last < text.length) out.push({ text: text.slice(last) });
	return out;
}

/** Plain-language explanation of a validator issue code. */
export function issueText(code: string): string {
	const texts: Record<string, string> = {
		invalid_json: 'the answer was not the expected JSON object',
		missing_field: 'a required part was missing',
		empty: 'a part was empty',
		too_long: 'a part was too long',
		too_many: 'a list had too many entries',
		unknown_fact_id: 'it cited a fact that does not exist',
		unknown_identifier: 'it named a rule, sensor or ID that is not in the facts',
		unsupported_number: 'it contained a number that is not in the cited facts',
		unsupported_time: 'it contained a time or date that is not in the facts',
		time_without_zone: 'it wrote a time without UTC',
		time_without_date: 'it wrote a clock time without its date',
		non_ascii_digit: 'it used non-ASCII digits',
		control_character: 'it contained hidden or control characters',
		markup_not_allowed: 'it contained markup',
		link_not_allowed: 'it contained a link'
	};
	return texts[code] ?? code.replaceAll('_', ' ');
}

/** Where in the draft an issue path points, in words. */
export function issuePlace(path: string): string {
	const m = /^(summary|timeline|openQuestions|limitations)(?:\[(\d+)\])?/.exec(path);
	if (!m) return 'the whole answer';
	const n = m[2] === undefined ? '' : ` ${Number(m[2]) + 1}`;
	return { summary: 'summary', timeline: 'timeline entry', openQuestions: 'open question', limitations: 'limitation' }[m[1] as string] + n;
}

export const statusLabel: Record<DraftStatus, string> = {
	draft: 'Waiting for review',
	rejected: 'Rejected by the fact check',
	accepted: 'Accepted',
	dismissed: 'Dismissed'
};
