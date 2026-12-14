import { error, fail, redirect } from '@sveltejs/kit';
import { COLDTRACE_API_URL } from '$app/env/private';
import { apiBaseUrl } from '#lib/api.ts';
import { toPipeline } from '#lib/pipeline.ts';
import { callApi } from '#lib/server/coldtrace.ts';
import { orgsWith, pickOrg } from '#lib/session.ts';
import type { Actions, PageServerLoad } from './$types';

const base = () => apiBaseUrl(COLDTRACE_API_URL);

export const load: PageServerLoad = async ({ locals, url, fetch, depends }) => {
	depends('app:pipeline');
	if (!locals.user || !locals.credentials) redirect(303, '/login');
	const org = pickOrg(locals.user, 'pipeline:read', url.searchParams.get('org'));
	if (!org) error(403, 'You do not have access to pipeline health.');

	const res = await callApi<unknown>(fetch, base(), `/api/v1/orgs/${encodeURIComponent(org.orgSlug)}/pipeline`, {
		auth: locals.credentials
	});
	if (!res.ok) {
		if (res.error.status === 401) redirect(303, '/login');
		error(res.error.status === 403 || res.error.status === 404 ? res.error.status : 503, 'Pipeline health could not be loaded.');
	}
	const pipeline = toPipeline(res.data);
	if (!pipeline) error(503, 'Pipeline health could not be loaded.');
	return {
		org: { slug: org.orgSlug, name: org.orgName },
		orgs: orgsWith(locals.user, 'pipeline:read').map((m) => ({ slug: m.orgSlug, name: m.orgName })),
		canRetry: org.permissions.includes('pipeline:manage'),
		pipeline
	};
};

export const actions: Actions = {
	retry: async ({ locals, request, fetch }) => {
		if (!locals.credentials) redirect(303, '/login');
		const form = await request.formData();
		const slug = String(form.get('org') ?? '');
		const org = orgsWith(locals.user, 'pipeline:manage').find((m) => m.orgSlug === slug);
		if (!org) return fail(403, { message: 'You cannot retry notifications in this organization.' });
		const id = String(form.get('jobId') ?? '');
		if (!/^[1-9][0-9]{0,18}$/.test(id)) return fail(404, { message: 'That notification no longer exists.' });

		const res = await callApi<{ id: number }>(fetch, base(), `/api/v1/orgs/${encodeURIComponent(org.orgSlug)}/pipeline/jobs/${id}/retry`, {
			method: 'POST',
			auth: locals.credentials
		});
		if (!res.ok) {
			const e = res.error;
			if (e.status === 401) redirect(303, '/login');
			if (e.code === 'job_not_dead') return fail(409, { message: 'That notification was already retried.' });
			if (e.code === 'no_attempts_left') return fail(409, { message: 'That notification used every attempt it may have and cannot be retried.' });
			if (e.code === 'not_found') return fail(404, { message: 'That notification no longer exists.' });
			if (e.status === 403) return fail(403, { message: 'You cannot retry notifications in this organization.' });
			return fail(e.status, { message: 'The retry could not be queued. Try again shortly.', requestId: e.requestId });
		}
		return { retried: Number(id) };
	}
};
