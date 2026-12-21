package auth

import "testing"

func TestRolePermissionMatrix(t *testing.T) {
	cases := []struct {
		role       Role
		permission Permission
		want       bool
	}{
		{RoleViewer, PermissionProductsRead, true},
		{RoleViewer, PermissionProductsWrite, false},
		{RoleViewer, PermissionInvoicesRead, true},
		{RoleViewer, PermissionInvoicesWrite, false},
		{RoleCashier, PermissionInvoicesWrite, true},
		{RoleCashier, PermissionStockAdjust, true},
		{RoleCashier, PermissionDevicesManage, true},
		{RoleCashier, PermissionProductsWrite, false},
		{RoleCashier, PermissionAuditRead, false},
		{RoleAdmin, PermissionProductsWrite, true},
		{RoleAdmin, PermissionInvoicesVoid, true},
		{RoleAdmin, PermissionJobsManage, true},
		{RoleAdmin, PermissionSyncManage, true},
		{RoleOwner, PermissionProductsWrite, true},
		{RoleOwner, PermissionJobsManage, true},
		{Role("unknown"), PermissionProductsRead, false},
	}
	for _, tc := range cases {
		if got := tc.role.Can(tc.permission); got != tc.want {
			t.Errorf("%s.Can(%s) = %v, want %v", tc.role, tc.permission, got, tc.want)
		}
	}
}
