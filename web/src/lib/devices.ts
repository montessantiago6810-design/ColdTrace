/** Device registry shapes (internal/api.DeviceJSON, RegisteredJSON). */
export type DeviceKind = 'sensor' | 'gateway';
export type CalibrationState = 'ok' | 'due_soon' | 'overdue';

export interface Device {
	id: string;
	serial: string;
	kind: DeviceKind;
	displayName: string;
	calibrationDueOn: string;
	calibration: CalibrationState;
	status: 'active' | 'revoked';
	createdAt: string;
	revokedAt?: string;
}

export interface DeviceCredentials {
	username: string;
	clientId: string;
	password: string;
	topics: string[];
}

export interface Registration {
	serial: string;
	kind: string;
	displayName: string;
	calibrationDueOn: string;
}

/** Same rule as internal/devices: no MQTT separators or wildcards. */
const serialRe = /^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$/;
const dateRe = /^\d{4}-\d{2}-\d{2}$/;

/** True for a real YYYY-MM-DD date (no 2027-02-30). */
export function isCalendarDate(value: string): boolean {
	if (!dateRe.test(value)) return false;
	const d = new Date(value + 'T00:00:00Z');
	return !Number.isNaN(d.getTime()) && d.toISOString().slice(0, 10) === value;
}

/** Reads the registration form. Values are trimmed like the API does. */
export function readRegistration(form: FormData): Registration {
	const get = (k: string) => String(form.get(k) ?? '').trim();
	return {
		serial: get('serial'),
		kind: get('kind'),
		displayName: get('displayName'),
		calibrationDueOn: get('calibrationDueOn')
	};
}

/**
 * Checks a registration before it is sent. The API validates again; this
 * only saves a round trip and gives the same field names back.
 */
export function registrationProblems(r: Registration): Record<string, string> {
	const fields: Record<string, string> = {};
	if (!serialRe.test(r.serial)) fields.serial = "1–64 letters, digits, '.', '_' or '-', starting with a letter or digit";
	if (r.kind !== 'sensor' && r.kind !== 'gateway') fields.kind = 'must be sensor or gateway';
	if (r.displayName.length === 0 || [...r.displayName].length > 120) fields.displayName = '1–120 characters';
	if (!isCalendarDate(r.calibrationDueOn)) fields.calibrationDueOn = 'must be a date (YYYY-MM-DD)';
	return fields;
}

export const calibrationLabels: Record<CalibrationState, string> = {
	ok: 'Calibrated',
	due_soon: 'Due within 30 days',
	overdue: 'Overdue'
};

export function isDevice(v: unknown): v is Device {
	if (typeof v !== 'object' || v === null) return false;
	const d = v as Record<string, unknown>;
	return (
		typeof d.id === 'string' &&
		typeof d.serial === 'string' &&
		typeof d.displayName === 'string' &&
		(d.status === 'active' || d.status === 'revoked') &&
		typeof d.calibrationDueOn === 'string'
	);
}

/** Active devices first, then by serial. */
export function sortDevices(list: Device[]): Device[] {
	return [...list].sort((a, b) =>
		a.status === b.status ? a.serial.localeCompare(b.serial) : a.status === 'active' ? -1 : 1
	);
}
