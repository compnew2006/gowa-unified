package store

// Audit L-06: unknown/inactive usernames must cost the same bcrypt
// work as a wrong password (no username timing oracle). Asserted
// structurally via the bcryptCompare seam — which hash each path
// compares against — instead of flaky wall-clock timing.

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"
)

func TestAuthenticateUserDummyCompare(t *testing.T) {
	// The dummy hash must be a valid bcrypt hash at the same cost
	// real user passwords are hashed at, or the timing differs.
	cost, err := bcrypt.Cost([]byte(dummyPasswordHash))
	require.NoError(t, err)
	require.Equal(t, bcrypt.DefaultCost, cost)

	st, err := OpenLiteDB(filepath.Join(t.TempDir(), "gowa-lite.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = st.Close() })
	ctx := context.Background()

	tenant, err := st.CreateTenant(ctx, &Tenant{Name: "Dummy Co"})
	require.NoError(t, err)
	realHash, err := bcrypt.GenerateFromPassword([]byte("password123"), bcrypt.MinCost)
	require.NoError(t, err)
	user, err := st.CreateUser(ctx, &User{
		TenantID: &tenant.ID, Username: "dummy-user", DisplayName: "dummy-user",
		Role: "agent", PasswordHash: string(realHash), IsActive: true,
	})
	require.NoError(t, err)

	var compared []string
	orig := bcryptCompare
	bcryptCompare = func(hash, password []byte) error {
		compared = append(compared, string(hash))
		if string(hash) == dummyPasswordHash {
			// Don't pay DefaultCost in the test; the assertion is
			// structural (which hash), and the cost is checked above.
			return bcrypt.ErrMismatchedHashAndPassword
		}
		return orig(hash, password)
	}
	t.Cleanup(func() { bcryptCompare = orig })

	// Unknown user: exactly one compare, against the dummy hash.
	compared = nil
	_, err = st.AuthenticateUser(ctx, "no-such-user", "password123")
	require.ErrorIs(t, err, ErrInvalidCredentials)
	require.Equal(t, []string{dummyPasswordHash}, compared)

	// Known user, wrong password: one compare, against the real hash.
	compared = nil
	_, err = st.AuthenticateUser(ctx, "dummy-user", "wrong-password")
	require.ErrorIs(t, err, ErrInvalidCredentials)
	require.Equal(t, []string{string(realHash)}, compared)

	// Inactive user, CORRECT password: still refused, and the compare
	// is against the dummy hash (timing must not reveal the account
	// exists-but-inactive, nor confirm the password).
	require.NoError(t, st.SetUserActive(ctx, user.ID, false))
	compared = nil
	_, err = st.AuthenticateUser(ctx, "dummy-user", "password123")
	require.ErrorIs(t, err, ErrInvalidCredentials)
	require.Equal(t, []string{dummyPasswordHash}, compared)
}
