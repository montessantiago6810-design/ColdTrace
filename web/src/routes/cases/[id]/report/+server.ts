import { error } from '@sveltejs/kit';
import { COLDTRACE_API_URL } from '$app/env/private';
import { apiBaseUrl } from '#lib/api.ts';
import { openApiDownload } from '#lib/server/coldtrace.ts';
import { pickOrg } from '#lib/session.ts';
import type { RequestHandler } from './$types';

const idRe = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

/** Downloads the shipment report CSV computed from the case's verified snapshot. */
export const GET: RequestHandler = async ({ locals, url, params, fetch }) => {
	if (!locals.user || !locals.credentials) error(401, 'Sign in first.');
	const org = pickOrg(locals.user, 'cases:read', url.searchParams.get('org'));
	if (!org || !idRe.test(params.id)) error(404, 'Case not found.');
	const res = await openApiDownload(
		fetch,
		apiBaseUrl(COLDTRACE_API_URL),
		`/api/v1/orgs/${encodeURIComponent(org.orgSlug)}/cases/${params.id}/report.csv`,
		locals.credentials
	);
	if (!res.ok) {
		if (res.status === 404) error(404, 'Case not found.');
		if (res.status === 409) error(409, 'The evidence snapshot does not match its hash, so no report is made from it.');
		error(503, 'The report could not be downloaded.');
	}
	const headers = new Headers({ 'content-type': 'text/csv; charset=utf-8', 'cache-control': 'no-store', 'x-content-type-options': 'nosniff' });
	for (const name of ['content-disposition', 'x-snapshot-sha256']) {
		const v = res.response.headers.get(name);
		if (v) headers.set(name, v);
	}
	return new Response(res.response.body, { headers });
};
