import { describe, expect, it } from 'vitest';
import { isCalendarDate, isDevice, readRegistration, registrationProblems, sortDevices, type Device } from './devices';

const good = { serial: 'LOG-0001', kind: 'sensor', displayName: 'Reefer 7 probe', calibrationDueOn: '2027-06-30' };

describe('registration', () => {
	it('trims form values', () => {
		const f = new FormData();
		f.set('serial', ' LOG-1 ');
		f.set('displayName', '  Probe ');
		expect(readRegistration(f)).toEqual({ serial: 'LOG-1', kind: '', displayName: 'Probe', calibrationDueOn: '' });
	});

	it('accepts a valid device', () => {
		expect(registrationProblems(good)).toEqual({});
	});

	it.each(['', 'LOG/1', 'LOG+1', 'LOG#1', '-LOG', 'L'.repeat(65), 'LOG 1'])('refuses serial %j', (serial) => {
		expect(Object.keys(registrationProblems({ ...good, serial }))).toEqual(['serial']);
	});

	it('checks kind, name length and real dates', () => {
		const p = registrationProblems({ serial: 'X', kind: 'probe', displayName: 'n'.repeat(121), calibrationDueOn: '2027-02-30' });
		expect(Object.keys(p).sort()).toEqual(['calibrationDueOn', 'displayName', 'kind']);
		expect(registrationProblems({ ...good, displayName: '🌡'.repeat(120) })).toEqual({});
	});

	it('knows calendar dates', () => {
		expect(isCalendarDate('2028-02-29')).toBe(true);
		expect(isCalendarDate('2027-02-29')).toBe(false);
		expect(isCalendarDate('2027-6-30')).toBe(false);
	});
});

describe('device list', () => {
	const d = (serial: string, status: Device['status']): Device => ({
		id: serial, serial, kind: 'sensor', displayName: serial, calibrationDueOn: '2027-01-01',
		calibration: 'ok', status, createdAt: '2026-12-01T00:00:00Z'
	});

	it('puts active devices first, then sorts by serial', () => {
		expect(sortDevices([d('B', 'revoked'), d('C', 'active'), d('A', 'active')]).map((x) => x.serial)).toEqual(['A', 'C', 'B']);
	});

	it('recognises device objects', () => {
		expect(isDevice(d('A', 'active'))).toBe(true);
		expect(isDevice({ ...d('A', 'active'), status: 'deleted' })).toBe(false);
		expect(isDevice(null)).toBe(false);
	});
});
