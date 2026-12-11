import { error, redirect } from '@sveltejs/kit';
import { COLDTRACE_API_URL } from '$app/env/private';
import { apiBaseUrl } from '#lib/api.ts';
import { toCaseDetail } from '#lib/cases.ts';
import { callApi } from '#lib/server/coldtrace.ts';
import { pickOrg } from '#lib/session.ts';
import type { PageServerLoad } from './$types';

const idRe = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

export const load: PageServerLoad = async ({ locals, url, params, fetch }) => {
	if (!locals.user || !locals.credentials) redirect(303, '/login');
	const org = pickOrg(locals.user, 'cases:read', url.searchParams.get('org'));
	if (!org) error(403, 'You do not have access to any case files.');
	if (!idRe.test(params.id)) error(404, 'Case not found.');

	const res = await callApi<unknown>(fetch, apiBaseUrl(COLDTRACE_API_URL), `/api/v1/orgs/${encodeURIComponent(org.orgSlug)}/cases/${params.id}`, {
		auth: locals.credentials,
		timeoutMs: 15000
	});
	if (!res.ok) {
		if (res.error.status === 401) redirect(303, '/login');
		error(res.error.status === 404 ? 404 : 503, res.error.status === 404 ? 'Case not found.' : 'The case could not be loaded.');
	}
	const detail = toCaseDetail(res.data);
	if (!detail) error(503, 'The case could not be loaded.');
	return { org: { slug: org.orgSlug, name: org.orgName }, case: detail };
};
