package service_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// F-5: device grants fail closed and user create/edit is atomic.
//
// An empty grant means unrestricted, so a grant read error must
// surface as an error everywhere the grant is loaded — never as an
// empty allow-list. And user create/edit writes the user row, the
// grant replacement, and the session revocation in one transaction:
// a failure at any step leaves no partial effect behind. Faults are
// injected with SQLite triggers that RAISE(ABORT) on the exact
// statement under test, so each step is proven against the real
// store, not a mock.

type f5Env struct {
	st      *store.Store
	tenant  *store.Tenant
	adminSU *store.SessionUser
	tctx    context.Context
	users   *service.UserService
}

func newF5Env(t *testing.T, tag string) *f5Env {
	t.Helper()
	st := openTestStore(t)
	ctx := context.Background()
	tenant, admin := mustTenantAdmin(t, st, "F5 "+tag, "f5-"+tag+"-admin", nil)
	// Two tenant-owned devices a bare grant may name (S7).
	require.NoError(t, st.MapDevice(ctx, "dev-1", tenant.ID, ""))
	require.NoError(t, st.MapDevice(ctx, "dev-2", tenant.ID, ""))
	return &f5Env{
		st:      st,
		tenant:  tenant,
		adminSU: mustSessionUser(t, st, admin),
		tctx:    service.WithTenant(ctx, tenant.ID, false),
		users:   service.NewUserService(st, service.NewTenantService(st)),
	}
}

// injectFault installs a trigger that aborts every statement
// matching event ("INSERT ON users", "DELETE ON sessions", ...)
// while it exists. The returned func drops it.
func (e *f5Env) injectFault(t *testing.T, event string) func() {
	t.Helper()
	ctx := context.Background()
	_, err := e.st.ExecForTest(ctx, fmt.Sprintf(
		"CREATE TRIGGER f5_fault BEFORE %s BEGIN SELECT RAISE(ABORT, 'f5 injected fault'); END", event))
	require.NoError(t, err)
	return func() {
		_, err := e.st.ExecForTest(ctx, "DROP TRIGGER IF EXISTS f5_fault")
		require.NoError(t, err)
	}
}

func TestF5GrantReadErrorFailsClosed(t *testing.T) {
	env := newF5Env(t, "read")
	ctx := context.Background()

	agent, err := env.users.CreateUser(env.tctx, env.adminSU, service.UserCreateInput{
		Username: "f5-restricted", DisplayName: "Restricted", Password: "password123",
		AllowedDeviceIDs: []string{"dev-1"},
	})
	require.NoError(t, err)
	require.Equal(t, []string{"dev-1"}, agent.AllowedDeviceIDs)
	token, err := env.st.CreateSession(ctx, agent.User.ID)
	require.NoError(t, err)

	// Break the grant table: every grant load now errors.
	_, err = env.st.ExecForTest(ctx, "ALTER TABLE user_device_access RENAME TO user_device_access_bak")
	require.NoError(t, err)

	// Session resolution refuses instead of returning the user
	// with an empty (unrestricted) grant.
	su, err := env.st.SessionUserForUser(ctx, agent.User)
	require.Error(t, err)
	require.Nil(t, su)
	su, err = env.st.GetSessionUser(ctx, token)
	require.Error(t, err)
	require.NotErrorIs(t, err, store.ErrNotFound,
		"a grant-load failure is a server error, not a dead session")
	require.Nil(t, su)

	// The auth service (RequireAuth's path) refuses too.
	auth := service.NewAuthService(env.st, service.NewTenantService(env.st))
	_, err = auth.ValidateSession(ctx, token)
	require.Error(t, err)

	// And so does the user listing, which hydrates every grant.
	_, err = env.users.ListUsers(env.tctx)
	require.Error(t, err)

	// Restore: the same session resolves again, grant intact.
	_, err = env.st.ExecForTest(ctx, "ALTER TABLE user_device_access_bak RENAME TO user_device_access")
	require.NoError(t, err)
	su, err = env.st.GetSessionUser(ctx, token)
	require.NoError(t, err)
	require.Equal(t, []string{"dev-1"}, su.AllowedDeviceIDs)
}

func TestF5CreateUserAtomicOnGrantFailure(t *testing.T) {
	env := newF5Env(t, "create-grant")
	ctx := context.Background()

	drop := env.injectFault(t, "INSERT ON user_device_access")
	_, err := env.users.CreateUser(env.tctx, env.adminSU, service.UserCreateInput{
		Username: "f5-new-agent", DisplayName: "New Agent", Password: "password123",
		AllowedDeviceIDs: []string{"dev-1"},
	})
	require.Error(t, err)
	drop()

	// No partial effect: the user row did not survive the failed
	// grant write (it would have held the empty, unrestricted
	// grant).
	_, err = env.st.GetUserByUsername(ctx, "f5-new-agent")
	require.ErrorIs(t, err, store.ErrNotFound)
	list, err := env.users.ListUsers(env.tctx)
	require.NoError(t, err)
	require.Len(t, list, 1, "only the admin exists")

	// The same create succeeds once the fault is gone.
	created, err := env.users.CreateUser(env.tctx, env.adminSU, service.UserCreateInput{
		Username: "f5-new-agent", DisplayName: "New Agent", Password: "password123",
		AllowedDeviceIDs: []string{"dev-1"},
	})
	require.NoError(t, err)
	require.Equal(t, []string{"dev-1"}, created.AllowedDeviceIDs)
}

func TestF5CreateUserAtomicOnUserInsertFailure(t *testing.T) {
	env := newF5Env(t, "create-user")
	ctx := context.Background()

	drop := env.injectFault(t, "INSERT ON users WHEN NEW.username = 'f5-blocked'")
	_, err := env.users.CreateUser(env.tctx, env.adminSU, service.UserCreateInput{
		Username: "f5-blocked", DisplayName: "Blocked", Password: "password123",
		AllowedDeviceIDs: []string{"dev-1"},
	})
	require.Error(t, err)
	drop()

	_, err = env.st.GetUserByUsername(ctx, "f5-blocked")
	require.ErrorIs(t, err, store.ErrNotFound)
	list, err := env.users.ListUsers(env.tctx)
	require.NoError(t, err)
	require.Len(t, list, 1, "only the admin exists")
}

// One edit touching every step — display name, password, grant
// replacement, session revocation — with a fault injected at each
// step in turn. Every fault must roll the WHOLE edit back; with no
// fault the edit lands and the password change revokes the session.
func TestF5UpdateUserAtomicEachStep(t *testing.T) {
	faults := []struct {
		name  string
		event func(agentID int64) string
	}{
		{"user row update", func(int64) string { return "UPDATE ON users" }},
		{"grant delete", func(int64) string { return "DELETE ON user_device_access" }},
		{"grant insert", func(int64) string { return "INSERT ON user_device_access" }},
		{"session revoke", func(agentID int64) string {
			return fmt.Sprintf("DELETE ON sessions WHEN OLD.user_id = %d", agentID)
		}},
	}
	for _, fault := range faults {
		t.Run(fault.name, func(t *testing.T) {
			env := newF5Env(t, "upd")
			ctx := context.Background()

			agent, err := env.users.CreateUser(env.tctx, env.adminSU, service.UserCreateInput{
				Username: "f5-agent", DisplayName: "Agent One", Password: "password123",
				AllowedDeviceIDs: []string{"dev-1"},
			})
			require.NoError(t, err)
			token, err := env.st.CreateSession(ctx, agent.User.ID)
			require.NoError(t, err)

			edit := service.UserUpdateInput{
				DisplayName:      strPtr("Agent Two"),
				Password:         strPtr("newpassword123"),
				AllowedDeviceIDs: &[]string{"dev-2"},
			}

			drop := env.injectFault(t, fault.event(agent.User.ID))
			_, err = env.users.UpdateUser(env.tctx, env.adminSU, agent.User.ID, edit)
			require.Error(t, err)
			drop()

			// No partial effect from any step.
			row, err := env.st.GetUserByIDScoped(ctx, env.tenant.ID, agent.User.ID)
			require.NoError(t, err)
			require.Equal(t, "Agent One", row.DisplayName)
			_, err = env.st.AuthenticateUser(ctx, "f5-agent", "password123")
			require.NoError(t, err, "old password still works")
			_, err = env.st.AuthenticateUser(ctx, "f5-agent", "newpassword123")
			require.ErrorIs(t, err, store.ErrInvalidCredentials, "new password did not land")
			ids, _, err := env.st.GetUserDeviceAccess(ctx, agent.User.ID)
			require.NoError(t, err)
			require.Equal(t, []string{"dev-1"}, ids, "old grant intact")
			_, err = env.st.GetSessionUser(ctx, token)
			require.NoError(t, err, "session not revoked by a rolled-back edit")

			// Fault gone: the same edit lands whole, and the
			// password change revokes the live session with it.
			updated, err := env.users.UpdateUser(env.tctx, env.adminSU, agent.User.ID, edit)
			require.NoError(t, err)
			require.Equal(t, "Agent Two", updated.User.DisplayName)
			require.Equal(t, []string{"dev-2"}, updated.AllowedDeviceIDs)
			_, err = env.st.GetSessionUser(ctx, token)
			require.ErrorIs(t, err, store.ErrNotFound, "password change revoked the session")
			_, err = env.st.AuthenticateUser(ctx, "f5-agent", "newpassword123")
			require.NoError(t, err)
			_, err = env.st.AuthenticateUser(ctx, "f5-agent", "password123")
			require.ErrorIs(t, err, store.ErrInvalidCredentials)
		})
	}
}
