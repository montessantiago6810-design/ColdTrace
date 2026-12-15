package auth

import (
	"fmt"
	"slices"
)

// Role is one of the charter personas. A member holds one or more roles in
// an organization.
type Role string

// The charter roles. The SvelteKit dashboard uses the same strings for
// navigation only; the API checks them on every request.
const (
	RoleDispatcher      Role = "dispatcher"
	RoleQualityReviewer Role = "quality_reviewer"
	RoleSiteManager     Role = "site_manager"
	RoleAuditor         Role = "auditor"
	RoleDeviceAdmin     Role = "device_admin"
)

// Roles lists every role in a stable order.
var Roles = []Role{RoleDispatcher, RoleQualityReviewer, RoleSiteManager, RoleAuditor, RoleDeviceAdmin}

// Permission names an action checked by the API.
type Permission string

// Permissions available so far. New features add rows here and to
// docs/security/role-matrix.md.
const (
	PermOrgRead      Permission = "org:read"
	PermMembersRead  Permission = "members:read"
	PermDevicesRead  Permission = "devices:read"
	PermDevicesWrite Permission = "devices:write"
	// Product profiles: quality reviewers own the limits.
	PermProfilesRead  Permission = "profiles:read"
	PermProfilesWrite Permission = "profiles:write"
	// Shipments: dispatchers plan, start, deliver and cancel; quality
	// reviewers close delivered shipments.
	PermShipmentsRead  Permission = "shipments:read"
	PermShipmentsWrite Permission = "shipments:write"
	PermShipmentsClose Permission = "shipments:close"
	// Alerts: everyone who watches shipments reads them; dispatchers, site
	// managers and quality reviewers acknowledge ("someone is on it");
	// only site managers and quality reviewers resolve.
	PermAlertsRead        Permission = "alerts:read"
	PermAlertsAcknowledge Permission = "alerts:acknowledge"
	PermAlertsResolve     Permission = "alerts:resolve"
	// Cases: quality reviewers and site managers open case files; auditors
	// read them.
	PermCasesRead   Permission = "cases:read"
	PermCasesCreate Permission = "cases:create"
	// QA disposition of a case's product (release, quarantine, reject):
	// quality reviewers only, with step-up re-authentication.
	PermCasesDispose Permission = "cases:dispose"
	// AI incident summaries: whoever opens cases may ask for a draft; only
	// quality reviewers accept or dismiss it.
	PermSummariesRequest Permission = "summaries:request"
	PermSummariesReview  Permission = "summaries:review"

	// Pipeline health: lag, dropped readings, stale sensors and the
	// notification job queue; manage = retry dead-lettered jobs.
	PermPipelineRead   Permission = "pipeline:read"
	PermPipelineManage Permission = "pipeline:manage"
)

// Permissions lists every permission in a stable order.
var Permissions = []Permission{
	PermOrgRead, PermMembersRead, PermDevicesRead, PermDevicesWrite,
	PermProfilesRead, PermProfilesWrite, PermShipmentsRead, PermShipmentsWrite, PermShipmentsClose,
	PermAlertsRead, PermAlertsAcknowledge, PermAlertsResolve, PermCasesRead, PermCasesCreate,
	PermCasesDispose, PermSummariesRequest, PermSummariesReview, PermPipelineRead, PermPipelineManage,
}

// matrix maps each permission to the roles that hold it. Anything not
// listed is denied.
var matrix = map[Permission][]Role{
	PermOrgRead:      {RoleDispatcher, RoleQualityReviewer, RoleSiteManager, RoleAuditor, RoleDeviceAdmin},
	PermMembersRead:  {RoleSiteManager, RoleAuditor, RoleDeviceAdmin},
	PermDevicesRead:  {RoleDispatcher, RoleQualityReviewer, RoleSiteManager, RoleAuditor, RoleDeviceAdmin},
	PermDevicesWrite: {RoleDeviceAdmin},

	PermProfilesRead:   {RoleDispatcher, RoleQualityReviewer, RoleSiteManager, RoleAuditor},
	PermProfilesWrite:  {RoleQualityReviewer},
	PermShipmentsRead:  {RoleDispatcher, RoleQualityReviewer, RoleSiteManager, RoleAuditor},
	PermShipmentsWrite: {RoleDispatcher},
	PermShipmentsClose: {RoleQualityReviewer},

	PermAlertsRead:        {RoleDispatcher, RoleQualityReviewer, RoleSiteManager, RoleAuditor},
	PermAlertsAcknowledge: {RoleDispatcher, RoleQualityReviewer, RoleSiteManager},
	PermAlertsResolve:     {RoleQualityReviewer, RoleSiteManager},

	PermCasesRead:    {RoleQualityReviewer, RoleSiteManager, RoleAuditor},
	PermCasesCreate:  {RoleQualityReviewer, RoleSiteManager},
	PermCasesDispose: {RoleQualityReviewer},

	PermSummariesRequest: {RoleQualityReviewer, RoleSiteManager},
	PermSummariesReview:  {RoleQualityReviewer},

	PermPipelineRead:   {RoleDispatcher, RoleSiteManager, RoleDeviceAdmin},
	PermPipelineManage: {RoleSiteManager},
}

// Allows reports whether any of roles grants perm.
func Allows(roles []Role, perm Permission) bool {
	for _, r := range matrix[perm] {
		if slices.Contains(roles, r) {
			return true
		}
	}
	return false
}

// PermissionsFor returns the permissions granted by roles, in stable order.
func PermissionsFor(roles []Role) []Permission {
	out := []Permission{}
	for _, p := range Permissions {
		if Allows(roles, p) {
			out = append(out, p)
		}
	}
	return out
}

// ParseRoles converts stored role strings, rejecting unknown values and
// duplicates.
func ParseRoles(raw []string) ([]Role, error) {
	if len(raw) == 0 {
		return nil, fmt.Errorf("auth: at least one role is required")
	}
	out := make([]Role, 0, len(raw))
	for _, s := range raw {
		r := Role(s)
		if !slices.Contains(Roles, r) {
			return nil, fmt.Errorf("auth: unknown role %q", s)
		}
		if slices.Contains(out, r) {
			return nil, fmt.Errorf("auth: duplicate role %q", s)
		}
		out = append(out, r)
	}
	return out, nil
}
