import { describe, expect, it } from 'vitest';
import { issuePlace, issueText, segments, toDraft, toDraftList, toFacts } from './drafts.ts';

const draft = {
	id: 'd1',
	caseId: 'c1',
	kind: 'summary',
	status: 'draft',
	aiGenerated: true,
	envelopeSha256: 'a'.repeat(64),
	provider: 'mock',
	model: 'coldtrace-mock-summarizer-1',
	promptVersion: 'incident-summary.v1',
	promptSha256: 'b'.repeat(64),
	content: { summary: 'Above range [S1-E1].', timeline: [{ factId: 'S1-E1', text: 'x' }], openQuestions: [], limitations: ['gap'] },
	factRefs: ['S1-E1'],
	issues: [],
	usage: { promptTokens: 10, completionTokens: 5, latencyMs: 12 },
	createdBy: 'u1',
	createdByName: 'Quinn',
	createdAt: '2026-12-15T10:00:00Z',
	decidedBy: null,
	decidedAt: null
};

describe('drafts', () => {
	it('reads drafts and refuses ones that are not labelled AI-generated', () => {
		expect(toDraft(draft)?.content?.summary).toBe('Above range [S1-E1].');
		expect(toDraft({ ...draft, aiGenerated: false })).toBeNull();
		expect(toDraft({ ...draft, status: 'released' })).toBeNull();
		expect(toDraft({ ...draft, status: 'rejected', content: null, issues: [{ code: 'unsupported_number', path: 'summary' }] })?.issues).toHaveLength(1);
		const list = toDraftList({ drafts: [draft, { id: 'broken' }], enabled: true });
		expect(list?.drafts.map((d) => d.id)).toEqual(['d1']);
		expect(toDraftList({ drafts: [] })).toBeNull();
	});

	it('reads the facts envelope', () => {
		const facts = toFacts({ sha256: 'f'.repeat(64), envelope: { facts: [{ id: 'S1-E1', kind: 'episode', text: 't', values: [{ name: 'n', unit: 'min', display: '34' }] }] } });
		expect(facts?.facts[0]?.id).toBe('S1-E1');
		expect(toFacts({ sha256: 'x', envelope: { facts: [{ id: 1 }] } })).toBeNull();
	});

	it('splits citations of known facts only', () => {
		const known = new Set(['S1-E1', 'PROFILE']);
		expect(segments('Out [S1-E1] and [PROFILE].', known)).toEqual([
			{ text: 'Out ' },
			{ text: 'S1-E1', factId: 'S1-E1' },
			{ text: ' and ' },
			{ text: 'PROFILE', factId: 'PROFILE' },
			{ text: '.' }
		]);
		expect(segments('See [S9-E1]', known)).toEqual([{ text: 'See [S9-E1]' }]);
		expect(segments('', known)).toEqual([]);
	});

	it('explains issues in words', () => {
		expect(issueText('unsupported_number')).toContain('number');
		expect(issueText('new_code')).toBe('new code');
		expect(issuePlace('timeline[2].text')).toBe('timeline entry 3');
		expect(issuePlace('summary')).toBe('summary');
		expect(issuePlace('$')).toBe('the whole answer');
	});
});
