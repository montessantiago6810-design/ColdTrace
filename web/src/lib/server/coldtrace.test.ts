import { describe, expect, it, vi } from 'vitest';
import { callApi, sessionTokenFrom, signIn } from './coldtrace.ts';

const token = 'A'.repeat(43);
const csrf = 'B'.repeat(43);

function reply(status: number, body: unknown, headers: Record<string, string> | [string, string][] = {}) {
	return new Response(body === null ? null : JSON.stringify(body), { status, headers: new Headers(headers) });
}

describe('callApi', () => {
	it('forwards the session cookie and sends the CSRF token only on writes', async () => {
		const fetchFn = vi.fn(async () => reply(200, { ok: true }));
		await callApi(fetchFn, 'http://api', '/x', { auth: { token, csrf } });
		await callApi(fetchFn, 'http://api', '/y', { method: 'POST', body: { a: 1 }, auth: { token, csrf } });

		const [, get] = fetchFn.mock.calls[0] as unknown as [string, RequestInit];
		const [url, post] = fetchFn.mock.calls[1] as unknown as [string, RequestInit];
		const gh = new Headers(get.headers);
		const ph = new Headers(post.headers);
		expect(gh.get('cookie')).toContain(`coldtrace_session=${token}`);
		expect(gh.get('x-csrf-token')).toBeNull();
		expect(url).toBe('http://api/y');
		expect(ph.get('x-csrf-token')).toBe(csrf);
		expect(ph.get('content-type')).toBe('application/json');
		expect(post.body).toBe('{"a":1}');
	});

	it('maps the API error envelope', async () => {
		const fetchFn = vi.fn(async () =>
			reply(422, { code: 'validation_failed', message: 'bad', requestId: 'r1', fields: { serial: 'no', n: 3 } })
		);
		const res = await callApi(fetchFn, 'http://api', '/x');
		expect(res).toEqual({
			ok: false,
			error: { status: 422, code: 'validation_failed', message: 'bad', requestId: 'r1', fields: { serial: 'no' } }
		});
	});

	it('turns non-JSON errors and network failures into errors instead of throwing', async () => {
		const html = vi.fn(async () => new Response('<h1>Bad gateway</h1>', { status: 502 }));
		expect(await callApi(html, 'http://api', '/x')).toMatchObject({ ok: false, error: { status: 502, code: 'http_502' } });

		const down = vi.fn(async () => {
			throw new TypeError('fetch failed');
		});
		expect(await callApi(down, 'http://api', '/x')).toMatchObject({ ok: false, error: { status: 503, code: 'api_unreachable' } });
	});
});

describe('sessionTokenFrom', () => {
	it('finds the API session cookie under either name', () => {
		expect(sessionTokenFrom([`coldtrace_session=${token}; Path=/; HttpOnly`])).toBe(token);
		expect(sessionTokenFrom(['other=1', `__Host-coldtrace_session=${token}; Secure`])).toBe(token);
	});

	it('ignores other cookies and malformed values', () => {
		expect(sessionTokenFrom([`evil_coldtrace_session=${token}`])).toBeNull();
		expect(sessionTokenFrom(['coldtrace_session=short'])).toBeNull();
		expect(sessionTokenFrom(['coldtrace_session=a b c d e f g h i j k l m n o p q r s t'])).toBeNull();
		expect(sessionTokenFrom([])).toBeNull();
	});
});

describe('signIn', () => {
	const ok = () =>
		reply(200, { user: {}, csrfToken: csrf, expiresAt: '2026-12-03T22:00:00Z' }, [
			['set-cookie', `coldtrace_session=${token}; Path=/; HttpOnly; SameSite=Lax`]
		]);

	it('returns the session token, CSRF token and expiry', async () => {
		const res = await signIn(vi.fn(async () => ok()), 'http://api', 'devi@nordic.test', 'pw');
		expect(res).toMatchObject({ ok: true, credentials: { token, csrf } });
		if (res.ok) expect(res.expiresAt.toISOString()).toBe('2026-12-03T22:00:00.000Z');
	});

	it.each([
		[401, 'invalid_credentials', 400, 'Email or password is wrong.'],
		[429, 'too_many_attempts', 429, 'Too many failed sign-ins for this email. Try again in a few minutes.'],
		[500, 'internal', 503, 'Sign-in is unavailable right now. Try again shortly.']
	])('maps %i %s to a form message', async (status, code, want, message) => {
		const res = await signIn(vi.fn(async () => reply(status, { code, message: 'x' })), 'http://api', 'a@b.test', 'hunter2');
		expect(res).toEqual({ ok: false, status: want, message });
		expect(JSON.stringify(res)).not.toContain('hunter2');
	});

	it('refuses a success without a usable session cookie or CSRF token', async () => {
		const noCookie = vi.fn(async () => reply(200, { csrfToken: csrf, expiresAt: '2026-12-03T22:00:00Z' }));
		expect(await signIn(noCookie, 'http://api', 'a@b.test', 'pw')).toMatchObject({ ok: false, status: 503 });
		const noCsrf = vi.fn(async () =>
			reply(200, { expiresAt: '2026-12-03T22:00:00Z' }, [['set-cookie', `coldtrace_session=${token}`]])
		);
		expect(await signIn(noCsrf, 'http://api', 'a@b.test', 'pw')).toMatchObject({ ok: false, status: 503 });
	});
});
