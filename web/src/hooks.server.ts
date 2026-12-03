import type { Handle } from '@sveltejs/kit/hooks';
import { COLDTRACE_API_URL } from '$app/env/private';
import { apiBaseUrl } from '#lib/api.ts';
import { resolveSession } from '#lib/server/auth.ts';

export const handle: Handle = async ({ event, resolve }) => {
	const { user, credentials } = await resolveSession(event.fetch, apiBaseUrl(COLDTRACE_API_URL), event.cookies);
	event.locals.user = user;
	event.locals.credentials = credentials;
	const response = await resolve(event);
	response.headers.set('x-content-type-options', 'nosniff');
	response.headers.set('referrer-policy', 'same-origin');
	response.headers.set('x-frame-options', 'DENY');
	// Pages show per-user data (and device credentials once); never cache them.
	if (user) response.headers.set('cache-control', 'no-store');
	return response;
};
