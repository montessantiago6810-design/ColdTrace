package auth

import (
	"slices"
	"testing"
)

// TestRoleMatrix spells out every role × permission cell, so a change to
// the matrix has to change this table (and docs/security/role-matrix.md).
func TestRoleMatrix(t *testing.T) {
	want := map[Role][]Permission{
		RoleDispatcher: {PermOrgRead, PermDevicesRead, PermProfilesRead, PermShipmentsRead, PermShipmentsWrite,
			PermAlertsRead, PermAlertsAcknowledge, PermPipelineRead},
		RoleQualityReviewer: {PermOrgRead, PermDevicesRead, PermProfilesRead, PermProfilesWrite, PermShipmentsRead, PermShipmentsClose,
			PermAlertsRead, PermAlertsAcknowledge, PermAlertsResolve, PermCasesRead, PermCasesCreate, PermCasesDispose, PermSummariesRequest, PermSummariesReview},
		RoleSiteManager: {PermOrgRead, PermMembersRead, PermDevicesRead, PermProfilesRead, PermShipmentsRead,
			PermAlertsRead, PermAlertsAcknowledge, PermAlertsResolve, PermCasesRead, PermCasesCreate, PermSummariesRequest, PermPipelineRead, PermPipelineManage},
		RoleAuditor: {PermOrgRead, PermMembersRead, PermDevicesRead, PermProfilesRead, PermShipmentsRead, PermAlertsRead,
			PermCasesRead},
		RoleDeviceAdmin: {PermOrgRead, PermMembersRead, PermDevicesRead, PermDevicesWrite, PermPipelineRead},
	}
	for _, r := range Roles {
		for _, p := range Permissions {
			if got, exp := Allows([]Role{r}, p), slices.Contains(want[r], p); got != exp {
				t.Errorf("%s / %s: allowed=%v, want %v", r, p, got, exp)
			}
		}
	}
	if Allows(nil, PermOrgRead) {
		t.Error("no roles must allow nothing")
	}
	if !Allows([]Role{RoleDispatcher, RoleDeviceAdmin}, PermDevicesWrite) {
		t.Error("roles combine")
	}
	if Allows([]Role{"superuser"}, PermDevicesWrite) {
		t.Error("unknown role allowed")
	}
}

func TestPermissionsFor(t *testing.T) {
	got := PermissionsFor([]Role{RoleAuditor})
	if !slices.Equal(got, []Permission{PermOrgRead, PermMembersRead, PermDevicesRead, PermProfilesRead, PermShipmentsRead, PermAlertsRead, PermCasesRead}) {
		t.Fatalf("got %v", got)
	}
}

func TestParseRoles(t *testing.T) {
	if r, err := ParseRoles([]string{"auditor", "dispatcher"}); err != nil || len(r) != 2 {
		t.Fatalf("got %v, %v", r, err)
	}
	for _, bad := range [][]string{nil, {"admin"}, {"auditor", "auditor"}, {""}} {
		if _, err := ParseRoles(bad); err == nil {
			t.Errorf("ParseRoles(%q) accepted", bad)
		}
	}
}
