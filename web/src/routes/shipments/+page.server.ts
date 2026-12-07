import { error, redirect } from '@sveltejs/kit';
import { COLDTRACE_API_URL } from '$app/env/private';
import { apiBaseUrl } from '#lib/api.ts';
import { callApi } from '#lib/server/coldtrace.ts';
import { orgsWith, pickOrg } from '#lib/session.ts';
import { isShipment, statusFilter } from '#lib/shipments.ts';
import type { PageServerLoad } from './$types';

const cursorRe = /^[A-Za-z0-9_-]{1,200}$/;

export const load: PageServerLoad = async ({ locals, url, fetch }) => {
	if (!locals.user || !locals.credentials) redirect(303, '/login');
	const org = pickOrg(locals.user, 'shipments:read', url.searchParams.get('org'));
	if (!org) error(403, 'You do not have access to any shipments.');

	const status = statusFilter(url.searchParams.get('status'));
	const cursor = url.searchParams.get('cursor') ?? '';
	const query = new URLSearchParams({ limit: '25' });
	if (status) query.set('status', status);
	if (cursorRe.test(cursor)) query.set('cursor', cursor);

	const res = await callApi<{ shipments?: unknown; nextCursor?: unknown }>(
		fetch,
		apiBaseUrl(COLDTRACE_API_URL),
		`/api/v1/orgs/${encodeURIComponent(org.orgSlug)}/shipments?${query}`,
		{ auth: locals.credentials }
	);
	if (!res.ok) {
		if (res.error.status === 401) redirect(303, '/login');
		// A stale or tampered cursor: start again from the newest.
		if (res.error.code === 'validation_failed' && query.has('cursor')) {
			redirect(303, `/shipments?org=${encodeURIComponent(org.orgSlug)}${status ? '&status=' + status : ''}`);
		}
		error(res.error.status === 403 || res.error.status === 404 ? res.error.status : 503, 'Shipments could not be loaded.');
	}
	const list = Array.isArray(res.data?.shipments) ? res.data.shipments.filter(isShipment) : [];
	return {
		org: { slug: org.orgSlug, name: org.orgName },
		orgs: orgsWith(locals.user, 'shipments:read').map((m) => ({ slug: m.orgSlug, name: m.orgName })),
		status,
		shipments: list,
		nextCursor: typeof res.data?.nextCursor === 'string' ? res.data.nextCursor : null,
		paged: query.has('cursor')
	};
};
