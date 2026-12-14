/**
 * Server-side client for the ColdTrace Go API.
 *
 * The browser never talks to the API directly. The dashboard keeps the API
 * session token and its CSRF token in its own HttpOnly cookies and forwards
 * them on each server-side call, so neither is readable by page scripts.
 */

/** Dashboard cookies holding the API session token and CSRF token. */
export const sessionCookie = 'ct_session';
export const csrfCookie = 'ct_csrf';

/** Cookie names the Go API uses (internal/auth.CookieName / SecureCookieName). */
const apiCookieNames = ['coldtrace_session', '__Host-coldtrace_session'] as const;

/** Session and CSRF tokens are base64url, 43 characters for 256 bits. */
const tokenRe = /^[A-Za-z0-9_-]{20,128}$/;

export interface ApiError {
	status: number;
	code: string;
	message: string;
	fields?: Record<string, string>;
	requestId?: string;
}

export type ApiResult<T> =
	| { ok: true; status: number; data: T; headers: Headers }
	| { ok: false; error: ApiError };

export interface Credentials {
	token: string;
	csrf: string;
}

export interface CallOptions {
	method?: 'GET' | 'POST';
	body?: unknown;
	auth?: Credentials | null;
	timeoutMs?: number;
}

export function isToken(value: unknown): value is string {
	return typeof value === 'string' && tokenRe.test(value);
}

function toApiError(status: number, body: unknown, requestId: string | null): ApiError {
	const b = (typeof body === 'object' && body !== null ? body : {}) as Record<string, unknown>;
	const err: ApiError = {
		status,
		code: typeof b.code === 'string' ? b.code : 'http_' + status,
		message: typeof b.message === 'string' ? b.message : `API answered ${status}`
	};
	if (typeof b.fields === 'object' && b.fields !== null) {
		const fields: Record<string, string> = {};
		for (const [k, v] of Object.entries(b.fields)) if (typeof v === 'string') fields[k] = v;
		err.fields = fields;
	}
	const rid = typeof b.requestId === 'string' ? b.requestId : requestId;
	if (rid) err.requestId = rid;
	return err;
}

/**
 * Calls the API. Never throws: network failures and timeouts become a 503
 * `api_unreachable` error so pages can show a message instead of crashing.
 */
export async function callApi<T>(
	fetchFn: typeof fetch,
	baseUrl: string,
	path: string,
	opts: CallOptions = {}
): Promise<ApiResult<T>> {
	const method = opts.method ?? 'GET';
	const headers = new Headers({ accept: 'application/json' });
	let body: string | undefined;
	if (opts.body !== undefined) {
		headers.set('content-type', 'application/json');
		body = JSON.stringify(opts.body);
	}
	if (opts.auth) {
		// The API reads one cookie name depending on whether it runs with
		// Secure cookies; send the token under both.
		headers.set('cookie', apiCookieNames.map((n) => `${n}=${opts.auth!.token}`).join('; '));
		if (method !== 'GET') headers.set('x-csrf-token', opts.auth.csrf);
	}

	let response: Response;
	try {
		response = await fetchFn(baseUrl + path, {
			method,
			headers,
			body,
			redirect: 'manual',
			// Writes wait longer than the API's own 5 s broker round trip, so a
			// slow broker shows up as the API's 503 rather than a dashboard timeout
			// that leaves the outcome unknown.
			signal: AbortSignal.timeout(opts.timeoutMs ?? (method === 'GET' ? 5000 : 15000))
		});
	} catch {
		return { ok: false, error: { status: 503, code: 'api_unreachable', message: 'The ColdTrace API did not answer.' } };
	}

	let parsed: unknown = null;
	if (response.status !== 204) {
		try {
			parsed = await response.json();
		} catch {
			parsed = null;
		}
	}
	if (!response.ok) return { ok: false, error: toApiError(response.status, parsed, response.headers.get('x-request-id')) };
	return { ok: true, status: response.status, data: parsed as T, headers: response.headers };
}

/** Finds the API session token in Set-Cookie headers. */
export function sessionTokenFrom(setCookies: readonly string[]): string | null {
	for (const header of setCookies) {
		const pair = header.split(';')[0] ?? '';
		const eq = pair.indexOf('=');
		if (eq < 0) continue;
		const name = pair.slice(0, eq).trim();
		const value = pair.slice(eq + 1).trim();
		if ((apiCookieNames as readonly string[]).includes(name) && isToken(value)) return value;
	}
	return null;
}

export type SignInResult =
	| { ok: true; credentials: Credentials; session: unknown; expiresAt: Date }
	| { ok: false; status: number; message: string };

/** Maps API sign-in failures to a message for the form. Never includes the password. */
function signInMessage(err: ApiError): string {
	switch (err.code) {
		case 'invalid_credentials':
			return 'Email or password is wrong.';
		case 'too_many_attempts':
			return 'Too many failed sign-ins for this email. Try again in a few minutes.';
		case 'api_unreachable':
			return 'Sign-in is unavailable right now. Try again shortly.';
		default:
			return err.status >= 500 ? 'Sign-in is unavailable right now. Try again shortly.' : 'Sign-in failed.';
	}
}

/** Signs in with the API and returns the tokens to keep in dashboard cookies. */
export async function signIn(
	fetchFn: typeof fetch,
	baseUrl: string,
	email: string,
	password: string
): Promise<SignInResult> {
	const res = await callApi<{ csrfToken?: unknown; expiresAt?: unknown }>(fetchFn, baseUrl, '/api/v1/auth/login', {
		method: 'POST',
		body: { email, password }
	});
	if (!res.ok) return { ok: false, status: res.error.status === 429 ? 429 : res.error.status >= 500 ? 503 : 400, message: signInMessage(res.error) };

	const token = sessionTokenFrom(res.headers.getSetCookie());
	const csrf = res.data?.csrfToken;
	const expiresAt = new Date(String(res.data?.expiresAt));
	if (!token || !isToken(csrf) || Number.isNaN(expiresAt.getTime())) {
		return { ok: false, status: 503, message: 'Sign-in is unavailable right now. Try again shortly.' };
	}
	return { ok: true, credentials: { token, csrf }, session: res.data, expiresAt };
}

export type StreamResult = { ok: true; response: Response } | { ok: false; status: number };

/**
 * Opens a Server-Sent Events stream on the API with the dashboard's
 * credentials. The returned response body is passed to the browser as it
 * is; aborting `signal` (the browser went away) closes the upstream stream.
 */
export async function openApiStream(
	fetchFn: typeof fetch,
	baseUrl: string,
	path: string,
	auth: Credentials,
	signal: AbortSignal
): Promise<StreamResult> {
	const headers = new Headers({ accept: 'text/event-stream' });
	headers.set('cookie', apiCookieNames.map((n) => `${n}=${auth.token}`).join('; '));
	let response: Response;
	try {
		response = await fetchFn(baseUrl + path, { headers, redirect: 'manual', signal });
	} catch {
		return { ok: false, status: 503 };
	}
	const type = response.headers.get('content-type') ?? '';
	if (!response.ok || !type.startsWith('text/event-stream') || response.body === null) {
		await response.body?.cancel().catch(() => {});
		return { ok: false, status: response.ok ? 502 : response.status };
	}
	return { ok: true, response };
}

/** Downloads a file from the API with the dashboard's credentials, body untouched. */
export async function openApiDownload(fetchFn: typeof fetch, baseUrl: string, path: string, auth: Credentials): Promise<StreamResult> {
	const headers = new Headers({ cookie: apiCookieNames.map((n) => `${n}=${auth.token}`).join('; ') });
	let response: Response;
	try {
		response = await fetchFn(baseUrl + path, { headers, redirect: 'manual', signal: AbortSignal.timeout(30000) });
	} catch {
		return { ok: false, status: 503 };
	}
	if (!response.ok || response.body === null) {
		await response.body?.cancel().catch(() => {});
		return { ok: false, status: response.status };
	}
	return { ok: true, response };
}
