import { error, fail, redirect } from '@sveltejs/kit';
import { COLDTRACE_API_URL } from '$app/env/private';
import { apiBaseUrl } from '#lib/api.ts';
import { isDevice, readRegistration, registrationProblems, sortDevices, type Device, type DeviceCredentials } from '#lib/devices.ts';
import { callApi } from '#lib/server/coldtrace.ts';
import { orgsWith, pickOrg } from '#lib/session.ts';
import type { Actions, PageServerLoad } from './$types';

const base = () => apiBaseUrl(COLDTRACE_API_URL);

export const load: PageServerLoad = async ({ locals, url, fetch }) => {
	if (!locals.user || !locals.credentials) redirect(303, '/login');
	const org = pickOrg(locals.user, 'devices:read', url.searchParams.get('org'));
	if (!org) error(403, 'You do not have access to any device registry.');

	const res = await callApi<{ devices?: unknown }>(fetch, base(), `/api/v1/orgs/${encodeURIComponent(org.orgSlug)}/devices`, {
		auth: locals.credentials
	});
	if (!res.ok) {
		if (res.error.status === 401) redirect(303, '/login');
		error(res.error.status === 403 || res.error.status === 404 ? res.error.status : 503, 'The device registry could not be loaded.');
	}
	const devices = Array.isArray(res.data?.devices) ? res.data.devices.filter(isDevice) : [];
	return {
		org: { slug: org.orgSlug, name: org.orgName },
		orgs: orgsWith(locals.user, 'devices:read').map((m) => ({ slug: m.orgSlug, name: m.orgName })),
		canWrite: org.permissions.includes('devices:write'),
		devices: sortDevices(devices)
	};
};

/** The organization named in a form, if the user may change its devices. */
function writableOrg(locals: App.Locals, form: FormData) {
	const slug = String(form.get('org') ?? '');
	return orgsWith(locals.user, 'devices:write').find((m) => m.orgSlug === slug) ?? null;
}

function brokerOrGeneric(status: number, code: string): string {
	if (code === 'broker_unavailable') return 'The MQTT broker did not apply the change, so nothing was saved. Try again shortly.';
	if (status === 401) return 'Your session has ended. Sign in again.';
	if (status === 403 || status === 404) return 'You cannot change devices in this organization.';
	return 'The request failed. Try again shortly.';
}

export const actions: Actions = {
	register: async ({ locals, request, fetch }) => {
		if (!locals.credentials) redirect(303, '/login');
		const form = await request.formData();
		const org = writableOrg(locals, form);
		const values = readRegistration(form);
		if (!org) return fail(403, { action: 'register', values, message: 'You cannot register devices in this organization.' });

		const fields = registrationProblems(values);
		if (Object.keys(fields).length > 0) return fail(422, { action: 'register', values, fields });

		const res = await callApi<{ device: Device; credentials: DeviceCredentials }>(
			fetch,
			base(),
			`/api/v1/orgs/${encodeURIComponent(org.orgSlug)}/devices`,
			{ method: 'POST', body: values, auth: locals.credentials }
		);
		if (!res.ok) {
			const e = res.error;
			if (e.code === 'validation_failed') return fail(422, { action: 'register', values, fields: e.fields ?? {} });
			if (e.code === 'serial_taken') {
				return fail(409, { action: 'register', values, fields: { serial: 'already registered in this organization (revoked serials cannot be reused)' } });
			}
			return fail(e.status, { action: 'register', values, message: brokerOrGeneric(e.status, e.code), requestId: e.requestId });
		}
		// Shown once on this response only; the API keeps no clear-text copy.
		return { action: 'register', registered: { device: res.data.device, credentials: res.data.credentials } };
	},

	revoke: async ({ locals, request, fetch }) => {
		if (!locals.credentials) redirect(303, '/login');
		const form = await request.formData();
		const org = writableOrg(locals, form);
		const id = String(form.get('deviceId') ?? '');
		if (!org) return fail(403, { action: 'revoke', message: 'You cannot revoke devices in this organization.' });
		if (!/^[0-9a-f-]{36}$/i.test(id)) return fail(404, { action: 'revoke', message: 'Device not found.' });

		const res = await callApi<Device>(fetch, base(), `/api/v1/orgs/${encodeURIComponent(org.orgSlug)}/devices/${id}/revoke`, {
			method: 'POST',
			auth: locals.credentials
		});
		if (!res.ok) {
			const e = res.error;
			if (e.code === 'already_revoked') return fail(409, { action: 'revoke', message: 'The device was already revoked.' });
			if (e.code === 'not_found') return fail(404, { action: 'revoke', message: 'Device not found.' });
			return fail(e.status, { action: 'revoke', message: brokerOrGeneric(e.status, e.code), requestId: e.requestId });
		}
		return { action: 'revoke', revoked: { serial: res.data.serial } };
	}
};
