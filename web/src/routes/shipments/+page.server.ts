import { error, fail, redirect } from '@sveltejs/kit';
import { COLDTRACE_API_URL } from '$app/env/private';
import { apiBaseUrl } from '#lib/api.ts';
import { filterParams, maxFilterText, readFilter, suggestionMessages, toSuggestion } from '#lib/filters.ts';
import { callApi } from '#lib/server/coldtrace.ts';
import { orgsWith, pickOrg } from '#lib/session.ts';
import { isShipment } from '#lib/shipments.ts';
import type { Actions, PageServerLoad } from './$types';

const cursorRe = /^[A-Za-z0-9_-]{1,200}$/;
const base = () => apiBaseUrl(COLDTRACE_API_URL);

export const load: PageServerLoad = async ({ locals, url, fetch }) => {
	if (!locals.user || !locals.credentials) redirect(303, '/login');
	const org = pickOrg(locals.user, 'shipments:read', url.searchParams.get('org'));
	if (!org) error(403, 'You do not have access to any shipments.');

	const { filter, dropped } = readFilter(url.searchParams);
	const cursor = url.searchParams.get('cursor') ?? '';
	const query = filterParams(filter);
	query.set('limit', '25');
	if (cursorRe.test(cursor)) query.set('cursor', cursor);

	const res = await callApi<{ shipments?: unknown; nextCursor?: unknown }>(
		fetch,
		base(),
		`/api/v1/orgs/${encodeURIComponent(org.orgSlug)}/shipments?${query}`,
		{ auth: locals.credentials }
	);
	if (!res.ok) {
		if (res.error.status === 401) redirect(303, '/login');
		// A stale or tampered cursor: start again from the newest.
		if (res.error.code === 'validation_failed' && query.has('cursor')) {
			const again = filterParams(filter);
			again.set('org', org.orgSlug);
			redirect(303, `/shipments?${again}`);
		}
		error(res.error.status === 403 || res.error.status === 404 ? res.error.status : 503, 'Shipments could not be loaded.');
	}
	const list = Array.isArray(res.data?.shipments) ? res.data.shipments.filter(isShipment) : [];
	return {
		org: { slug: org.orgSlug, name: org.orgName },
		orgs: orgsWith(locals.user, 'shipments:read').map((m) => ({ slug: m.orgSlug, name: m.orgName })),
		filter,
		dropped,
		shipments: list,
		nextCursor: typeof res.data?.nextCursor === 'string' ? res.data.nextCursor : null,
		paged: query.has('cursor')
	};
};

export const actions: Actions = {
	// describe asks the API to turn the text into filters. Nothing runs: the
	// page shows the suggested chips in the filter form for editing.
	describe: async ({ locals, request, fetch }) => {
		if (!locals.credentials) redirect(303, '/login');
		const form = await request.formData();
		const slug = String(form.get('org') ?? '');
		const text = String(form.get('text') ?? '').trim();
		const org = orgsWith(locals.user, 'shipments:read').find((m) => m.orgSlug === slug);
		if (!org) return fail(403, { text, message: 'You cannot search shipments here.' });
		if (text === '' || [...text].length > maxFilterText) {
			return fail(422, { text, message: suggestionMessages.validation_failed });
		}
		const res = await callApi<unknown>(fetch, base(), `/api/v1/orgs/${encodeURIComponent(org.orgSlug)}/shipments/filter-suggestions`, {
			method: 'POST',
			auth: locals.credentials,
			body: { text },
			// The API waits up to the model timeout.
			timeoutMs: 60000
		});
		if (!res.ok) {
			if (res.error.status === 401) redirect(303, '/login');
			return fail(res.error.status, {
				text,
				message: suggestionMessages[res.error.code] ?? 'No filters could be suggested. Set them by hand.',
				requestId: res.error.requestId
			});
		}
		const suggestion = toSuggestion(res.data);
		if (!suggestion) return fail(502, { text, message: suggestionMessages.filter_rejected });
		return { text, suggestion };
	}
};
