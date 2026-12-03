import { fail, redirect } from '@sveltejs/kit';
import { COLDTRACE_API_URL } from '$app/env/private';
import { apiBaseUrl } from '#lib/api.ts';
import { storeCredentials } from '#lib/server/auth.ts';
import { signIn } from '#lib/server/coldtrace.ts';
import { landingPage } from '#lib/nav.ts';
import { toSessionUser } from '#lib/session.ts';
import type { Actions, PageServerLoad } from './$types';

export const load: PageServerLoad = ({ locals }) => {
	if (locals.user) redirect(303, landingPage(locals.user));
	return {};
};

export const actions: Actions = {
	default: async ({ request, fetch, cookies, url }) => {
		const form = await request.formData();
		const email = String(form.get('email') ?? '').trim();
		const password = String(form.get('password') ?? '');
		if (!email || !password) {
			return fail(400, { email, message: 'Enter your email and password.' });
		}

		const result = await signIn(fetch, apiBaseUrl(COLDTRACE_API_URL), email, password);
		// The password is never echoed back, only the email.
		if (!result.ok) return fail(result.status, { email, message: result.message });

		storeCredentials(cookies, result.credentials, result.expiresAt, url.protocol === 'https:');
		redirect(303, landingPage(toSessionUser(result.session)));
	}
};
