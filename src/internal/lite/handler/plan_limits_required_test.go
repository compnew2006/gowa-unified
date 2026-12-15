package handler_test

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

// Instinct batches 1-4 item 9: an absent numeric plan limit was
// treated as 0 = unlimited, while the UI rejects empty limits. The
// API must reject absent limit fields on create AND update;
// explicit 0 stays unlimited (soft-limit decision).
func TestPlanLimitsRequiredExplicit(t *testing.T) {
	app := testApp(openTestStore(t))
	token := setupSuperAdmin(t, app, "setup-pass")

	full := map[string]any{
		"name": "Pro", "max_devices": 5, "max_users": 10,
		"storage_quota_bytes": 0, "disk_quota_bytes": 0, "duration_days": 30,
	}
	status, created := doJSONAs(t, app, "POST", "/api/admin/plans", full, token)
	require.Equal(t, http.StatusCreated, status, "explicit zeros accepted: %v", created)
	planID, _ := created["id"].(string)
	require.NotEmpty(t, planID)

	for _, field := range []string{"max_devices", "max_users", "storage_quota_bytes", "disk_quota_bytes", "duration_days"} {
		body := map[string]any{}
		for k, v := range full {
			if k != field {
				body[k] = v
			}
		}
		body["name"] = "Missing " + field
		status, resp := doJSONAs(t, app, "POST", "/api/admin/plans", body, token)
		require.Equal(t, http.StatusBadRequest, status, "create missing %s: %v", field, resp)
		status, resp = doJSONAs(t, app, "PUT", "/api/admin/plans/"+planID, body, token)
		require.Equal(t, http.StatusBadRequest, status, "update missing %s: %v", field, resp)
	}

	// Explicit null = absent (Instinct #208 caveat): rejected,
	// and a rejected update leaves the plan unchanged (asserted,
	// not just code order).
	nullBody := map[string]any{
		"name": "Pro", "max_devices": nil, "max_users": 10,
		"storage_quota_bytes": 0, "disk_quota_bytes": 0, "duration_days": 30,
	}
	status, resp := doJSONAs(t, app, "POST", "/api/admin/plans", nullBody, token)
	require.Equal(t, http.StatusBadRequest, status, "create null limit: %v", resp)
	status, resp = doJSONAs(t, app, "PUT", "/api/admin/plans/"+planID, nullBody, token)
	require.Equal(t, http.StatusBadRequest, status, "update null limit: %v", resp)
	status, got := doJSONAs(t, app, "GET", "/api/admin/plans/"+planID, nil, token)
	require.Equal(t, http.StatusOK, status, "get plan: %v", got)
	require.Equal(t, float64(5), got["max_devices"], "rejected update unchanged")
	require.Equal(t, float64(30), got["duration_days"], "rejected update unchanged")

	// Explicit all-zero (unlimited) update still works.
	status, updated := doJSONAs(t, app, "PUT", "/api/admin/plans/"+planID, map[string]any{
		"name": "Pro", "max_devices": 0, "max_users": 0,
		"storage_quota_bytes": 0, "disk_quota_bytes": 0, "duration_days": 0,
	}, token)
	require.Equal(t, http.StatusOK, status, "explicit unlimited: %v", updated)
}
