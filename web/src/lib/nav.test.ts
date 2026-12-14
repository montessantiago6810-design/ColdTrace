import { describe, expect, it } from 'vitest';
import { landingPage, navItems, visibleNav } from './nav';
import type { SessionUser } from './session';

const user = (roles: SessionUser['roles']): SessionUser => ({
	id: 'u1',
	name: 'Test User',
	email: 'test@example.test',
	memberships: [],
	roles
});

const hrefs = (u: SessionUser | null) => visibleNav(u).map((i) => i.href);

describe('visibleNav', () => {
	it('shows only public entries to anonymous visitors', () => {
		expect(hrefs(null)).toEqual(['/']);
	});

	it('filters by role', () => {
		expect(hrefs(user(['dispatcher']))).toEqual(['/', '/board', '/shipments', '/pipeline']);
		expect(hrefs(user(['auditor']))).toEqual(['/', '/board', '/shipments', '/cases']);
		expect(hrefs(user(['site_manager']))).toEqual(['/', '/board', '/shipments', '/cases', '/pipeline']);
		expect(hrefs(user(['device_admin']))).toEqual(['/', '/devices', '/pipeline']);
	});

	it('combines roles without duplicates', () => {
		expect(hrefs(user(['quality_reviewer', 'device_admin']))).toEqual(['/', '/board', '/shipments', '/cases', '/devices', '/pipeline']);
	});

	it('keeps hrefs unique', () => {
		expect(new Set(navItems.map((i) => i.href)).size).toBe(navItems.length);
	});
});

describe('landingPage', () => {
	it('sends device-only admins to Devices and everyone else to the overview', () => {
		expect(landingPage(user(['device_admin']))).toBe('/devices');
		expect(landingPage(user(['device_admin', 'auditor']))).toBe('/');
		expect(landingPage(user([]))).toBe('/');
		expect(landingPage(null)).toBe('/');
	});
});
