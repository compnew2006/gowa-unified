package service

import (
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// F-14: contentAccessDecision defaults to DENY. Previously the
// super-admin, an empty tenant, and an empty/malformed JID were
// all allowed, so any content surface that forgot its own gate
// leaked. Tenant supervisors/assignees and explicit
// group/newsletter/status JIDs keep their access.
func TestContentAccessDecisionDefaultsToDeny(t *testing.T) {
	tenantID := "tnt-1"
	agent := &store.SessionUser{
		User: &store.User{ID: 7, Role: "agent"}, TenantID: &tenantID,
		Permissions: []string{"chats:read"},
	}
	super := &store.SessionUser{
		User: &store.User{ID: 1, Role: "super_admin"}, IsSuperAdmin: true,
		Permissions: store.AllPermissionKeys,
	}
	supervisor := &store.SessionUser{
		User: &store.User{ID: 2, Role: "admin"}, TenantID: &tenantID,
		Permissions: store.AllPermissionKeys,
	}
	dm := "123456789@s.whatsapp.net"
	openMine := &store.ChatAssignment{ChatJID: dm, Status: "open", AssignedUserID: &agent.User.ID}

	denied := []struct {
		name       string
		user       *store.SessionUser
		isSuper    bool
		tenantID   string
		jid        string
		assignment *store.ChatAssignment
	}{
		{"nil user", nil, false, tenantID, dm, openMine},
		{"super-admin flag", super, true, "", dm, openMine},
		{"super-admin user, tenant set", super, false, tenantID, dm, openMine},
		{"empty tenant", agent, false, "", dm, openMine},
		{"empty JID", agent, false, tenantID, "", nil},
		{"malformed JID", agent, false, tenantID, "not-a-jid", nil},
		{"pending DM", agent, false, tenantID, dm, nil},
		{"super-admin group", super, true, "", "123@g.us", nil},
	}
	for _, tc := range denied {
		allowed, _ := contentAccessDecision(tc.user, tc.isSuper, tc.tenantID, tc.jid, tc.assignment)
		require.False(t, allowed, tc.name)
	}

	allowedCases := []struct {
		name       string
		user       *store.SessionUser
		jid        string
		assignment *store.ChatAssignment
	}{
		{"assignee open DM", agent, dm, openMine},
		{"supervisor pending DM", supervisor, dm, nil},
		{"tenant group", agent, "123@g.us", nil},
		{"tenant newsletter", agent, "123@newsletter", nil},
		{"tenant status", agent, "status@broadcast", nil},
	}
	for _, tc := range allowedCases {
		allowed, _ := contentAccessDecision(tc.user, false, tenantID, tc.jid, tc.assignment)
		require.True(t, allowed, tc.name)
	}

	// Supervisor helpers never crown the super-admin.
	require.False(t, hasSupervisorView(super))
	require.False(t, isScheduleSupervisor(super))
	require.True(t, hasSupervisorView(supervisor))
}
