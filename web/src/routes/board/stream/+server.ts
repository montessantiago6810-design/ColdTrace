import { COLDTRACE_API_URL } from '$app/env/private';
import { apiBaseUrl } from '#lib/api.ts';
import { openApiStream } from '#lib/server/coldtrace.ts';
import { pickOrg } from '#lib/session.ts';
import type { RequestHandler } from './$types';

/**
 * Passes the API's change stream for one organization through to the
 * browser. The API token stays in this server; the browser only sees
 * change notices (kind and id) and refetches the board through the page
 * load, which checks permissions again.
 */
export const GET: RequestHandler = async ({ locals, url, fetch, request }) => {
	if (!locals.user || !locals.credentials) return new Response('sign in first', { status: 401 });
	const org = pickOrg(locals.user, 'shipments:read', url.searchParams.get('org'));
	if (!org) return new Response('no access', { status: 403 });

	const res = await openApiStream(
		fetch,
		apiBaseUrl(COLDTRACE_API_URL),
		`/api/v1/orgs/${encodeURIComponent(org.orgSlug)}/stream`,
		locals.credentials,
		request.signal
	);
	if (!res.ok) {
		// 401 tells the page to stop retrying and sign in again; anything else
		// lets EventSource retry later.
		const status = res.status === 401 ? 401 : res.status === 403 || res.status === 404 ? 403 : 503;
		return new Response('stream unavailable', { status });
	}
	return new Response(res.response.body, {
		headers: {
			'content-type': 'text/event-stream',
			'cache-control': 'no-store',
			'x-accel-buffering': 'no'
		}
	});
};
