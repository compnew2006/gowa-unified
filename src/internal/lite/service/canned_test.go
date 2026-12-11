package service_test

import (
	"context"
	"strings"
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"
)

// Canned responses (PR8): Lite's rule, verified in Gowa-Lite @ 0814ff8
// (server/routes/canned-responses.ts + server/db/canned-responses-repo.ts):
// canned responses are GLOBAL to the team — any logged-in user lists
// and uses all of them; only the write permission (settings:write,
// enforced by PR9's RBAC middleware) gates create/update/delete. There
// is NO owner-hiding rule in Lite, so within a tenant an agent SEES
// another user's response. The plan's "not visible without permission"
// line assumed an owner rule Lite does not have; the tests below assert
// Lite's actual rule. Tenancy still applies: cross-tenant access is a
// 404 (spec D16/R-T4), and created_by/created_by_name record the
// author (Lite Task 3.2/D5 — the row survives its author).

func cannedCtx(t *testing.T, st *store.Store, tag string) (ctx context.Context, admin *store.User, tenant *store.Tenant) {
	t.Helper()
	ctx = context.Background()
	tenants := service.NewTenantService(st)
	plan := mustPlan(t, st, 0, 0, 0)
	tenant, admin, err := tenants.CreateTenantWithAdmin(
		ctx, "Canned Co "+tag, plan.ID, nil, "canned-admin-"+tag, "pw123456", "Canned Admin")
	require.NoError(t, err)
	return service.WithTenant(ctx, tenant.ID, false), admin, tenant
}

func cannedAgent(t *testing.T, st *store.Store, tenantID, username string) *store.SessionUser {
	t.Helper()
	hash, err := bcrypt.GenerateFromPassword([]byte("agentpass"), bcrypt.DefaultCost)
	require.NoError(t, err)
	u, err := st.CreateUser(context.Background(), &store.User{
		TenantID: &tenantID, Username: username, DisplayName: username,
		Role: "agent", PasswordHash: string(hash), IsActive: true,
	})
	require.NoError(t, err)
	return &store.SessionUser{User: u, TenantID: &tenantID}
}

func cannedAdminSession(admin *store.User, tenantID string) *store.SessionUser {
	return &store.SessionUser{User: admin, TenantID: &tenantID, RoleSlug: "admin"}
}

func TestCannedCRUDRoundTrip(t *testing.T) {
	st := openTestStore(t)
	ctx, admin, tenant := cannedCtx(t, st, "crud")
	svc := service.NewCannedService(st)

	created, err := svc.Create(ctx, cannedAdminSession(admin, tenant.ID), "Welcome", "Welcome to our store!")
	require.NoError(t, err)
	require.NotZero(t, created.ID)
	require.Equal(t, "Welcome", created.Title)
	require.Equal(t, "Welcome to our store!", created.Body)
	require.NotNil(t, created.CreatedBy)
	require.Equal(t, admin.ID, *created.CreatedBy)
	require.Equal(t, "Canned Admin", created.CreatedByName)

	list, err := svc.List(ctx)
	require.NoError(t, err)
	require.Len(t, list, 1)
	require.Equal(t, created.ID, list[0].ID)

	// Partial update: body only; title and author survive.
	body := "Welcome — how can we help today?"
	updated, err := svc.Update(ctx, created.ID, nil, &body)
	require.NoError(t, err)
	require.Equal(t, "Welcome", updated.Title)
	require.Equal(t, body, updated.Body)
	require.Equal(t, admin.ID, *updated.CreatedBy)

	require.NoError(t, svc.Delete(ctx, created.ID))
	list, err = svc.List(ctx)
	require.NoError(t, err)
	require.Empty(t, list)

	// A deleted row is gone: update and delete both 404.
	_, err = svc.Update(ctx, created.ID, nil, &body)
	require.ErrorIs(t, err, store.ErrNotFound)
	require.ErrorIs(t, svc.Delete(ctx, created.ID), store.ErrNotFound)
	// Unknown ids 404 too.
	require.ErrorIs(t, svc.Delete(ctx, 999999), store.ErrNotFound)
}

func TestCannedValidation(t *testing.T) {
	st := openTestStore(t)
	ctx, admin, tenant := cannedCtx(t, st, "val")
	svc := service.NewCannedService(st)
	adminSession := cannedAdminSession(admin, tenant.ID)

	for _, tc := range []struct {
		name  string
		title string
		body  string
	}{
		{"empty title", "", "some body"},
		{"blank title", "   ", "some body"},
		{"title too long", strings.Repeat("x", 101), "some body"},
		{"empty body", "Title", ""},
		{"blank body", "Title", "   "},
		{"body too long", "Title", strings.Repeat("x", 4001)},
	} {
		_, err := svc.Create(ctx, adminSession, tc.title, tc.body)
		require.Error(t, err, tc.name)
		var valErr *service.ValidationError
		require.ErrorAs(t, err, &valErr, tc.name)
	}

	// Boundary values pass (Lite zod: title ≤ 100, body ≤ 4000).
	created, err := svc.Create(ctx, adminSession, strings.Repeat("x", 100), strings.Repeat("y", 4000))
	require.NoError(t, err)

	// Update with no fields is a validation error, not a silent no-op
	// (Lite returns null → 404 for this; a 400 names the real problem).
	_, err = svc.Update(ctx, created.ID, nil, nil)
	require.Error(t, err)
	var valErr *service.ValidationError
	require.ErrorAs(t, err, &valErr)
	// Update validation mirrors create.
	tooLong := strings.Repeat("x", 101)
	_, err = svc.Update(ctx, created.ID, &tooLong, nil)
	require.ErrorAs(t, err, &valErr)
}

func TestCannedCrossTenantIsolation(t *testing.T) {
	st := openTestStore(t)
	ctxA, adminA, tenantA := cannedCtx(t, st, "a")
	ctxB, _, _ := cannedCtx(t, st, "b")
	svc := service.NewCannedService(st)

	created, err := svc.Create(ctxA, cannedAdminSession(adminA, tenantA.ID), "Team A", "Only for A")
	require.NoError(t, err)

	// Tenant B lists nothing, and update/delete of A's row 404 —
	// never 403, never a leak (spec D16/R-T4).
	listB, err := svc.List(ctxB)
	require.NoError(t, err)
	require.Empty(t, listB)
	body := "hijack"
	_, err = svc.Update(ctxB, created.ID, nil, &body)
	require.ErrorIs(t, err, store.ErrNotFound)
	require.ErrorIs(t, svc.Delete(ctxB, created.ID), store.ErrNotFound)

	// A's row is untouched by B's attempts.
	listA, err := svc.List(ctxA)
	require.NoError(t, err)
	require.Len(t, listA, 1)
	require.Equal(t, "Only for A", listA[0].Body)
}

func TestCannedVisibleToOtherUsersInTenant(t *testing.T) {
	st := openTestStore(t)
	ctx, admin, tenant := cannedCtx(t, st, "team")
	svc := service.NewCannedService(st)

	created, err := svc.Create(ctx, cannedAdminSession(admin, tenant.ID), "Shared", "Everyone on the team uses this")
	require.NoError(t, err)

	// An agent in the SAME tenant sees the admin's response (Lite:
	// GET is open to any logged-in user; responses are team-global).
	agent := cannedAgent(t, st, tenant.ID, "canned-agent-team")
	agentCtx := service.WithTenant(context.Background(), tenant.ID, false)
	list, err := svc.List(agentCtx)
	require.NoError(t, err)
	require.Len(t, list, 1)
	require.Equal(t, created.ID, list[0].ID)
	require.Equal(t, "Shared", list[0].Title)
	_ = agent
}

func TestCannedSuperAdminOwnsNothing(t *testing.T) {
	st := openTestStore(t)
	ctx, admin, tenant := cannedCtx(t, st, "sa")
	svc := service.NewCannedService(st)
	superCtx := service.WithTenant(context.Background(), "", true)

	// The platform super-admin owns no tenant (spec D15, same rule as
	// DeviceService.tenantForWrite): it cannot create tenant-owned
	// rows, and its list is empty.
	_, err := svc.Create(superCtx, cannedAdminSession(admin, tenant.ID), "Nope", "No tenant")
	require.Error(t, err)
	var valErr *service.ValidationError
	require.ErrorAs(t, err, &valErr)
	list, err := svc.List(superCtx)
	require.NoError(t, err)
	require.Empty(t, list)

	// And it cannot reach a tenant's row by id either (fail closed).
	created, err := svc.Create(ctx, cannedAdminSession(admin, tenant.ID), "Tenant one", "Owned by the tenant")
	require.NoError(t, err)
	body := "hijack"
	_, err = svc.Update(superCtx, created.ID, nil, &body)
	require.ErrorIs(t, err, store.ErrNotFound)
	require.ErrorIs(t, svc.Delete(superCtx, created.ID), store.ErrNotFound)
}

func TestCannedRequiresTenant(t *testing.T) {
	st := openTestStore(t)
	svc := service.NewCannedService(st)
	_, err := svc.List(context.Background())
	require.ErrorIs(t, err, service.ErrNoTenant)
}
