import { error, fail, redirect } from '@sveltejs/kit';
import { COLDTRACE_API_URL } from '$app/env/private';
import { apiBaseUrl } from '#lib/api.ts';
import { isDevice } from '#lib/devices.ts';
import { callApi } from '#lib/server/coldtrace.ts';
import { orgsWith, pickOrg } from '#lib/session.ts';
import {
	assignmentRequest,
	isShipmentDetail,
	isShipmentReadings,
	readAssignmentForm,
	resolutionParam,
	type Assignment
} from '#lib/shipments.ts';
import type { Actions, PageServerLoad } from './$types';

const base = () => apiBaseUrl(COLDTRACE_API_URL);
const idRe = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

export const load: PageServerLoad = async ({ locals, url, params, fetch }) => {
	if (!locals.user || !locals.credentials) redirect(303, '/login');
	const org = pickOrg(locals.user, 'shipments:read', url.searchParams.get('org'));
	if (!org) error(403, 'You do not have access to any shipments.');
	if (!idRe.test(params.id)) error(404, 'Shipment not found.');
	const path = `/api/v1/orgs/${encodeURIComponent(org.orgSlug)}/shipments/${params.id}`;
	const resolution = resolutionParam(url.searchParams.get('resolution'));
	const canWrite = org.permissions.includes('shipments:write');

	const [detail, readings, devices] = await Promise.all([
		callApi<unknown>(fetch, base(), path, { auth: locals.credentials }),
		callApi<unknown>(fetch, base(), `${path}/readings?resolution=${resolution}`, { auth: locals.credentials }),
		canWrite && org.permissions.includes('devices:read')
			? callApi<{ devices?: unknown }>(fetch, base(), `/api/v1/orgs/${encodeURIComponent(org.orgSlug)}/devices`, { auth: locals.credentials })
			: Promise.resolve(null)
	]);
	if (!detail.ok) {
		if (detail.error.status === 401) redirect(303, '/login');
		error(detail.error.status === 404 ? 404 : 503, detail.error.status === 404 ? 'Shipment not found.' : 'The shipment could not be loaded.');
	}
	if (!isShipmentDetail(detail.data)) error(503, 'The shipment could not be loaded.');

	const sensors =
		devices?.ok && Array.isArray(devices.data?.devices)
			? devices.data.devices
					.filter(isDevice)
					.filter((d) => d.kind === 'sensor' && d.status === 'active')
					.map((d) => ({ id: d.id, serial: d.serial, displayName: d.displayName }))
					.sort((a, b) => a.serial.localeCompare(b.serial))
			: [];
	return {
		org: { slug: org.orgSlug, name: org.orgName },
		shipment: detail.data,
		resolution,
		readings: readings.ok && isShipmentReadings(readings.data) ? readings.data : null,
		readingsError: readings.ok ? null : readings.error.message,
		canWrite: canWrite && detail.data.canAssign,
		sensors
	};
};

function writableOrg(locals: App.Locals, form: FormData) {
	const slug = String(form.get('org') ?? '');
	return orgsWith(locals.user, 'shipments:write').find((m) => m.orgSlug === slug) ?? null;
}

function generic(status: number): string {
	if (status === 401) return 'Your session has ended. Sign in again.';
	if (status === 403 || status === 404) return 'You cannot change this shipment.';
	return 'The request failed. Try again shortly.';
}

export const actions: Actions = {
	assign: async ({ locals, request, params, fetch }) => {
		if (!locals.credentials) redirect(303, '/login');
		const form = await request.formData();
		const org = writableOrg(locals, form);
		const values = readAssignmentForm(form);
		if (!org || !idRe.test(params.id)) return fail(403, { action: 'assign', values, message: 'You cannot assign devices to this shipment.' });

		const { body, fields } = assignmentRequest(values);
		if (Object.keys(fields).length > 0) return fail(422, { action: 'assign', values, fields });

		const res = await callApi<Assignment>(fetch, base(), `/api/v1/orgs/${encodeURIComponent(org.orgSlug)}/shipments/${params.id}/assignments`, {
			method: 'POST',
			body,
			auth: locals.credentials
		});
		if (!res.ok) {
			const e = res.error;
			if (e.code === 'validation_failed') return fail(422, { action: 'assign', values, fields: e.fields ?? {} });
			if (e.code === 'assignment_overlap') {
				return fail(409, {
					action: 'assign',
					values,
					message: 'This sensor is already assigned during part of that period. End the other assignment first or pick another period.'
				});
			}
			if (e.code === 'shipment_not_assignable') {
				return fail(409, { action: 'assign', values, message: 'The shipment was delivered or canceled; devices can no longer be assigned.' });
			}
			return fail(e.status, { action: 'assign', values, message: generic(e.status), requestId: e.requestId });
		}
		return { action: 'assign', assigned: { serial: res.data.deviceSerial } };
	},

	end: async ({ locals, request, params, fetch }) => {
		if (!locals.credentials) redirect(303, '/login');
		const form = await request.formData();
		const org = writableOrg(locals, form);
		const id = String(form.get('assignmentId') ?? '');
		if (!org || !idRe.test(params.id)) return fail(403, { action: 'end', message: 'You cannot change this shipment.' });
		if (!idRe.test(id)) return fail(404, { action: 'end', message: 'Assignment not found.' });

		const res = await callApi<Assignment>(
			fetch,
			base(),
			`/api/v1/orgs/${encodeURIComponent(org.orgSlug)}/shipments/${params.id}/assignments/${id}/end`,
			{ method: 'POST', auth: locals.credentials }
		);
		if (!res.ok) {
			const e = res.error;
			if (e.code === 'assignment_ended') return fail(409, { action: 'end', message: 'That assignment had already ended.' });
			if (e.code === 'not_found') return fail(404, { action: 'end', message: 'Assignment not found.' });
			return fail(e.status, { action: 'end', message: generic(e.status), requestId: e.requestId });
		}
		return { action: 'end', ended: { serial: res.data.deviceSerial, withdrawn: res.data.status === 'withdrawn' } };
	}
};
