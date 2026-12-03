import { describe, expect, it } from 'vitest';
import { orgsWith, pickOrg, toSessionUser } from './session';

const body = {
	user: { id: 'u1', email: 'mia@both.test', displayName: 'Mia' },
	memberships: [
		{ orgId: 'o1', orgSlug: 'fresh', orgName: 'Fresh Fleet', roles: ['device_admin'], permissions: ['org:read', 'devices:read', 'devices:write'] },
		{ orgId: 'o2', orgSlug: 'nordic', orgName: 'Nordic', roles: ['dispatcher', 'superuser'], permissions: ['org:read', 'devices:read', 'root'] }
	],
	expiresAt: '2026-12-03T22:00:00Z'
};

describe('toSessionUser', () => {
	it('reads the API session and drops unknown roles and permissions', () => {
		const u = toSessionUser(body)!;
		expect(u.name).toBe('Mia');
		expect(u.roles).toEqual(['dispatcher', 'device_admin']);
		expect(u.memberships[1]?.roles).toEqual(['dispatcher']);
		expect(u.memberships[1]?.permissions).toEqual(['org:read', 'devices:read']);
	});

	it('rejects bodies that are not a session', () => {
		expect(toSessionUser(null)).toBeNull();
		expect(toSessionUser({ user: { id: 'u1' }, memberships: [] })).toBeNull();
		expect(toSessionUser({ user: body.user })).toBeNull();
		expect(toSessionUser({ user: body.user, memberships: [{ orgSlug: 'x' }] })).toBeNull();
	});

	it('falls back to the email when there is no display name', () => {
		expect(toSessionUser({ user: { ...body.user, displayName: '' }, memberships: [] })?.name).toBe('mia@both.test');
	});
});

describe('pickOrg', () => {
	const u = toSessionUser(body);

	it('uses the requested org only where the permission is held', () => {
		expect(pickOrg(u, 'devices:read', 'nordic')?.orgSlug).toBe('nordic');
		expect(pickOrg(u, 'devices:write', 'nordic')?.orgSlug).toBe('fresh');
		expect(pickOrg(u, 'devices:read', 'someone-else')?.orgSlug).toBe('fresh');
		expect(pickOrg(u, 'members:read', null)).toBeNull();
		expect(pickOrg(null, 'devices:read', 'fresh')).toBeNull();
	});

	it('lists orgs by permission', () => {
		expect(orgsWith(u, 'devices:write').map((m) => m.orgSlug)).toEqual(['fresh']);
	});
});
