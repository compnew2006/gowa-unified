package service_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// S7 A-batch: admin-path errors that used to surface as 500s (or, for
// device grants / the gateway probe, as silent false successes).

// 1. Tenant create with a duplicate admin username → ErrUsernameTaken
// (409 USERNAME_TAKEN), and no partial tenant is left behind.
func TestS7TenantCreateDuplicateAdminUsername(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	tenants := service.NewTenantService(st)
	plan := mustPlan(t, st, 0, 0, 0)

	_, _, err := tenants.CreateTenantWithAdmin(
		ctx, "First Co", plan.ID, nil, "admina", "password123", "Admin A")
	require.NoError(t, err)

	// Case-insensitive collision, like user create.
	_, _, err = tenants.CreateTenantWithAdmin(
		ctx, "Second Co", plan.ID, nil, "ADMINA", "password123", "Admin A2")
	require.ErrorIs(t, err, store.ErrUsernameTaken)

	list, err := tenants.ListTenants(ctx)
	require.NoError(t, err)
	require.Len(t, list, 1, "no partial tenant from the refused create")
	require.Equal(t, "First Co", list[0].Name)
}

// 2. Deleting a plan still assigned to a tenant → a typed in-use
// conflict (409 PLAN_IN_USE), not a generic internal error. The plan
// survives; once unassigned it deletes cleanly.
func TestS7DeleteInUsePlan(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	tenants := service.NewTenantService(st)
	plans := service.NewPlanService(st)
	plan := mustPlan(t, st, 0, 0, 0)
	tenant, _, err := tenants.CreateTenantWithAdmin(
		ctx, "Plan Co", plan.ID, nil, "plan-admin", "password123", "Plan Admin")
	require.NoError(t, err)

	err = plans.DeletePlan(ctx, plan.ID)
	require.Error(t, err)
	require.Contains(t, err.Error(), "plan is assigned to tenants")
	_, err = plans.GetPlan(ctx, plan.ID)
	require.NoError(t, err, "in-use plan survives the refused delete")

	require.NoError(t, tenants.DeleteTenant(ctx, tenant.ID))
	require.NoError(t, plans.DeletePlan(ctx, plan.ID))
}

// Audit: plans.name is UNIQUE COLLATE NOCASE — a duplicate name on
// create or rename is a 409-style conflict, not a 500.
func TestS7DuplicatePlanName(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	plans := service.NewPlanService(st)

	_, err := plans.CreatePlan(ctx, &store.Plan{Name: "Growth"})
	require.NoError(t, err)
	_, err = plans.CreatePlan(ctx, &store.Plan{Name: "growth"})
	require.Error(t, err)
	require.Contains(t, err.Error(), "plan name already taken")

	other, err := plans.CreatePlan(ctx, &store.Plan{Name: "Starter"})
	require.NoError(t, err)
	_, err = plans.UpdatePlan(ctx, other.ID, &store.Plan{Name: "GROWTH"})
	require.Error(t, err)
	require.Contains(t, err.Error(), "plan name already taken")
}

// Audit: chat_lists UNIQUE(user_id, name) — a duplicate list name is
// a 409-style conflict, not a 500.
func TestS7DuplicateChatListName(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	tenant, admin := mustTenantAdmin(t, st, "Lists Co", "lists-admin", nil)

	_, err := st.CreateChatList(ctx, tenant.ID, admin.ID, "VIP")
	require.NoError(t, err)
	_, err = st.CreateChatList(ctx, tenant.ID, admin.ID, "vip")
	require.Error(t, err)
	require.Contains(t, err.Error(), "chat list name already taken")
}

// 3. Device grants are validated against the tenant's own devices
// even for a full-permission admin: cross-tenant and nonexistent ids
// are refused (400) on create and update, in bare and scoped form,
// while the tenant's own bare/scoped grants still work.
func TestS7DeviceGrantOwnershipValidation(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	tenantA, adminA := mustTenantAdmin(t, st, "Grant A Co", "grant-a-admin", nil)
	tenantB, _ := mustTenantAdmin(t, st, "Grant B Co", "grant-b-admin", nil)
	adminSU := mustSessionUser(t, st, adminA)
	ctxA := service.WithTenant(ctx, tenantA.ID, false)
	users := service.NewUserService(st, service.NewTenantService(st))

	// A's own devices: an embedded slot (tenant_devices) and a remote
	// device on A's connection (connection_devices). B's slot is
	// mapped to B only.
	require.NoError(t, st.MapDevice(ctx, "slot-a1", tenantA.ID, ""))
	require.NoError(t, st.MapDevice(ctx, "slot-b1", tenantB.ID, ""))
	require.NoError(t, st.UpsertConnectionDevice(ctx, store.ConnectionDevice{
		TenantID: tenantA.ID, ConnectionID: "conn-a", DeviceID: "remote-a1",
		GatewayDeviceID: "remote-a1", LastSeenAt: time.Now().UTC(),
	}))

	// Cross-tenant bare grant on create → refused, no stray user.
	_, err := users.CreateUser(ctxA, adminSU, service.UserCreateInput{
		Username: "cross-agent", DisplayName: "Cross", Password: "password123",
		AllowedDeviceIDs: []string{"slot-b1"},
	})
	var valErr *service.ValidationError
	require.ErrorAs(t, err, &valErr)
	list, err := users.ListUsers(ctxA)
	require.NoError(t, err)
	require.Len(t, list, 1, "refused grant leaves no user behind")

	// Nonexistent grant on create → refused the same way.
	_, err = users.CreateUser(ctxA, adminSU, service.UserCreateInput{
		Username: "ghost-agent", DisplayName: "Ghost", Password: "password123",
		AllowedDeviceIDs: []string{"nonexistent-device-xyz"},
	})
	require.ErrorAs(t, err, &valErr)

	// Own devices in bare, ::bare, and scoped form all grant fine.
	agent, err := users.CreateUser(ctxA, adminSU, service.UserCreateInput{
		Username: "own-agent", DisplayName: "Own", Password: "password123",
		AllowedDeviceIDs: []string{"slot-a1", "conn-a::remote-a1"},
	})
	require.NoError(t, err)
	require.Equal(t, []string{"remote-a1", "slot-a1"}, agent.AllowedDeviceIDs)
	require.Equal(t, []string{"::slot-a1", "conn-a::remote-a1"}, agent.AllowedDevicePairs)

	// Cross-tenant scoped grant on update → refused, grants unchanged.
	_, err = users.UpdateUser(ctxA, adminSU, agent.User.ID, service.UserUpdateInput{
		AllowedDeviceIDs: &[]string{"conn-b::slot-b1"},
	})
	require.ErrorAs(t, err, &valErr)
	ids, _, err := st.GetUserDeviceAccess(ctx, agent.User.ID)
	require.NoError(t, err)
	require.Equal(t, []string{"remote-a1", "slot-a1"}, ids)

	// Scoped form naming A's device on a connection A does not own
	// is refused too (the pair as a whole must belong to A).
	_, err = users.UpdateUser(ctxA, adminSU, agent.User.ID, service.UserUpdateInput{
		AllowedDeviceIDs: &[]string{"conn-b::slot-a1"},
	})
	require.ErrorAs(t, err, &valErr)

	// ::bare update form still works.
	updated, err := users.UpdateUser(ctxA, adminSU, agent.User.ID, service.UserUpdateInput{
		AllowedDeviceIDs: &[]string{"::slot-a1"},
	})
	require.NoError(t, err)
	require.Equal(t, []string{"::slot-a1"}, updated.AllowedDevicePairs)
}

// 4. Gateway probe: an HTTP 200 carrying an error envelope
// ({code:"ERROR", results:null}) is a failure, not ok:true with zero
// devices. The same envelope check guards ordinary fetches.
func TestS7ProbeErrorEnvelope(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": "ERROR", "message": "boom", "results": nil,
		})
	}))
	t.Cleanup(srv.Close)

	client, err := service.NewGowaClient(service.GowaConfig{URL: srv.URL})
	require.NoError(t, err)

	probe := client.Probe(context.Background())
	require.False(t, probe.OK)
	require.Equal(t, "ERROR", probe.Code)
	require.Equal(t, "boom", probe.Error)

	_, err = client.ListDevices(context.Background())
	require.Error(t, err)
	var gwErr *service.GatewayError
	require.ErrorAs(t, err, &gwErr)
	require.Equal(t, "ERROR", gwErr.Code)
}
