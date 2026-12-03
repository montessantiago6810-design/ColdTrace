import { callApi, csrfCookie, isToken, sessionCookie, type Credentials } from './coldtrace.ts';
import { toSessionUser, type SessionUser } from '../session.ts';

/** The subset of SvelteKit's Cookies used here. */
export interface CookieJar {
	get(name: string): string | undefined;
	set(name: string, value: string, opts: { path: string; httpOnly: boolean; sameSite: 'lax'; secure: boolean; expires?: Date }): void;
	delete(name: string, opts: { path: string }): void;
}

export function storeCredentials(cookies: CookieJar, c: Credentials, expires: Date, secure: boolean): void {
	const opts = { path: '/', httpOnly: true, sameSite: 'lax' as const, secure, expires };
	cookies.set(sessionCookie, c.token, opts);
	cookies.set(csrfCookie, c.csrf, opts);
}

export function clearCredentials(cookies: CookieJar): void {
	cookies.delete(sessionCookie, { path: '/' });
	cookies.delete(csrfCookie, { path: '/' });
}

export interface ResolvedSession {
	user: SessionUser | null;
	credentials: Credentials | null;
}

/**
 * Looks up the signed-in user for a request. A session the API no longer
 * accepts (expired, idle, signed out, user disabled) clears the cookies;
 * an unreachable API leaves them alone and treats the request as anonymous.
 */
export async function resolveSession(fetchFn: typeof fetch, baseUrl: string, cookies: CookieJar): Promise<ResolvedSession> {
	const token = cookies.get(sessionCookie);
	const csrf = cookies.get(csrfCookie);
	if (!token && !csrf) return { user: null, credentials: null };
	if (!isToken(token) || !isToken(csrf)) {
		clearCredentials(cookies);
		return { user: null, credentials: null };
	}
	const credentials = { token, csrf };
	const res = await callApi(fetchFn, baseUrl, '/api/v1/auth/session', { auth: credentials });
	if (!res.ok) {
		if (res.error.status === 401) clearCredentials(cookies);
		return { user: null, credentials: null };
	}
	const user = toSessionUser(res.data);
	return user ? { user, credentials } : { user: null, credentials: null };
}
