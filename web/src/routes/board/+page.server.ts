import { error, redirect } from '@sveltejs/kit';
import { COLDTRACE_API_URL } from '$app/env/private';
import { apiBaseUrl } from '#lib/api.ts';
import { toBoard } from '#lib/board.ts';
import { callApi } from '#lib/server/coldtrace.ts';
import { orgsWith, pickOrg } from '#lib/session.ts';
import type { PageServerLoad } from './$types';

export const load: PageServerLoad = async ({ locals, url, fetch, depends }) => {
	depends('app:board');
	if (!locals.user || !locals.credentials) redirect(303, '/login');
	const org = pickOrg(locals.user, 'shipments:read', url.searchParams.get('org'));
	if (!org) error(403, 'You do not have access to any shipments.');

	const res = await callApi<unknown>(fetch, apiBaseUrl(COLDTRACE_API_URL), `/api/v1/orgs/${encodeURIComponent(org.orgSlug)}/board`, {
		auth: locals.credentials
	});
	if (!res.ok) {
		if (res.error.status === 401) redirect(303, '/login');
		error(res.error.status === 403 || res.error.status === 404 ? res.error.status : 503, 'The board could not be loaded.');
	}
	const board = toBoard(res.data);
	if (!board) error(503, 'The board could not be loaded.');
	return {
		org: { slug: org.orgSlug, name: org.orgName },
		orgs: orgsWith(locals.user, 'shipments:read').map((m) => ({ slug: m.orgSlug, name: m.orgName })),
		board
	};
};
