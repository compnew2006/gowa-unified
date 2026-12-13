package service

// Landing PR2 signup abuse caps (spec D-L6). Internal package so
// tests can shrink the caps — at production caps (5/IP/hour,
// 60/global/hour) each attempt is a DefaultCost bcrypt hash. The
// handler tests cover the real per-IP cap over HTTP.

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

func openPublicService(t *testing.T) (*PublicService, *store.Store) {
	t.Helper()
	st, err := store.OpenLiteDB(filepath.Join(t.TempDir(), "gowa-lite.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = st.Close() })
	require.NoError(t, st.UpdateTrialSettings(context.Background(), &store.TrialSettings{
		Enabled: true, DurationDays: 14, MaxDevices: 1, MaxUsers: 3,
	}))
	return NewPublicService(st), st
}

func signupInput(username string) SignupInput {
	return SignupInput{
		TenantName: "Co " + username, Username: username,
		Password: "password123",
	}
}

func TestSignupRateLimitPerIPAndGlobal(t *testing.T) {
	ctx := context.Background()

	// Per-IP: cap 2 — a third signup from the same IP is limited,
	// another IP still works (global cap not reached).
	svc, _ := openPublicService(t)
	svc.signupIPLimit = 2
	svc.signupGlobalLimit = 100
	_, err := svc.Signup(ctx, signupInput("ip-one"), "203.0.113.1")
	require.NoError(t, err)
	_, err = svc.Signup(ctx, signupInput("ip-two"), "203.0.113.1")
	require.NoError(t, err)
	_, err = svc.Signup(ctx, signupInput("ip-three"), "203.0.113.1")
	var rateErr *RateLimitError
	require.ErrorAs(t, err, &rateErr)
	require.Positive(t, rateErr.RetryAfter)
	_, err = svc.Signup(ctx, signupInput("ip-three"), "203.0.113.2")
	require.NoError(t, err, "a different IP is not limited by the first IP's cap")

	// Global: cap 2 across IPs — IP rotation does not help.
	svc2, _ := openPublicService(t)
	svc2.signupIPLimit = 100
	svc2.signupGlobalLimit = 2
	_, err = svc2.Signup(ctx, signupInput("g-one"), "203.0.113.1")
	require.NoError(t, err)
	_, err = svc2.Signup(ctx, signupInput("g-two"), "203.0.113.2")
	require.NoError(t, err)
	_, err = svc2.Signup(ctx, signupInput("g-three"), "203.0.113.3")
	require.ErrorAs(t, err, &rateErr)
}

func TestSignupDisabledAndValidationDoNotBurnRateBudget(t *testing.T) {
	ctx := context.Background()
	svc, st := openPublicService(t)
	svc.signupIPLimit = 1
	svc.signupGlobalLimit = 1

	// Validation failures and trial-disabled refusals happen before
	// the limiter, so they never consume the single allowed attempt.
	bad := signupInput("budget-one")
	bad.Password = "short"
	_, err := svc.Signup(ctx, bad, "203.0.113.9")
	var valErr *ValidationError
	require.ErrorAs(t, err, &valErr)

	require.NoError(t, st.UpdateTrialSettings(ctx, &store.TrialSettings{
		Enabled: false, DurationDays: 14, MaxDevices: 1, MaxUsers: 3,
	}))
	_, err = svc.Signup(ctx, signupInput("budget-one"), "203.0.113.9")
	require.ErrorIs(t, err, ErrTrialDisabled)
	require.True(t, errors.Is(err, store.ErrTrialDisabled),
		"service and store trial-disabled sentinels are the same error")

	require.NoError(t, st.UpdateTrialSettings(ctx, &store.TrialSettings{
		Enabled: true, DurationDays: 14, MaxDevices: 1, MaxUsers: 3,
	}))
	res, err := svc.Signup(ctx, signupInput("budget-one"), "203.0.113.9")
	require.NoError(t, err, "the one allowed attempt survived the refused ones")
	require.Equal(t, "admin", res.Admin.Role)
	require.NotNil(t, res.Admin.TenantID)
	require.NotEmpty(t, res.Token)
}
