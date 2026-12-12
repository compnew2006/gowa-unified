package handler_test

// Audit L-06 over HTTP: 429 + RATE_LIMITED + Retry-After once the
// attempt cap is hit, in the usual {code, message} envelope. These
// run at the production caps (10 login / 5 setup); the finer
// semantics (unknown user, reset, refund, window) are covered at
// service level with shrunken caps.

import (
	"net/http"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"
)

func requireRateLimitedHTTP(t *testing.T, status int, body map[string]any, header http.Header) {
	t.Helper()
	require.Equal(t, http.StatusTooManyRequests, status, "body: %v", body)
	require.Equal(t, "RATE_LIMITED", body["code"])
	retryAfter, err := strconv.Atoi(header.Get("Retry-After"))
	require.NoError(t, err, "Retry-After header: %q", header.Get("Retry-After"))
	require.Positive(t, retryAfter)
	require.LessOrEqual(t, retryAfter, 15*60)
}

func TestLoginRateLimitedHTTP(t *testing.T) {
	st := openTestStore(t)
	app := testAuthApp(st)
	mustTenantAdminHTTP(t, st, "Limit Co", "limit-admin", nil)

	for range 10 {
		status, body, _ := doReq(t, app, "POST", "/api/auth/login",
			map[string]any{"username": "limit-admin", "password": "wrong-password"}, "")
		require.Equal(t, http.StatusUnauthorized, status, "body: %v", body)
		require.Equal(t, "INVALID_CREDENTIALS", body["code"])
	}
	// 11th attempt: limited, even with the correct password.
	status, body, header := doReq(t, app, "POST", "/api/auth/login",
		map[string]any{"username": "limit-admin", "password": "password123"}, "")
	requireRateLimitedHTTP(t, status, body, header)
}

func TestSetupRateLimitedHTTP(t *testing.T) {
	st := openTestStore(t)
	app := testAuthApp(st)
	t.Setenv("ADMIN_PASSCODE", "bootstrap-passcode")

	for range 5 {
		status, body, _ := doReq(t, app, "POST", "/api/auth/setup", map[string]any{
			"passcode": "wrong-passcode", "username": "root",
			"password": "password123", "display_name": "Root",
		}, "")
		require.Equal(t, http.StatusForbidden, status, "body: %v", body)
		require.Equal(t, "INVALID_PASSCODE", body["code"])
	}
	// 6th attempt: limited, even with the correct passcode.
	status, body, header := doReq(t, app, "POST", "/api/auth/setup", map[string]any{
		"passcode": "bootstrap-passcode", "username": "root",
		"password": "password123", "display_name": "Root",
	}, "")
	requireRateLimitedHTTP(t, status, body, header)
}
