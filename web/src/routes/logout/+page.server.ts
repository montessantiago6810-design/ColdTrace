import { redirect } from '@sveltejs/kit';
import { COLDTRACE_API_URL } from '$app/env/private';
import { apiBaseUrl } from '#lib/api.ts';
import { clearCredentials } from '#lib/server/auth.ts';
import { callApi } from '#lib/server/coldtrace.ts';
import type { Actions, PageServerLoad } from './$types';

export const load: PageServerLoad = () => redirect(303, '/');

export const actions: Actions = {
	default: async ({ locals, fetch, cookies }) => {
		if (locals.credentials) {
			// Revoke the session on the API too; the cookies go either way.
			await callApi(fetch, apiBaseUrl(COLDTRACE_API_URL), '/api/v1/auth/logout', {
				method: 'POST',
				auth: locals.credentials
			});
		}
		clearCredentials(cookies);
		redirect(303, '/login');
	}
};
