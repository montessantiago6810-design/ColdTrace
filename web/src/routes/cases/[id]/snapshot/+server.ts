import { error } from '@sveltejs/kit';
import { COLDTRACE_API_URL } from '$app/env/private';
import { apiBaseUrl } from '#lib/api.ts';
import { openApiDownload } from '#lib/server/coldtrace.ts';
import { pickOrg } from '#lib/session.ts';
import type { RequestHandler } from './$types';

const idRe = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

/** Downloads the snapshot bytes exactly as stored, for checking with sha256sum. */
export const GET: RequestHandler = async ({ locals, url, params, fetch }) => {
	if (!locals.user || !locals.credentials) error(401, 'Sign in first.');
	const org = pickOrg(locals.user, 'cases:read', url.searchParams.get('org'));
	if (!org || !idRe.test(params.id)) error(404, 'Case not found.');
	const res = await openApiDownload(
		fetch,
		apiBaseUrl(COLDTRACE_API_URL),
		`/api/v1/orgs/${encodeURIComponent(org.orgSlug)}/cases/${params.id}/snapshot`,
		locals.credentials
	);
	if (!res.ok) error(res.status === 404 ? 404 : 503, res.status === 404 ? 'Case not found.' : 'The snapshot could not be downloaded.');
	const headers = new Headers({ 'content-type': 'application/json', 'cache-control': 'no-store', 'x-content-type-options': 'nosniff' });
	for (const name of ['content-disposition', 'x-snapshot-sha256', 'x-snapshot-format', 'x-snapshot-verified']) {
		const v = res.response.headers.get(name);
		if (v) headers.set(name, v);
	}
	return new Response(res.response.body, { headers });
};
