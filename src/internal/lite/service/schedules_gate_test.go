package service_test

import (
	"testing"

	domainSend "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/send"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// F-14: the device schedule list applies the same content
// redaction as the chat-scoped list. An agent sees schedules for
// chats assigned to them (and their own created schedules), never
// another chat's phone + message summary; the supervisor sees
// all; the super-admin sees none of a tenant's schedules.
func TestDeviceScheduleListContentRedaction(t *testing.T) {
	env := newScheduleTestEnv(t, "gate")
	admin := env.adminUser()
	agent := env.addAgent(t, "agent-gate")
	agentUser := env.agentUser(t, agent.ID)

	// Admin creates a schedule for a pending chat: hidden from the
	// agent on the device list (previously leaked phone+summary).
	_, err := env.svc.CreateDeviceSchedule(env.ctx, admin, "dev-gate", "",
		futureInput("628111111111", "secret pending"), nil)
	require.NoError(t, err)
	// Agent creates their own: creator exception keeps it visible.
	own, err := env.svc.CreateDeviceSchedule(env.ctx, agentUser, "dev-gate", "",
		futureInput("628222222222", "mine"), nil)
	require.NoError(t, err)

	list, err := env.svc.ListDeviceSchedules(env.ctx, agentUser, "dev-gate", "",
		domainSend.ScheduleFilter{Limit: 25})
	require.NoError(t, err)
	require.Len(t, list.Data, 1)
	require.Equal(t, own.ScheduleID, list.Data[0].ID)
	require.True(t, list.ContentRedacted)
	require.Equal(t, "pending", list.RedactionReason)
	require.Equal(t, 1, list.Pagination.Total)

	// Supervisor (tenant admin) sees both, no redaction.
	list, err = env.svc.ListDeviceSchedules(env.ctx, admin, "dev-gate", "",
		domainSend.ScheduleFilter{Limit: 25})
	require.NoError(t, err)
	require.Len(t, list.Data, 2)
	require.False(t, list.ContentRedacted)

	// Super-admin: no tenant content at the service layer either.
	super := &store.SessionUser{
		User: &store.User{ID: 999, Role: "super_admin"}, IsSuperAdmin: true,
		Permissions: store.AllPermissionKeys,
	}
	superCtx := service.WithTenant(env.ctx, "", true)
	list, err = env.svc.ListDeviceSchedules(superCtx, super, "dev-gate", "",
		domainSend.ScheduleFilter{Limit: 25})
	if err == nil {
		require.Empty(t, list.Data)
		require.True(t, list.ContentRedacted)
	}
}
