package handler_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// Restricted-Blast HTTP tests over the send-routes mount (Blast
// routes register from RegisterSendRoutes). Campaigns are scheduled
// in the future so the lazily started engine cannot race the
// assertions; engine behavior itself is covered in service tests.

const blastTestCSV = "phone,opt_in_source,opt_in_at,name\n" +
	"3333333333,signup-form,2026-01-01,Alice\n" +
	"966500000002,signup-form,2026-01-01,Sara\n"

func enableBlastForTenant(t *testing.T, st *store.Store, tenantID string) {
	t.Helper()
	ctx := context.Background()
	tenant, err := st.GetTenant(ctx, tenantID)
	require.NoError(t, err)
	plans := service.NewPlanService(st)
	plan, err := plans.GetPlan(ctx, tenant.PlanID)
	require.NoError(t, err)
	plan.BlastEnabled = true
	plan.BlastDailyCapPerDevice = 100
	plan.BlastDailyCapTenant = 300
	plan.BlastMaxRecipientsPerCampaign = 200
	_, err = plans.UpdatePlan(ctx, plan.ID, plan)
	require.NoError(t, err)
}

func blastCampaignBody(key string) map[string]any {
	return map[string]any{
		"name": "Promo", "device_id": hInboxDevA,
		"message_template": "Hi {{name}}", "csv_text": blastTestCSV,
		"scheduled_at":    time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
		"idempotency_key": key,
	}
}

func TestBlastHTTPFlow(t *testing.T) {
	st, _, _, _, app, tokenA, tokenB := seedSendEnv(t)
	tenantA := tenantIDForToken(t, app, tokenA)

	// Unauthenticated: 401. Agent (no blast keys): 403.
	status, _, _ := doReq(t, app, "GET", "/api/blast/status", nil, "")
	require.Equal(t, http.StatusUnauthorized, status)
	agentToken := mustAgentTokenForSend(t, st, app, tokenA)
	status, body, _ := doReq(t, app, "GET", "/api/blast/status", nil, agentToken)
	require.Equal(t, http.StatusForbidden, status, "body: %v", body)

	// Status: feature gate LOCKED by default (separate activation
	// lock, not merely default-off) + exact public contract names.
	status, body, _ = doReq(t, app, "GET", "/api/blast/status", nil, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	results, _ := body["results"].(map[string]any)
	require.Equal(t, false, results["enabled"])
	require.Equal(t, true, results["gate_locked"])
	require.Equal(t, float64(30), results["min_interval_seconds"])
	require.Equal(t, float64(3600), results["max_interval_seconds"])
	caps, _ := results["caps"].(map[string]any)
	require.Contains(t, caps, "daily_per_device")
	require.Contains(t, caps, "daily_tenant")
	require.Contains(t, caps, "max_recipients_per_campaign")
	require.NotContains(t, caps, "daily_cap_per_device")
	require.NotContains(t, caps, "daily_cap_tenant")
	usage, _ := results["usage_today"].(map[string]any)
	require.Contains(t, usage, "tenant")
	require.Contains(t, usage, "per_device")

	// Create while gate locked: 403 BLAST_GATE_LOCKED. Enabling a
	// plan while locked is refused too.
	status, body, _ = doReq(t, app, "POST", "/api/blast/campaigns", blastCampaignBody("hk1"), tokenA)
	require.Equal(t, http.StatusForbidden, status, "body: %v", body)
	require.Equal(t, "BLAST_GATE_LOCKED", body["code"])
	plans := service.NewPlanService(st)
	tenantRow, err := st.GetTenant(context.Background(), tenantA)
	require.NoError(t, err)
	planRow, err := plans.GetPlan(context.Background(), tenantRow.PlanID)
	require.NoError(t, err)
	planRow.BlastEnabled = true
	planRow.BlastDailyCapPerDevice, planRow.BlastDailyCapTenant, planRow.BlastMaxRecipientsPerCampaign = 10, 20, 5
	_, err = plans.UpdatePlan(context.Background(), planRow.ID, planRow)
	require.ErrorIs(t, err, service.ErrBlastGateLocked)

	// Open the gate (operations decision, test-only here), then the
	// normal plan-enable path works.
	t.Setenv(service.BlastFeatureGateEnv, "open")
	enableBlastForTenant(t, st, tenantA)
	status, body, _ = doReq(t, app, "GET", "/api/blast/status", nil, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	results, _ = body["results"].(map[string]any)
	require.Equal(t, true, results["enabled"])
	require.Equal(t, false, results["gate_locked"])
	caps, _ = results["caps"].(map[string]any)
	require.Equal(t, float64(100), caps["daily_per_device"])
	require.Equal(t, float64(300), caps["daily_tenant"])
	require.Equal(t, float64(200), caps["max_recipients_per_campaign"])

	// Preview: both rows valid, sample rendered, nothing written.
	status, body, _ = doReq(t, app, "POST", "/api/blast/preview", map[string]any{
		"device_id": hInboxDevA, "message_template": "Hi {{name}}", "csv_text": blastTestCSV,
	}, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	results, _ = body["results"].(map[string]any)
	require.Equal(t, true, results["blast_enabled"])
	require.Equal(t, float64(2), results["valid_count"])
	require.Equal(t, float64(0), results["excluded_count"])

	// Create (scheduled future) + idempotent replay + conflict.
	status, body, _ = doReq(t, app, "POST", "/api/blast/campaigns", blastCampaignBody("hk1"), tokenA)
	require.Equal(t, http.StatusCreated, status, "body: %v", body)
	results, _ = body["results"].(map[string]any)
	campaignID, _ := results["id"].(string)
	require.NotEmpty(t, campaignID)
	require.Equal(t, "running", results["status"])
	counts, _ := results["counts"].(map[string]any)
	require.Equal(t, float64(2), counts["pending"])
	require.Equal(t, float64(2), counts["total"])
	require.Equal(t, float64(0), counts["sent"])
	require.Equal(t, float64(0), counts["failed"])
	require.Equal(t, float64(0), counts["skipped"])
	require.NotContains(t, results, "total_count")
	require.NotContains(t, results, "excluded_count")

	// Replay needs the identical body (same scheduled_at second is
	// not guaranteed), so replay with a fresh key-body pair instead:
	// create hk2 twice with the exact same map.
	replayBody := blastCampaignBody("hk2")
	status, body, _ = doReq(t, app, "POST", "/api/blast/campaigns", replayBody, tokenA)
	require.Equal(t, http.StatusCreated, status, "body: %v", body)
	replayID, _ := body["results"].(map[string]any)["id"].(string)
	status, body, _ = doReq(t, app, "POST", "/api/blast/campaigns", replayBody, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	require.Equal(t, replayID, body["results"].(map[string]any)["id"])
	conflictBody := blastCampaignBody("hk2")
	conflictBody["name"] = "Different"
	status, body, _ = doReq(t, app, "POST", "/api/blast/campaigns", conflictBody, tokenA)
	require.Equal(t, http.StatusConflict, status, "body: %v", body)
	require.Equal(t, "IDEMPOTENCY_KEY_CONFLICT", body["code"])

	// Cross-tenant: campaign detail + transitions are 404.
	status, _, _ = doReq(t, app, "GET", "/api/blast/campaigns/"+campaignID, nil, tokenB)
	require.Equal(t, http.StatusNotFound, status)
	status, _, _ = doReq(t, app, "POST", "/api/blast/campaigns/"+campaignID+"/pause", nil, tokenB)
	require.Equal(t, http.StatusNotFound, status)
	// Tenant B's own status stays closed (its plan has no Blast).
	status, body, _ = doReq(t, app, "GET", "/api/blast/status", nil, tokenB)
	require.Equal(t, http.StatusOK, status)
	require.Equal(t, false, body["results"].(map[string]any)["enabled"])

	// Pause → resume → cancel (2 recipients: the engine cannot
	// complete the campaign inside one tick, so cancel stays legal
	// even if a send lands between resume and cancel).
	status, body, _ = doReq(t, app, "POST", "/api/blast/campaigns/"+campaignID+"/pause", nil, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	require.Equal(t, "paused", body["results"].(map[string]any)["status"])
	status, body, _ = doReq(t, app, "POST", "/api/blast/campaigns/"+campaignID+"/pause", nil, tokenA)
	require.Equal(t, http.StatusConflict, status, "body: %v", body)
	require.Equal(t, "BLAST_INVALID_TRANSITION", body["code"])
	status, body, _ = doReq(t, app, "POST", "/api/blast/campaigns/"+campaignID+"/resume", nil, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	require.Equal(t, "running", body["results"].(map[string]any)["status"])
	status, body, _ = doReq(t, app, "POST", "/api/blast/campaigns/"+campaignID+"/cancel", nil, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	require.Equal(t, "cancelled", body["results"].(map[string]any)["status"])

	// List + detail with recipients.
	status, body, _ = doReq(t, app, "GET", "/api/blast/campaigns?limit=1&offset=0", nil, tokenA)
	require.Equal(t, http.StatusOK, status)
	require.Len(t, body["results"].([]any), 1)
	require.Equal(t, float64(2), body["total"], "explicit pagination total, no silent cap")
	status, body, _ = doReq(t, app, "GET", "/api/blast/campaigns?limit=1&offset=1", nil, tokenA)
	require.Equal(t, http.StatusOK, status)
	require.Len(t, body["results"].([]any), 1)
	require.Equal(t, float64(2), body["total"])
	status, body, _ = doReq(t, app, "GET", "/api/blast/campaigns/"+campaignID, nil, tokenA)
	require.Equal(t, http.StatusOK, status)
	require.Equal(t, float64(2), body["results"].(map[string]any)["recipients_total"])

	// Opt-outs CRUD + cross-tenant 404 on delete.
	status, body, _ = doReq(t, app, "POST", "/api/blast/opt-outs",
		map[string]any{"phone": "+966500000099", "reason": "asked"}, tokenA)
	require.Equal(t, http.StatusCreated, status, "body: %v", body)
	status, _, _ = doReq(t, app, "DELETE", "/api/blast/opt-outs/966500000099", nil, tokenB)
	require.Equal(t, http.StatusNotFound, status)
	status, body, _ = doReq(t, app, "GET", "/api/blast/opt-outs", nil, tokenA)
	require.Equal(t, http.StatusOK, status)
	require.Equal(t, float64(1), body["total"])
	// Removal without a NEWER opt-in attestation is refused (409):
	// an opt-out cannot be silently lifted.
	status, body, _ = doReq(t, app, "DELETE", "/api/blast/opt-outs/966500000099", nil, tokenA)
	require.Equal(t, http.StatusConflict, status, "body: %v", body)
	require.Equal(t, "BLAST_OPT_OUT_REMOVAL_REFUSED", body["code"])

	// Opt-ins audit list carries the CSV evidence.
	status, body, _ = doReq(t, app, "GET", "/api/blast/opt-ins", nil, tokenA)
	require.Equal(t, http.StatusOK, status)
	require.Equal(t, float64(2), body["total"])
}

func TestBlastAdminPlanFields(t *testing.T) {
	t.Setenv(service.BlastFeatureGateEnv, "open")
	st := openTestStore(t)
	app := testApp(st)
	token := setupSuperAdmin(t, app, "passcode123")
	base := map[string]any{
		"max_devices": 0, "max_users": 0, "storage_quota_bytes": 0,
		"disk_quota_bytes": 0, "duration_days": 0,
	}
	withBlast := func(name string, blast map[string]any) map[string]any {
		out := map[string]any{"name": name}
		for k, v := range base {
			out[k] = v
		}
		for k, v := range blast {
			out[k] = v
		}
		return out
	}

	// Absent blast fields: closed plan.
	status, body := doJSONAs(t, app, "POST", "/api/admin/plans", withBlast("Closed", nil), token)
	require.Equal(t, http.StatusCreated, status, "body: %v", body)
	require.Equal(t, false, body["blast_enabled"])
	require.Equal(t, float64(0), body["blast_daily_cap_per_device"])

	// Enabled with a zero cap: 400. Over hard ceiling: 400.
	status, _ = doJSONAs(t, app, "POST", "/api/admin/plans", withBlast("BadZero", map[string]any{
		"blast_enabled": true, "blast_daily_cap_per_device": 10, "blast_daily_cap_tenant": 20,
	}), token)
	require.Equal(t, http.StatusBadRequest, status)
	status, _ = doJSONAs(t, app, "POST", "/api/admin/plans", withBlast("BadCeiling", map[string]any{
		"blast_enabled": true, "blast_daily_cap_per_device": 501,
		"blast_daily_cap_tenant": 2000, "blast_max_recipients_per_campaign": 500,
	}), token)
	require.Equal(t, http.StatusBadRequest, status)

	// Valid enabled plan round-trips; a PUT without blast fields
	// preserves them (older admin clients cannot close Blast).
	status, body = doJSONAs(t, app, "POST", "/api/admin/plans", withBlast("Open", map[string]any{
		"blast_enabled": true, "blast_daily_cap_per_device": 100,
		"blast_daily_cap_tenant": 300, "blast_max_recipients_per_campaign": 200,
	}), token)
	require.Equal(t, http.StatusCreated, status, "body: %v", body)
	require.Equal(t, true, body["blast_enabled"])
	require.Equal(t, float64(300), body["blast_daily_cap_tenant"])
	planID, _ := body["id"].(string)
	status, body = doJSONAs(t, app, "PUT", "/api/admin/plans/"+planID, withBlast("Open", nil), token)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	require.Equal(t, true, body["blast_enabled"])
	require.Equal(t, float64(100), body["blast_daily_cap_per_device"])
}
