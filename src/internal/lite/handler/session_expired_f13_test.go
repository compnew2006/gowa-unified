package handler_test

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

// F-13: /auth/status distinguishes "no session" (marketing landing
// is fine) from "session supplied but no longer valid" (UI must go
// to login with the expired reason, not marketing).
func TestAuthStatusSessionExpiredF13(t *testing.T) {
	st := openTestStore(t)
	app := testAuthApp(st)
	t.Setenv("ADMIN_PASSCODE", "bootstrap-passcode")
	setupSuperAdmin(t, app, "bootstrap-passcode")

	statusWith := func(token string) map[string]any {
		t.Helper()
		status, body, _ := doReq(t, app, "GET", "/api/auth/status", nil, token)
		require.Equal(t, http.StatusOK, status, "status body: %v", body)
		results, _ := body["results"].(map[string]any)
		require.NotNil(t, results)
		return results
	}

	// No token: plain unauthenticated, no expired reason.
	results := statusWith("")
	require.Equal(t, false, results["authenticated"])
	require.Equal(t, false, results["session_expired"])

	// Unknown/revoked/expired token: session_expired, still 200.
	results = statusWith("deadbeef-not-a-session")
	require.Equal(t, false, results["authenticated"])
	require.Equal(t, true, results["session_expired"])
	require.Equal(t, false, results["tenant_expired"])
}
