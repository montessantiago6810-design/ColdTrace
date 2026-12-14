import { error, redirect } from '@sveltejs/kit';
import { COLDTRACE_API_URL } from '$app/env/private';
import { apiBaseUrl } from '#lib/api.ts';
import { isCaseSummary } from '#lib/cases.ts';
import { callApi } from '#lib/server/coldtrace.ts';
import { orgsWith, pickOrg } from '#lib/session.ts';
import type { PageServerLoad } from './$types';

export const load: PageServerLoad = async ({ locals, url, fetch }) => {
	if (!locals.user || !locals.credentials) redirect(303, '/login');
	const org = pickOrg(locals.user, 'cases:read', url.searchParams.get('org'));
	if (!org) error(403, 'You do not have access to any case files.');

	const res = await callApi<{ cases?: unknown }>(fetch, apiBaseUrl(COLDTRACE_API_URL), `/api/v1/orgs/${encodeURIComponent(org.orgSlug)}/cases?limit=100`, {
		auth: locals.credentials
	});
	if (!res.ok) {
		if (res.error.status === 401) redirect(303, '/login');
		error(res.error.status === 403 || res.error.status === 404 ? res.error.status : 503, 'Cases could not be loaded.');
	}
	return {
		org: { slug: org.orgSlug, name: org.orgName },
		orgs: orgsWith(locals.user, 'cases:read').map((m) => ({ slug: m.orgSlug, name: m.orgName })),
		cases: Array.isArray(res.data?.cases) ? res.data.cases.filter(isCaseSummary) : []
	};
};
