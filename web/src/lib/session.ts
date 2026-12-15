/** Roles from the charter. The Go API enforces them; the UI uses them for navigation only. */
export const roles = ['dispatcher', 'quality_reviewer', 'site_manager', 'auditor', 'device_admin'] as const;

export type Role = (typeof roles)[number];

/** Permissions the API reports per membership (internal/auth.Permission). */
export const permissions = [
	'org:read',
	'members:read',
	'devices:read',
	'devices:write',
	'profiles:read',
	'profiles:write',
	'shipments:read',
	'shipments:write',
	'shipments:close',
	'alerts:read',
	'alerts:acknowledge',
	'alerts:resolve',
	'cases:read',
	'cases:create',
	'cases:dispose',
	'summaries:request',
	'summaries:review',
	'pipeline:read',
	'pipeline:manage'
] as const;

export type Permission = (typeof permissions)[number];

export interface OrgMembership {
	orgId: string;
	orgSlug: string;
	orgName: string;
	roles: Role[];
	permissions: Permission[];
}

export interface SessionUser {
	id: string;
	name: string;
	email: string;
	memberships: OrgMembership[];
	/** All roles across memberships; used for navigation only. */
	roles: Role[];
}

const isString = (v: unknown): v is string => typeof v === 'string' && v.length > 0;
const isRole = (v: unknown): v is Role => (roles as readonly unknown[]).includes(v);
const isPermission = (v: unknown): v is Permission => (permissions as readonly unknown[]).includes(v);

/**
 * Turns the body of GET /api/v1/auth/session into a SessionUser, or null
 * if it is not shaped like one. Unknown roles and permissions are dropped.
 */
export function toSessionUser(body: unknown): SessionUser | null {
	if (typeof body !== 'object' || body === null) return null;
	const b = body as { user?: Record<string, unknown>; memberships?: unknown };
	const u = b.user;
	if (!u || !isString(u.id) || !isString(u.email) || typeof u.displayName !== 'string') return null;
	if (!Array.isArray(b.memberships)) return null;

	const memberships: OrgMembership[] = [];
	for (const raw of b.memberships as Record<string, unknown>[]) {
		if (!raw || !isString(raw.orgId) || !isString(raw.orgSlug) || typeof raw.orgName !== 'string') return null;
		memberships.push({
			orgId: raw.orgId,
			orgSlug: raw.orgSlug,
			orgName: raw.orgName,
			roles: Array.isArray(raw.roles) ? raw.roles.filter(isRole) : [],
			permissions: Array.isArray(raw.permissions) ? raw.permissions.filter(isPermission) : []
		});
	}
	const all = new Set(memberships.flatMap((m) => m.roles));
	return {
		id: u.id,
		email: u.email,
		name: u.displayName || u.email,
		memberships,
		roles: roles.filter((r) => all.has(r))
	};
}

/** Memberships in which the user holds a permission. */
export function orgsWith(user: SessionUser | null, permission: Permission): OrgMembership[] {
	return user ? user.memberships.filter((m) => m.permissions.includes(permission)) : [];
}

/**
 * Picks the organization to show: the requested slug when the user holds
 * the permission there, otherwise the first such organization.
 */
export function pickOrg(user: SessionUser | null, permission: Permission, requested: string | null): OrgMembership | null {
	const allowed = orgsWith(user, permission);
	return allowed.find((m) => m.orgSlug === requested) ?? allowed[0] ?? null;
}
