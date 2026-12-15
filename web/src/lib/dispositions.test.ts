import { describe, expect, it } from 'vitest';
import { decisionLabel, dispositionMessages, isDecision, toDisposition } from './dispositions.ts';

const disp = {
	id: 'd1',
	caseId: 'c1',
	decision: 'quarantine',
	rationale: 'Hold for stability data.',
	snapshotSha256: 'a'.repeat(64),
	reauthenticatedAt: '2026-12-15T10:00:00Z',
	decidedBy: 'u1',
	decidedByName: 'Quinn',
	decidedAt: '2026-12-15T10:00:01Z',
	recordSha256: 'b'.repeat(64),
	recordIntact: true
};

describe('dispositions', () => {
	it('reads a disposition', () => {
		expect(toDisposition(disp)?.decision).toBe('quarantine');
		expect(toDisposition({ ...disp, recordIntact: false })?.recordIntact).toBe(false);
	});

	it('refuses unknown decisions and wrong shapes', () => {
		expect(toDisposition({ ...disp, decision: 'destroy' })).toBeNull();
		expect(toDisposition({ ...disp, recordIntact: 'yes' })).toBeNull();
		expect(toDisposition(null)).toBeNull();
		expect(toDisposition([disp])).toBeNull();
	});

	it('labels decisions and explains refusals', () => {
		expect(isDecision('release')).toBe(true);
		expect(isDecision('Release')).toBe(false);
		expect(decisionLabel('reject')).toBe('Reject');
		expect(dispositionMessages.reauthentication_failed).toMatch(/not recorded/);
	});
});
