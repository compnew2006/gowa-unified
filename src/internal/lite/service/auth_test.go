package service_test

import (
	"context"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

func openAuthService(t *testing.T) (*store.Store, *service.AuthService) {
	t.Helper()
	st := openTestStore(t)
	tenants := service.NewTenantService(st)
	return st, service.NewAuthService(st, tenants)
}

func mustTenantAdmin(t *testing.T, st *store.Store, name, username string, expiresAt *time.Time) (*store.Tenant, *store.User) {
	t.Helper()
	tenants := service.NewTenantService(st)
	plan := mustPlan(t, st, 0, 0, 0)
	tenant, admin, err := tenants.CreateTenantWithAdmin(
		context.Background(), name, plan.ID, expiresAt, username, "password123", username)
	require.NoError(t, err)
	return tenant, admin
}

func TestLoginSuccessAndFailure(t *testing.T) {
	st, auth := openAuthService(t)
	ctx := context.Background()
	_, admin := mustTenantAdmin(t, st, "Login Co", "login-admin", nil)

	token, user, err := auth.Login(ctx, "login-admin", "password123", "")
	require.NoError(t, err)
	require.NotEmpty(t, token)
	require.Equal(t, admin.ID, user.User.ID)
	require.NotNil(t, user.TenantID)
	require.False(t, user.IsSuperAdmin)

	_, _, err = auth.Login(ctx, "login-admin", "wrong-password", "")
	require.ErrorIs(t, err, store.ErrInvalidCredentials)
	_, _, err = auth.Login(ctx, "no-such-user", "password123", "")
	require.ErrorIs(t, err, store.ErrInvalidCredentials)

	// The resolved session carries the tenant: /api/auth/me works off it.
	me, err := auth.Me(ctx, token)
	require.NoError(t, err)
	require.Equal(t, admin.ID, me.User.ID)
}

func TestExpiredTenantLoginBlocked(t *testing.T) {
	st, auth := openAuthService(t)
	ctx := context.Background()
	past := time.Now().Add(-time.Hour)
	mustTenantAdmin(t, st, "Expired Co", "expired-admin", &past)

	_, _, err := auth.Login(ctx, "expired-admin", "password123", "")
	require.ErrorIs(t, err, service.ErrTenantExpired)
	var expErr *service.TenantExpiredError
	require.ErrorAs(t, err, &expErr)
	// The error carries the renewal notice; the tenant's data is retained.
	require.Contains(t, expErr.Error(), "TENANT_EXPIRED")
	require.Contains(t, expErr.Error(), "renew")
}

func TestSuperAdminLoginIsPlatformScoped(t *testing.T) {
	_, auth := openAuthService(t)
	ctx := context.Background()
	t.Setenv("ADMIN_PASSCODE", "bootstrap-passcode")

	token, user, err := auth.Setup(ctx, "bootstrap-passcode", "root", "password123", "Root Admin", "")
	require.NoError(t, err)
	require.NotEmpty(t, token)
	require.Nil(t, user.TenantID)
	require.True(t, user.IsSuperAdmin)
	require.Equal(t, "super_admin", user.User.Role)

	// A second login with the created credentials is still platform-scoped.
	token2, user2, err := auth.Login(ctx, "root", "password123", "")
	require.NoError(t, err)
	require.NotEmpty(t, token2)
	require.Nil(t, user2.TenantID)
	require.True(t, user2.IsSuperAdmin)
}

func TestPasscodeBootstrapOnlyOnce(t *testing.T) {
	_, auth := openAuthService(t)
	ctx := context.Background()
	t.Setenv("ADMIN_PASSCODE", "bootstrap-passcode")

	_, _, err := auth.Setup(ctx, "bootstrap-passcode", "root", "password123", "Root", "")
	require.NoError(t, err)

	// Second bootstrap is refused — the passcode is a first-admin
	// credential only (spec D6, Lite Task 1.4/S7).
	_, _, err = auth.Setup(ctx, "bootstrap-passcode", "root2", "password123", "Root 2", "")
	require.ErrorIs(t, err, service.ErrAlreadyBootstrapped)

	// A wrong passcode never bootstraps.
	_, _, err = auth.Setup(ctx, "wrong-passcode", "root3", "password123", "Root 3", "")
	require.ErrorIs(t, err, service.ErrAlreadyBootstrapped)
}

func TestSetupRefusesWrongPasscode(t *testing.T) {
	_, auth := openAuthService(t)
	ctx := context.Background()
	t.Setenv("ADMIN_PASSCODE", "bootstrap-passcode")

	_, _, err := auth.Setup(ctx, "not-the-passcode", "root", "password123", "Root", "")
	require.ErrorIs(t, err, service.ErrInvalidPasscode)
}

// Hosted bootstrap race (P0): with no ADMIN_PASSCODE configured the
// first visitor must NEVER become super-admin — setup is disabled
// outright, on a virgin DB and after tenant users exist alike.
func TestSetupWithoutEnvPasscodeIsDisabled(t *testing.T) {
	st, auth := openAuthService(t)
	ctx := context.Background()
	t.Setenv("ADMIN_PASSCODE", "")

	// Virgin DB, no passcode: refused, and nothing is created.
	_, _, err := auth.Setup(ctx, "", "root", "password123", "Root", "")
	require.ErrorIs(t, err, service.ErrSetupDisabled)
	_, _, err = auth.Setup(ctx, "anything", "root", "password123", "Root", "")
	require.ErrorIs(t, err, service.ErrSetupDisabled)
	n, err := st.CountSuperAdmins(ctx)
	require.NoError(t, err)
	require.Zero(t, n)

	// Tenant users existing changes nothing while no passcode is set.
	mustTenantAdmin(t, st, "Setup Co", "setup-admin", nil)
	_, _, err = auth.Setup(ctx, "", "root", "password123", "Root", "")
	require.ErrorIs(t, err, service.ErrSetupDisabled)
}

// Inverse race: a trial/tenant signup landing before the operator
// completes setup must not lock setup forever. Availability is
// counted by super-admins only, so with ADMIN_PASSCODE set setup
// still works exactly once even though tenant users already exist.
func TestSetupAfterTenantUsersWithPasscode(t *testing.T) {
	st, auth := openAuthService(t)
	ctx := context.Background()
	mustTenantAdmin(t, st, "Trial Co", "trial-admin", nil)
	t.Setenv("ADMIN_PASSCODE", "bootstrap-passcode")

	// Wrong passcode still refused.
	_, _, err := auth.Setup(ctx, "wrong-passcode", "root", "password123", "Root", "")
	require.ErrorIs(t, err, service.ErrInvalidPasscode)

	// Correct passcode creates the super-admin despite existing users.
	_, user, err := auth.Setup(ctx, "bootstrap-passcode", "root", "password123", "Root", "")
	require.NoError(t, err)
	require.True(t, user.IsSuperAdmin)

	// Second setup refused.
	_, _, err = auth.Setup(ctx, "bootstrap-passcode", "root2", "password123", "Root 2", "")
	require.ErrorIs(t, err, service.ErrAlreadyBootstrapped)
}

func TestPasscodeIsNeverALoginPassword(t *testing.T) {
	_, auth := openAuthService(t)
	ctx := context.Background()
	t.Setenv("ADMIN_PASSCODE", "bootstrap-passcode")

	// Boot guard (Lite S7): once an admin exists the passcode is dead —
	// it must not log anyone in, even as the super-admin's password.
	_, _, err := auth.Setup(ctx, "bootstrap-passcode", "root", "password123", "Root", "")
	require.NoError(t, err)
	_, _, err = auth.Login(ctx, "root", "bootstrap-passcode", "")
	require.ErrorIs(t, err, store.ErrInvalidCredentials)
}

func TestLogoutAndLogoutEverywhere(t *testing.T) {
	st, auth := openAuthService(t)
	ctx := context.Background()
	_, admin := mustTenantAdmin(t, st, "Logout Co", "logout-admin", nil)

	token1, _, err := auth.Login(ctx, "logout-admin", "password123", "")
	require.NoError(t, err)
	token2, _, err := auth.Login(ctx, "logout-admin", "password123", "")
	require.NoError(t, err)

	require.NoError(t, auth.Logout(ctx, token1))
	_, err = auth.Me(ctx, token1)
	require.ErrorIs(t, err, store.ErrNotFound)
	_, err = auth.Me(ctx, token2)
	require.NoError(t, err)

	revoked, err := auth.LogoutEverywhere(ctx, admin.ID, token2)
	require.NoError(t, err)
	require.Equal(t, int64(0), revoked)
	_, err = auth.Me(ctx, token2)
	require.NoError(t, err)

	token3, _, err := auth.Login(ctx, "logout-admin", "password123", "")
	require.NoError(t, err)
	revoked, err = auth.LogoutEverywhere(ctx, admin.ID, token2)
	require.NoError(t, err)
	require.Equal(t, int64(1), revoked)
	_, err = auth.Me(ctx, token3)
	require.ErrorIs(t, err, store.ErrNotFound)
	_, err = auth.Me(ctx, token2)
	require.NoError(t, err)
}

func TestAuthStatus(t *testing.T) {
	ctx := context.Background()

	// Truth table: initialized means a super-admin exists;
	// setup_available means Setup would accept a bootstrap attempt
	// (no super-admin AND ADMIN_PASSCODE is set — tenant users never
	// count); setup_disabled means no super-admin and no passcode
	// configured. Each row gets a fresh store.
	t.Run("virgin no passcode", func(t *testing.T) {
		_, auth := openAuthService(t)
		t.Setenv("ADMIN_PASSCODE", "")
		initialized, setupAvailable, passcodeRequired, setupDisabled, _, _, user, err := auth.AuthStatus(ctx, "")
		require.NoError(t, err)
		require.False(t, initialized)
		// No passcode configured → setup disabled, never offered to
		// the first visitor (hosted bootstrap race).
		require.False(t, setupAvailable)
		require.False(t, passcodeRequired)
		require.True(t, setupDisabled)
		require.Nil(t, user)
	})

	t.Run("virgin with passcode", func(t *testing.T) {
		// D2: this row used to report initialized=true (passcode
		// set), so the UI showed login instead of first-admin setup.
		_, auth := openAuthService(t)
		t.Setenv("ADMIN_PASSCODE", "some-passcode")
		initialized, setupAvailable, passcodeRequired, setupDisabled, _, _, user, err := auth.AuthStatus(ctx, "")
		require.NoError(t, err)
		require.False(t, initialized)
		require.True(t, setupAvailable)
		// D34: virgin DB + passcode set → the Setup page must show
		// the «رمز الإعداد» field.
		require.True(t, passcodeRequired)
		require.False(t, setupDisabled)
		require.Nil(t, user)
	})

	t.Run("super-admin exists", func(t *testing.T) {
		_, auth := openAuthService(t)
		t.Setenv("ADMIN_PASSCODE", "bootstrap-passcode")
		token, _, err := auth.Setup(ctx, "bootstrap-passcode", "root", "password123", "Root", "")
		require.NoError(t, err)
		initialized, setupAvailable, passcodeRequired, setupDisabled, _, _, user, err := auth.AuthStatus(ctx, "")
		require.NoError(t, err)
		require.True(t, initialized)
		require.False(t, setupAvailable)
		// D34: an active super-admin exists → no passcode is ever
		// required, even though ADMIN_PASSCODE is still set.
		require.False(t, passcodeRequired)
		require.False(t, setupDisabled)
		require.Nil(t, user)

		// An authenticated super-admin session still resolves.
		initialized, setupAvailable, passcodeRequired, setupDisabled, _, _, user, err = auth.AuthStatus(ctx, token)
		require.NoError(t, err)
		require.True(t, initialized)
		require.False(t, setupAvailable)
		require.False(t, passcodeRequired)
		require.False(t, setupDisabled)
		require.NotNil(t, user)
		require.Equal(t, "root", user.User.Username)
	})

	t.Run("tenant users no super-admin no passcode", func(t *testing.T) {
		st, auth := openAuthService(t)
		t.Setenv("ADMIN_PASSCODE", "")
		mustTenantAdmin(t, st, "Status Co", "status-admin", nil)
		initialized, setupAvailable, passcodeRequired, setupDisabled, _, _, user, err := auth.AuthStatus(ctx, "")
		require.NoError(t, err)
		require.False(t, initialized)
		require.False(t, setupAvailable)
		require.False(t, passcodeRequired)
		require.True(t, setupDisabled)
		require.Nil(t, user)

		// The tenant admin can still log in and resolves.
		token, _, err := auth.Login(ctx, "status-admin", "password123", "")
		require.NoError(t, err)
		initialized, setupAvailable, passcodeRequired, setupDisabled, _, _, user, err = auth.AuthStatus(ctx, token)
		require.NoError(t, err)
		require.False(t, initialized)
		require.False(t, setupAvailable)
		require.False(t, passcodeRequired)
		require.True(t, setupDisabled)
		require.NotNil(t, user)
		require.Equal(t, "status-admin", user.User.Username)
	})

	t.Run("tenant users no super-admin with passcode", func(t *testing.T) {
		st, auth := openAuthService(t)
		t.Setenv("ADMIN_PASSCODE", "some-passcode")
		mustTenantAdmin(t, st, "Status Co", "status-admin", nil)
		initialized, setupAvailable, passcodeRequired, setupDisabled, _, _, user, err := auth.AuthStatus(ctx, "")
		require.NoError(t, err)
		require.False(t, initialized)
		require.True(t, setupAvailable)
		// D34: Setup would still demand the passcode (no
		// super-admin, env set) even though tenant users exist —
		// a trial signup first does not lock setup.
		require.True(t, passcodeRequired)
		require.False(t, setupDisabled)
		require.Nil(t, user)
	})
}

func TestUpdatePreferences(t *testing.T) {
	st, auth := openAuthService(t)
	ctx := context.Background()
	_, admin := mustTenantAdmin(t, st, "Pref Co", "pref-admin", nil)

	theme, language := "dark", "en"
	updated, err := auth.UpdatePreferences(ctx, admin.ID, &theme, &language)
	require.NoError(t, err)
	require.Equal(t, "dark", updated.Theme)
	require.Equal(t, "en", updated.Language)

	badTheme := "neon"
	_, err = auth.UpdatePreferences(ctx, admin.ID, &badTheme, nil)
	require.Error(t, err)
	var valErr *service.ValidationError
	require.ErrorAs(t, err, &valErr)

	// At least one field is required (Lite updatePreferencesSchema).
	_, err = auth.UpdatePreferences(ctx, admin.ID, nil, nil)
	require.ErrorAs(t, err, &valErr)
}

func TestWsTicketIssueAndConsume(t *testing.T) {
	st, auth := openAuthService(t)
	ctx := context.Background()
	_, admin := mustTenantAdmin(t, st, "Ticket Co", "ticket-admin", nil)
	token, _, err := auth.Login(ctx, "ticket-admin", "password123", "")
	require.NoError(t, err)

	ticket, err := auth.IssueWsTicket(ctx, admin.ID, token)
	require.NoError(t, err)
	require.NotEmpty(t, ticket)

	// Single-use: the first consume succeeds, the second does not.
	userID, check, ok := auth.ConsumeWsTicket(ticket)
	require.True(t, ok)
	require.Equal(t, admin.ID, userID)
	require.NotNil(t, check)
	require.True(t, check())
	_, _, ok = auth.ConsumeWsTicket(ticket)
	require.False(t, ok)

	// A ticket for a revoked session does not consume.
	token2, _, err := auth.Login(ctx, "ticket-admin", "password123", "")
	require.NoError(t, err)
	ticket2, err := auth.IssueWsTicket(ctx, admin.ID, token2)
	require.NoError(t, err)
	require.NoError(t, auth.Logout(ctx, token2))
	_, _, ok = auth.ConsumeWsTicket(ticket2)
	require.False(t, ok)
}

// L-11: the SessionCheck returned at consume time is what closes an
// open WS socket on revocation. It must flip false on logout, on
// the delete-all-sessions wipe behind password/role/device-access
// change and deactivation (UpdateUser), and on tenant expiry
// (which leaves the session row in place).
func TestWsTicketSessionCheckRevocation(t *testing.T) {
	st, auth := openAuthService(t)
	ctx := context.Background()
	expires := time.Now().Add(time.Hour)
	tenant, admin := mustTenantAdmin(t, st, "Revoke Co", "revoke-admin", &expires)

	consume := func() func() bool {
		t.Helper()
		token, _, err := auth.Login(ctx, "revoke-admin", "password123", "")
		require.NoError(t, err)
		ticket, err := auth.IssueWsTicket(ctx, admin.ID, token)
		require.NoError(t, err)
		_, check, ok := auth.ConsumeWsTicket(ticket)
		require.True(t, ok)
		require.True(t, check())
		return check
	}

	// Logout of the issuing session.
	token, _, err := auth.Login(ctx, "revoke-admin", "password123", "")
	require.NoError(t, err)
	ticket, err := auth.IssueWsTicket(ctx, admin.ID, token)
	require.NoError(t, err)
	_, check, ok := auth.ConsumeWsTicket(ticket)
	require.True(t, ok)
	require.True(t, check())
	require.NoError(t, auth.Logout(ctx, token))
	require.False(t, check(), "logout must revoke the open socket's check")

	// Delete-all-sessions (password/role/device change, deactivate).
	check = consume()
	_, err = st.DeleteAllSessionsForUser(ctx, admin.ID, "")
	require.NoError(t, err)
	require.False(t, check(), "session wipe must revoke the check")

	// Tenant expiry: session row survives, check still flips.
	check = consume()
	_, err = st.ExecForTest(ctx,
		`UPDATE tenants SET expires_at = ? WHERE id = ?`,
		time.Now().Add(-time.Hour).Unix(), tenant.ID)
	require.NoError(t, err)
	require.False(t, check(), "tenant expiry must revoke the check")
}

func TestSetupReopensWhenNoActiveSuperAdmin(t *testing.T) {
	// C1(a): Setup counts only ACTIVE super-admins — a zero-active
	// state re-opens Setup as the recovery path.
	_, auth := openAuthService(t)
	ctx := context.Background()
	t.Setenv("ADMIN_PASSCODE", "bootstrap-passcode")

	_, first, err := auth.Setup(ctx, "bootstrap-passcode", "root", "password123", "Root Admin", "")
	require.NoError(t, err)

	// While an active super-admin exists, Setup refuses.
	_, _, err = auth.Setup(ctx, "bootstrap-passcode", "root2", "password123", "Root 2", "")
	require.ErrorIs(t, err, service.ErrAlreadyBootstrapped)

	// Deactivate the sole super-admin out-of-band (the app-level
	// guard refuses this through SetUserActive — see the store test),
	// then Setup must succeed again: the recovery path.
	st := auth.Store()
	_, err = st.ExecForTest(ctx, "UPDATE users SET is_active = 0 WHERE id = ?", first.User.ID)
	require.NoError(t, err)
	_, second, err := auth.Setup(ctx, "bootstrap-passcode", "root2", "password123", "Root 2", "")
	require.NoError(t, err)
	require.NotEqual(t, first.User.ID, second.User.ID)
	require.True(t, second.IsSuperAdmin)
}
