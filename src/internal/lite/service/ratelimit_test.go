package service

// Audit L-06: login/setup attempt caps. Internal package so tests can
// shrink the caps and drive the limiter clock — at production caps
// each attempt is a DefaultCost bcrypt compare (~0.4s here), which
// would make the unknown-user cases alone take seconds. The handler
// tests cover the real caps over HTTP for login and setup.

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"
)

// openRateLimitService builds an AuthService with small caps and a
// controllable clock, plus one tenant user (MinCost hash: the dummy
// compare for unknown users is DefaultCost by design, known-user
// compares need not be).
func openRateLimitService(t *testing.T) (*AuthService, *time.Time) {
	t.Helper()
	st, err := store.OpenLiteDB(filepath.Join(t.TempDir(), "gowa-lite.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = st.Close() })
	ctx := context.Background()
	tenant, err := st.CreateTenant(ctx, &store.Tenant{Name: "Limit Co"})
	require.NoError(t, err)
	hash, err := bcrypt.GenerateFromPassword([]byte("password123"), bcrypt.MinCost)
	require.NoError(t, err)
	_, err = st.CreateUser(ctx, &store.User{
		TenantID: &tenant.ID, Username: "limit-user", DisplayName: "limit-user",
		Role: "admin", PasswordHash: string(hash), IsActive: true,
	})
	require.NoError(t, err)

	auth := NewAuthService(st, NewTenantService(st))
	auth.loginUserLimit = 3
	auth.loginIPLimit = 100
	auth.setupLimit = 3
	now := time.Now()
	auth.limiter.now = func() time.Time { return now }
	return auth, &now
}

func requireRateLimited(t *testing.T, err error) {
	t.Helper()
	var rateErr *RateLimitError
	require.ErrorAs(t, err, &rateErr)
	require.Positive(t, rateErr.RetryAfter)
	require.LessOrEqual(t, rateErr.RetryAfter, defaultLoginWindow)
}

func TestLoginRateLimitKnownUser(t *testing.T) {
	auth, now := openRateLimitService(t)
	ctx := context.Background()

	// Case variants share the counter (lookup is case-insensitive).
	for _, username := range []string{"limit-user", "LIMIT-USER", "Limit-User"} {
		_, _, err := auth.Login(ctx, username, "wrong-password", "192.0.2.1")
		require.ErrorIs(t, err, store.ErrInvalidCredentials)
	}
	// Cap reached: even the correct password is refused, pre-bcrypt.
	_, _, err := auth.Login(ctx, "limit-user", "password123", "192.0.2.1")
	requireRateLimited(t, err)
	// ...from any IP (the username key is the anchor).
	_, _, err = auth.Login(ctx, "limit-user", "password123", "198.51.100.9")
	requireRateLimited(t, err)

	// Blocked attempts don't extend the window: once it ends, the
	// legitimate user gets in again (no permanent lockout).
	*now = now.Add(defaultLoginWindow + time.Second)
	token, _, err := auth.Login(ctx, "limit-user", "password123", "192.0.2.1")
	require.NoError(t, err)
	require.NotEmpty(t, token)
}

func TestLoginRateLimitUnknownUser(t *testing.T) {
	auth, _ := openRateLimitService(t)
	ctx := context.Background()

	// Unknown usernames limit identically to real ones — the limiter
	// must not become a user-enumeration oracle.
	for range 3 {
		_, _, err := auth.Login(ctx, "no-such-user", "password123", "192.0.2.2")
		require.ErrorIs(t, err, store.ErrInvalidCredentials)
	}
	_, _, err := auth.Login(ctx, "no-such-user", "password123", "192.0.2.2")
	requireRateLimited(t, err)
}

func TestLoginSuccessResetsUserCounter(t *testing.T) {
	auth, _ := openRateLimitService(t)
	ctx := context.Background()

	for range 2 {
		_, _, err := auth.Login(ctx, "limit-user", "wrong-password", "192.0.2.3")
		require.ErrorIs(t, err, store.ErrInvalidCredentials)
	}
	_, _, err := auth.Login(ctx, "limit-user", "password123", "192.0.2.3")
	require.NoError(t, err)
	// Counter cleared by the success: a fresh 3 failures fit.
	for range 3 {
		_, _, err := auth.Login(ctx, "limit-user", "wrong-password", "192.0.2.3")
		require.ErrorIs(t, err, store.ErrInvalidCredentials)
	}
	_, _, err = auth.Login(ctx, "limit-user", "password123", "192.0.2.3")
	requireRateLimited(t, err)
}

func TestLoginIPLimitCountsFailuresOnly(t *testing.T) {
	auth, _ := openRateLimitService(t)
	auth.loginUserLimit = 100
	auth.loginIPLimit = 3
	ctx := context.Background()
	const ip = "192.0.2.4"

	// Credential stuffing across usernames from one IP.
	_, _, err := auth.Login(ctx, "limit-user", "wrong-password", ip)
	require.ErrorIs(t, err, store.ErrInvalidCredentials)
	// A success refunds its IP reservation (shared NAT must not lock
	// out the branch): without the refund the cap would hit one
	// failure earlier than asserted below.
	_, _, err = auth.Login(ctx, "limit-user", "password123", ip)
	require.NoError(t, err)
	for _, username := range []string{"ghost-a", "ghost-b"} {
		_, _, err := auth.Login(ctx, username, "password123", ip)
		require.ErrorIs(t, err, store.ErrInvalidCredentials)
	}
	// 3 failures from this IP: the next attempt is limited even for
	// a fresh username with the correct password...
	_, _, err = auth.Login(ctx, "limit-user", "password123", ip)
	requireRateLimited(t, err)
	// ...but the same login from another IP works.
	_, _, err = auth.Login(ctx, "limit-user", "password123", "198.51.100.4")
	require.NoError(t, err)
}

func TestSetupPasscodeRateLimit(t *testing.T) {
	auth, now := openRateLimitService(t)
	ctx := context.Background()
	t.Setenv("ADMIN_PASSCODE", "bootstrap-passcode")

	for range 3 {
		_, _, err := auth.Setup(ctx, "wrong-passcode", "root", "password123", "Root", "192.0.2.5")
		require.ErrorIs(t, err, ErrInvalidPasscode)
	}
	// Cap reached: even the correct passcode waits out the window,
	// from any IP (global key — IPs can be spoofed/rotated).
	_, _, err := auth.Setup(ctx, "bootstrap-passcode", "root", "password123", "Root", "198.51.100.5")
	requireRateLimited(t, err)

	*now = now.Add(defaultLoginWindow + time.Second)
	token, su, err := auth.Setup(ctx, "bootstrap-passcode", "root", "password123", "Root", "192.0.2.5")
	require.NoError(t, err)
	require.NotEmpty(t, token)
	require.True(t, su.IsSuperAdmin)
}

func TestSetupCorrectPasscodeRefunds(t *testing.T) {
	auth, _ := openRateLimitService(t)
	ctx := context.Background()
	t.Setenv("ADMIN_PASSCODE", "bootstrap-passcode")

	_, _, err := auth.Setup(ctx, "wrong-passcode", "root", "password123", "Root", "192.0.2.6")
	require.ErrorIs(t, err, ErrInvalidPasscode)
	// Correct passcode, invalid password: validation error, and the
	// reservation is refunded — only wrong passcodes consume budget.
	_, _, err = auth.Setup(ctx, "bootstrap-passcode", "root", "short", "Root", "192.0.2.6")
	var valErr *ValidationError
	require.ErrorAs(t, err, &valErr)
	for range 2 {
		_, _, err := auth.Setup(ctx, "wrong-passcode", "root", "password123", "Root", "192.0.2.6")
		require.ErrorIs(t, err, ErrInvalidPasscode)
	}
	_, _, err = auth.Setup(ctx, "wrong-passcode", "root", "password123", "Root", "192.0.2.6")
	requireRateLimited(t, err)
}

// A concurrent burst must not slip past the cap while credential
// checks are in flight: reservations are counted atomically, upfront.
func TestAttemptLimiterConcurrentBurst(t *testing.T) {
	limiter := newAttemptLimiter(time.Minute)
	const cap, burst = 5, 50
	var wg sync.WaitGroup
	results := make(chan error, burst)
	for range burst {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results <- limiter.reserve([]limitKey{{key: "k", limit: cap}})
		}()
	}
	wg.Wait()
	close(results)
	allowed := 0
	for err := range results {
		if err == nil {
			allowed++
		} else {
			var rateErr *RateLimitError
			require.True(t, errors.As(err, &rateErr))
		}
	}
	require.Equal(t, cap, allowed)
}

// Spraying distinct keys cannot grow the map without bound: expired
// entries are pruned once it gets large.
func TestAttemptLimiterPrunesExpired(t *testing.T) {
	limiter := newAttemptLimiter(time.Minute)
	now := time.Now()
	limiter.now = func() time.Time { return now }
	for i := range 5000 {
		require.NoError(t, limiter.reserve([]limitKey{
			{key: fmt.Sprintf("spray-%d", i), limit: 1},
		}))
	}
	now = now.Add(2 * time.Minute)
	require.NoError(t, limiter.reserve([]limitKey{{key: "fresh", limit: 1}}))
	require.Less(t, len(limiter.entries), 100)
}
