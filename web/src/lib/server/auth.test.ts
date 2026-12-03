import { describe, expect, it, vi } from 'vitest';
import { clearCredentials, resolveSession, storeCredentials, type CookieJar } from './auth.ts';

const token = 'A'.repeat(43);
const csrf = 'B'.repeat(43);

function jar(initial: Record<string, string> = {}) {
	const values = new Map(Object.entries(initial));
	const set = vi.fn((name: string, value: string, _opts?: unknown) => void values.set(name, value));
	const del = vi.fn((name: string) => void values.delete(name));
	const cookies: CookieJar = { get: (n) => values.get(n), set, delete: del };
	return { cookies, values, set, del };
}

const session = {
	user: { id: 'u1', email: 'devi@nordic.test', displayName: 'Devi' },
	memberships: [{ orgId: 'o1', orgSlug: 'nordic', orgName: 'Nordic', roles: ['device_admin'], permissions: ['devices:write'] }]
};

describe('resolveSession', () => {
	it('is anonymous without cookies and does not call the API', async () => {
		const fetchFn = vi.fn();
		expect(await resolveSession(fetchFn, 'http://api', jar().cookies)).toEqual({ user: null, credentials: null });
		expect(fetchFn).not.toHaveBeenCalled();
	});

	it('clears malformed cookies without calling the API', async () => {
		const j = jar({ ct_session: 'x;y', ct_csrf: csrf });
		const fetchFn = vi.fn();
		expect((await resolveSession(fetchFn, 'http://api', j.cookies)).user).toBeNull();
		expect(fetchFn).not.toHaveBeenCalled();
		expect(j.values.size).toBe(0);
	});

	it('returns the user for a live session', async () => {
		const j = jar({ ct_session: token, ct_csrf: csrf });
		const fetchFn = vi.fn(async () => Response.json(session));
		const res = await resolveSession(fetchFn, 'http://api', j.cookies);
		expect(res.user).toMatchObject({ name: 'Devi', roles: ['device_admin'] });
		expect(res.credentials).toEqual({ token, csrf });
	});

	it('clears cookies when the API rejects the session', async () => {
		const j = jar({ ct_session: token, ct_csrf: csrf });
		const fetchFn = vi.fn(async () => Response.json({ code: 'unauthenticated' }, { status: 401 }));
		expect((await resolveSession(fetchFn, 'http://api', j.cookies)).user).toBeNull();
		expect(j.values.size).toBe(0);
	});

	it('keeps cookies when the API is down', async () => {
		const j = jar({ ct_session: token, ct_csrf: csrf });
		const fetchFn = vi.fn(async () => {
			throw new TypeError('fetch failed');
		});
		expect((await resolveSession(fetchFn, 'http://api', j.cookies)).user).toBeNull();
		expect(j.values.size).toBe(2);
	});
});

describe('storeCredentials / clearCredentials', () => {
	it('sets HttpOnly, SameSite=Lax cookies that expire with the session', () => {
		const j = jar();
		const expires = new Date('2026-12-03T22:00:00Z');
		storeCredentials(j.cookies, { token, csrf }, expires, true);
		for (const call of j.set.mock.calls) {
			expect(call[2]).toEqual({ path: '/', httpOnly: true, sameSite: 'lax', secure: true, expires });
		}
		expect(j.values.get('ct_session')).toBe(token);
		clearCredentials(j.cookies);
		expect(j.values.size).toBe(0);
	});
});
