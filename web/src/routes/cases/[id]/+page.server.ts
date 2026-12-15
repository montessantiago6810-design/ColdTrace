import { error, fail, redirect } from '@sveltejs/kit';
import { COLDTRACE_API_URL } from '$app/env/private';
import { apiBaseUrl } from '#lib/api.ts';
import { toCaseDetail } from '#lib/cases.ts';
import { toDraft, toDraftList, toFacts } from '#lib/drafts.ts';
import { callApi } from '#lib/server/coldtrace.ts';
import { orgsWith, pickOrg } from '#lib/session.ts';
import type { Actions, PageServerLoad } from './$types';

const base = () => apiBaseUrl(COLDTRACE_API_URL);
const idRe = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

export const load: PageServerLoad = async ({ locals, url, params, fetch }) => {
	if (!locals.user || !locals.credentials) redirect(303, '/login');
	const org = pickOrg(locals.user, 'cases:read', url.searchParams.get('org'));
	if (!org) error(403, 'You do not have access to any case files.');
	if (!idRe.test(params.id)) error(404, 'Case not found.');

	const path = `/api/v1/orgs/${encodeURIComponent(org.orgSlug)}/cases/${params.id}`;
	const opts = { auth: locals.credentials, timeoutMs: 15000 };
	const [res, factsRes, draftsRes] = await Promise.all([
		callApi<unknown>(fetch, base(), path, opts),
		callApi<unknown>(fetch, base(), path + '/facts', opts),
		callApi<unknown>(fetch, base(), path + '/ai-drafts', opts)
	]);
	if (!res.ok) {
		if (res.error.status === 401) redirect(303, '/login');
		error(res.error.status === 404 ? 404 : 503, res.error.status === 404 ? 'Case not found.' : 'The case could not be loaded.');
	}
	const detail = toCaseDetail(res.data);
	if (!detail) error(503, 'The case could not be loaded.');
	const drafts = draftsRes.ok ? toDraftList(draftsRes.data) : null;
	return {
		org: { slug: org.orgSlug, name: org.orgName },
		case: detail,
		facts: factsRes.ok ? toFacts(factsRes.data) : null,
		drafts: drafts?.drafts ?? null,
		aiEnabled: drafts?.enabled ?? false,
		canRequest: org.permissions.includes('summaries:request'),
		canReview: org.permissions.includes('summaries:review')
	};
};

function draftOrg(locals: App.Locals, form: FormData, perm: 'summaries:request' | 'summaries:review') {
	const slug = String(form.get('org') ?? '');
	return orgsWith(locals.user, perm).find((m) => m.orgSlug === slug) ?? null;
}

const messages: Record<string, string> = {
	ai_disabled: 'AI drafting is turned off. Write the summary by hand.',
	model_unavailable: 'The summary model did not answer. Try again later or write the summary by hand.',
	ai_budget_exhausted: "Today's AI draft budget for this organization is used up.",
	snapshot_not_verified: 'The evidence snapshot does not match its hash, so no facts are built from it.',
	draft_not_reviewable: 'That draft is no longer waiting for review; the list below is current.'
};

export const actions: Actions = {
	draft: async ({ locals, request, params, fetch }) => {
		if (!locals.credentials) redirect(303, '/login');
		const form = await request.formData();
		const org = draftOrg(locals, form, 'summaries:request');
		if (!org || !idRe.test(params.id)) return fail(403, { action: 'draft', message: 'You cannot request drafts here.' });
		const res = await callApi<unknown>(fetch, base(), `/api/v1/orgs/${encodeURIComponent(org.orgSlug)}/cases/${params.id}/ai-drafts`, {
			method: 'POST',
			auth: locals.credentials,
			// The API waits up to the model timeout (30 s by default).
			timeoutMs: 150000
		});
		if (!res.ok) {
			return fail(res.error.status, {
				action: 'draft',
				message: messages[res.error.code] ?? 'The draft could not be requested.',
				requestId: res.error.requestId
			});
		}
		const d = toDraft(res.data);
		return { action: 'draft', draftId: d?.id ?? null, status: d?.status ?? null };
	},

	decide: async ({ locals, request, params, fetch }) => {
		if (!locals.credentials) redirect(303, '/login');
		const form = await request.formData();
		const org = draftOrg(locals, form, 'summaries:review');
		const draftId = String(form.get('draftId') ?? '');
		const decision = String(form.get('decision') ?? '');
		if (!org || !idRe.test(params.id) || !idRe.test(draftId) || (decision !== 'accept' && decision !== 'dismiss')) {
			return fail(403, { action: 'decide', message: 'You cannot review drafts here.' });
		}
		const res = await callApi<unknown>(
			fetch,
			base(),
			`/api/v1/orgs/${encodeURIComponent(org.orgSlug)}/cases/${params.id}/ai-drafts/${draftId}/${decision}`,
			{ method: 'POST', auth: locals.credentials, timeoutMs: 15000 }
		);
		if (!res.ok) {
			return fail(res.error.status, {
				action: 'decide',
				message: messages[res.error.code] ?? 'The decision could not be saved.',
				requestId: res.error.requestId
			});
		}
		return { action: 'decide', draftId, status: decision === 'accept' ? 'accepted' : 'dismissed' };
	}
};
