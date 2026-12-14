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
			_, err := limiter.reserve([]limitKey{{key: "k", limit: cap}})
			results <- err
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
		_, err := limiter.reserve([]limitKey{
			{key: fmt.Sprintf("spray-%d", i), limit: 1},
		})
		require.NoError(t, err)
	}
	now = now.Add(2 * time.Minute)
	_, err := limiter.reserve([]limitKey{{key: "fresh", limit: 1}})
	require.NoError(t, err)
	require.Less(t, len(limiter.entries), 100)
}

// Settlement is scoped to the reservation's window (L-06 review): if
// the window rolls while the credential check runs, clearing or
// refunding must not wipe the new window's failures or grant extra
// attempts there. Same-window settlement still clears/refunds.
func TestAttemptLimiterSettlementScopedToWindow(t *testing.T) {
	newLimiter := func() (*attemptLimiter, *time.Time) {
		limiter := newAttemptLimiter(time.Minute)
		now := time.Now()
		limiter.now = func() time.Time { return now }
		return limiter, &now
	}
	reserve := func(t *testing.T, l *attemptLimiter, keys ...limitKey) attemptReservation {
		t.Helper()
		res, err := l.reserve(keys)
		require.NoError(t, err)
		return res
	}
	// fillToCap asserts exactly want more attempts fit before the cap.
	fillToCap := func(t *testing.T, l *attemptLimiter, want int, keys ...limitKey) {
		t.Helper()
		for range want {
			reserve(t, l, keys...)
		}
		_, err := l.reserve(keys)
		requireRateLimited(t, err)
	}

	t.Run("username reset after rollover leaves new window", func(t *testing.T) {
		limiter, now := newLimiter()
		user := []limitKey{{key: loginUserKey("limit-user"), limit: 3}}
		stale := reserve(t, limiter, user...) // window A, check in flight
		*now = now.Add(2 * time.Minute)       // window rolls mid-check
		reserve(t, limiter, user...)          // window B failures
		reserve(t, limiter, user...)
		limiter.reset(stale, user[0].key) // success settles A only
		fillToCap(t, limiter, 1, user...)
	})

	t.Run("IP refund after rollover leaves new window", func(t *testing.T) {
		limiter, now := newLimiter()
		ip := []limitKey{{key: loginIPKey("192.0.2.7"), limit: 3}}
		stale := reserve(t, limiter, ip...)
		*now = now.Add(2 * time.Minute)
		reserve(t, limiter, ip...)
		reserve(t, limiter, ip...)
		limiter.refund(stale, ip[0].key)
		fillToCap(t, limiter, 1, ip...)
	})

	t.Run("setup refund after rollover leaves new window", func(t *testing.T) {
		limiter, now := newLimiter()
		keys := []limitKey{
			{key: setupGlobalKey, limit: 3},
			{key: setupIPKey("192.0.2.8"), limit: 3},
		}
		stale := reserve(t, limiter, keys...)
		*now = now.Add(2 * time.Minute)
		reserve(t, limiter, keys...)
		reserve(t, limiter, keys...)
		for _, k := range keys {
			limiter.refund(stale, k.key)
		}
		fillToCap(t, limiter, 1, keys...)
	})

	t.Run("same-window settlement still clears and refunds", func(t *testing.T) {
		limiter, _ := newLimiter()
		user := limitKey{key: loginUserKey("limit-user"), limit: 3}
		ip := limitKey{key: loginIPKey("192.0.2.9"), limit: 3}
		reserve(t, limiter, user, ip) // two failures
		reserve(t, limiter, user, ip)
		res := reserve(t, limiter, user, ip) // the successful attempt
		limiter.reset(res, user.key)
		limiter.refund(res, ip.key)
		fillToCap(t, limiter, 3, user) // username counter cleared
		fillToCap(t, limiter, 1, ip)   // IP kept its 2 failures
	})

	// A concurrent success resets the key and a failure recreates it
	// at the same clock instant; the first attempt's late settlement
	// must not wipe that failure (window identity is an epoch, not
	// the start timestamp).
	t.Run("stale reset after same-instant recreate", func(t *testing.T) {
		limiter, _ := newLimiter()
		user := []limitKey{{key: loginUserKey("limit-user"), limit: 3}}
		stale := reserve(t, limiter, user...)
		other := reserve(t, limiter, user...)
		limiter.reset(other, user[0].key)
		reserve(t, limiter, user...) // failure in the recreated entry
		limiter.reset(stale, user[0].key)
		fillToCap(t, limiter, 2, user...)
	})
}

// The O(n) prune scan under the mutex runs at most once a minute,
// even when the map stays large with expired entries.
func TestAttemptLimiterPruneThrottled(t *testing.T) {
	limiter := newAttemptLimiter(10 * time.Second)
	now := time.Now()
	limiter.now = func() time.Time { return now }
	for i := range 5000 {
		_, err := limiter.reserve([]limitKey{
			{key: fmt.Sprintf("spray-%d", i), limit: 1},
		})
		require.NoError(t, err)
	}
	// All spray entries expired, but the last prune was <1m ago.
	now = now.Add(11 * time.Second)
	_, err := limiter.reserve([]limitKey{{key: "fresh", limit: 1}})
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(limiter.entries), 4096)
	// A minute after the last prune, the scan runs again.
	now = now.Add(time.Minute)
	_, err = limiter.reserve([]limitKey{{key: "fresh-2", limit: 1}})
	require.NoError(t, err)
	require.Less(t, len(limiter.entries), 100)
}

// F-16: the limiter map has a hard cap — spraying distinct keys in
// one window cannot grow it without bound; existing keys keep
// counting and expired entries free space again.
func TestAttemptLimiterHardCap(t *testing.T) {
	limiter := newAttemptLimiter(time.Minute)
	limiter.maxEntries = 4
	now := time.Now()
	limiter.now = func() time.Time { return now }
	for i := range 4 {
		_, err := limiter.reserve([]limitKey{{key: fmt.Sprintf("k-%d", i), limit: 10}})
		require.NoError(t, err)
	}
	_, err := limiter.reserve([]limitKey{{key: "one-too-many", limit: 10}})
	var rateErr *RateLimitError
	require.ErrorAs(t, err, &rateErr)
	// An existing key still reserves.
	_, err = limiter.reserve([]limitKey{{key: "k-0", limit: 10}})
	require.NoError(t, err)
	// After the window rolls, expired entries are force-pruned and
	// new keys fit again.
	now = now.Add(2 * time.Minute)
	_, err = limiter.reserve([]limitKey{{key: "fresh", limit: 10}})
	require.NoError(t, err)
}

// F-16: outstanding WS tickets are capped per session.
func TestWsTicketCapPerSession(t *testing.T) {
	auth, _ := openRateLimitService(t)
	ctx := context.Background()
	token, su, err := auth.Login(ctx, "limit-user", "password123", "")
	require.NoError(t, err)
	for range maxWsTicketsPerSession {
		_, err := auth.IssueWsTicket(ctx, su.User.ID, token)
		require.NoError(t, err)
	}
	_, err = auth.IssueWsTicket(ctx, su.User.ID, token)
	var rateErr *RateLimitError
	require.ErrorAs(t, err, &rateErr)
}

// F-16: pagination offset clamps instead of defeating collection caps.
func TestClampOffset(t *testing.T) {
	require.Equal(t, 0, clampOffset(-5))
	require.Equal(t, 10, clampOffset(10))
	require.Equal(t, maxListOffset, clampOffset(1_000_000_000))
}
