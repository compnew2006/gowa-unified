package handler_test

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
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
	tenantB := tenantIDForToken(t, app, tokenB)
	superToken := setupSuperAdmin(t, app, "blast-super-passcode")
	admin := "/api/admin/blast"
	qA := "?tenant_id=" + tenantA
	// previewToken previews a draft and returns the server proof
	// token creation requires (round 3).
	previewToken := func(csvText, scheduledAt string) string {
		t.Helper()
		status, body, _ := doReq(t, app, "POST", admin+"/preview"+qA, map[string]any{
			"device_id": hInboxDevA, "connection_id": "",
			"message_template": "Hi {{name}}", "csv_text": csvText,
			"scheduled_at": scheduledAt,
		}, superToken)
		require.Equal(t, http.StatusOK, status, "preview body: %v", body)
		results, _ := body["results"].(map[string]any)
		token, _ := results["preview_token"].(string)
		require.NotEmpty(t, token)
		require.NotEmpty(t, results["draft_hash"])
		require.NotEmpty(t, results["preview_expires_at"])
		return token
	}

	// Unauthenticated: 401. Tenant admin + agent: 403 on BOTH the
	// admin surface (gate) and the tenant surface (refusal).
	// Super-admin on the tenant surface: 403 (gate).
	status, _, _ := doReq(t, app, "GET", admin+"/status"+qA, nil, "")
	require.Equal(t, http.StatusUnauthorized, status)
	agentToken := mustAgentTokenForSend(t, st, app, tokenA)
	for _, token := range []string{tokenA, tokenB, agentToken} {
		status, body, _ := doReq(t, app, "GET", admin+"/status"+qA, nil, token)
		require.Equal(t, http.StatusForbidden, status, "tenant caller on admin blast: %v", body)
		status, body, _ = doReq(t, app, "GET", "/api/blast/status", nil, token)
		require.Equal(t, http.StatusForbidden, status, "tenant surface refuses: %v", body)
		require.Equal(t, "BLAST_SUPER_ADMIN_ONLY", body["code"])
		status, _, _ = doReq(t, app, "POST", "/api/blast/campaigns", blastCampaignBody("hk-tenant"), token)
		require.Equal(t, http.StatusForbidden, status)
	}
	status, _, _ = doReq(t, app, "GET", "/api/blast/status", nil, superToken)
	require.Equal(t, http.StatusForbidden, status, "super-admin uses /api/admin/blast, not the tenant surface")

	// Missing tenant_id: 400. Unknown tenant_id: 404.
	status, body, _ := doReq(t, app, "GET", admin+"/status", nil, superToken)
	require.Equal(t, http.StatusBadRequest, status, "body: %v", body)
	status, _, _ = doReq(t, app, "GET", admin+"/status?tenant_id=nope", nil, superToken)
	require.Equal(t, http.StatusNotFound, status)

	// Status: feature gate LOCKED by default (separate activation
	// lock, not merely default-off) + exact public contract names.
	status, body, _ = doReq(t, app, "GET", admin+"/status"+qA, nil, superToken)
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

	// Devices picker: {results:{devices:[{id,...}]}} scoped to the
	// explicit tenant; tenant callers refused.
	status, body, _ = doReq(t, app, "GET", admin+"/devices"+qA, nil, superToken)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	devices, _ := body["results"].(map[string]any)["devices"].([]any)
	require.NotEmpty(t, devices)
	found := false
	for _, d := range devices {
		row := d.(map[string]any)
		if row["id"] == hInboxDevA {
			found = true
			// Sender pair (round 3): device_id + connection_id.
			require.Equal(t, hInboxDevA, row["device_id"])
			require.Equal(t, "", row["connection_id"], "embedded pair")
		}
	}
	require.True(t, found, "tenant A device in picker: %v", devices)
	status, _, _ = doReq(t, app, "GET", admin+"/devices"+qA, nil, tokenA)
	require.Equal(t, http.StatusForbidden, status)
	status, _, _ = doReq(t, app, "GET", admin+"/devices", nil, superToken)
	require.Equal(t, http.StatusBadRequest, status, "devices without tenant_id")

	// Create while gate locked: 403 BLAST_GATE_LOCKED. Enabling a
	// plan while locked is refused too.
	createBody := blastCampaignBody("hk1")
	createBody["tenant_id"] = tenantA
	createBody["preview_token"] = previewToken(blastTestCSV, createBody["scheduled_at"].(string))
	status, body, _ = doReq(t, app, "POST", admin+"/campaigns", createBody, superToken)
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
	status, body, _ = doReq(t, app, "GET", admin+"/status"+qA, nil, superToken)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	results, _ = body["results"].(map[string]any)
	require.Equal(t, true, results["enabled"])
	require.Equal(t, false, results["gate_locked"])
	caps, _ = results["caps"].(map[string]any)
	require.Equal(t, float64(100), caps["daily_per_device"])
	require.Equal(t, float64(300), caps["daily_tenant"])
	require.Equal(t, float64(200), caps["max_recipients_per_campaign"])
	// Tenant B's own status stays closed (its plan has no Blast).
	status, body, _ = doReq(t, app, "GET", admin+"/status?tenant_id="+tenantB, nil, superToken)
	require.Equal(t, http.StatusOK, status)
	require.Equal(t, false, body["results"].(map[string]any)["enabled"])

	// Preview: both rows valid, sample rendered, proof issued.
	status, body, _ = doReq(t, app, "POST", admin+"/preview"+qA, map[string]any{
		"device_id":        hInboxDevA,
		"message_template": "Hi {{name}}", "csv_text": blastTestCSV,
	}, superToken)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	results, _ = body["results"].(map[string]any)
	require.Equal(t, true, results["blast_enabled"])
	require.Equal(t, float64(2), results["valid_count"])
	require.Equal(t, float64(0), results["excluded_count"])
	require.Equal(t, float64(60), results["interval_seconds"], "normalized default interval bound in proof")

	// Create (scheduled future) + idempotent replay + conflict.
	// CSV carries one invalid row too: counts identity must hold
	// (total = pending+sent+failed+skipped, skipped includes the
	// creation-time exclusion with no recipient row).
	createBody = blastCampaignBody("hk1")
	createBody["tenant_id"] = tenantA
	createBody["csv_text"] = blastTestCSV + "bad,signup-form,2026-01-01,Bad\n"
	// Draft modified after the earlier preview without a fresh
	// proof: 409 PREVIEW_STALE.
	status, body, _ = doReq(t, app, "POST", admin+"/campaigns", createBody, superToken)
	require.Equal(t, http.StatusConflict, status, "body: %v", body)
	require.Equal(t, "PREVIEW_STALE", body["code"])
	createBody["preview_token"] = previewToken(createBody["csv_text"].(string), createBody["scheduled_at"].(string))
	status, body, _ = doReq(t, app, "POST", admin+"/campaigns", createBody, superToken)
	require.Equal(t, http.StatusCreated, status, "body: %v", body)
	results, _ = body["results"].(map[string]any)
	campaignID, _ := results["id"].(string)
	require.NotEmpty(t, campaignID)
	require.Equal(t, "running", results["status"])
	counts, _ := results["counts"].(map[string]any)
	require.Equal(t, float64(3), counts["total"])
	require.Equal(t, float64(2), counts["pending"])
	require.Equal(t, float64(0), counts["sent"])
	require.Equal(t, float64(0), counts["failed"])
	require.Equal(t, float64(1), counts["skipped"], "skipped includes invalid_phone exclusion")
	require.Equal(t, counts["total"],
		counts["pending"].(float64)+counts["sent"].(float64)+counts["failed"].(float64)+counts["skipped"].(float64))
	require.NotContains(t, results, "total_count")
	require.NotContains(t, results, "excluded_count")

	replayBody := blastCampaignBody("hk2")
	replayBody["tenant_id"] = tenantA
	replayBody["preview_token"] = previewToken(blastTestCSV, replayBody["scheduled_at"].(string))
	status, body, _ = doReq(t, app, "POST", admin+"/campaigns", replayBody, superToken)
	require.Equal(t, http.StatusCreated, status, "body: %v", body)
	replayID, _ := body["results"].(map[string]any)["id"].(string)
	status, body, _ = doReq(t, app, "POST", admin+"/campaigns", replayBody, superToken)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	require.Equal(t, replayID, body["results"].(map[string]any)["id"])
	conflictBody := blastCampaignBody("hk2")
	conflictBody["tenant_id"] = tenantA
	conflictBody["name"] = "Different"
	conflictBody["preview_token"] = previewToken(blastTestCSV, conflictBody["scheduled_at"].(string))
	status, body, _ = doReq(t, app, "POST", admin+"/campaigns", conflictBody, superToken)
	require.Equal(t, http.StatusConflict, status, "body: %v", body)
	require.Equal(t, "IDEMPOTENCY_KEY_CONFLICT", body["code"])

	// Cross-tenant: campaign detail + transitions under tenant B
	// are 404 (explicit tenant scoping).
	status, _, _ = doReq(t, app, "GET", admin+"/campaigns/"+campaignID+"?tenant_id="+tenantB, nil, superToken)
	require.Equal(t, http.StatusNotFound, status)
	status, _, _ = doReq(t, app, "POST", admin+"/campaigns/"+campaignID+"/pause?tenant_id="+tenantB, nil, superToken)
	require.Equal(t, http.StatusNotFound, status)

	// Pause → resume → cancel.
	status, body, _ = doReq(t, app, "POST", admin+"/campaigns/"+campaignID+"/pause"+qA, nil, superToken)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	require.Equal(t, "paused", body["results"].(map[string]any)["status"])
	status, body, _ = doReq(t, app, "POST", admin+"/campaigns/"+campaignID+"/pause"+qA, nil, superToken)
	require.Equal(t, http.StatusConflict, status, "body: %v", body)
	require.Equal(t, "BLAST_INVALID_TRANSITION", body["code"])
	status, body, _ = doReq(t, app, "POST", admin+"/campaigns/"+campaignID+"/resume"+qA, nil, superToken)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	require.Equal(t, "running", body["results"].(map[string]any)["status"])
	status, body, _ = doReq(t, app, "POST", admin+"/campaigns/"+campaignID+"/cancel"+qA, nil, superToken)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	require.Equal(t, "cancelled", body["results"].(map[string]any)["status"])

	// List contract {results:{data,total,limit,offset}} with
	// NORMALIZED limit/offset echoed: absent limit → default 100
	// (never 0), over-ceiling → 500, negative offset → 0.
	status, body, _ = doReq(t, app, "GET", admin+"/campaigns"+qA, nil, superToken)
	require.Equal(t, http.StatusOK, status)
	list, _ := body["results"].(map[string]any)
	require.Len(t, list["data"].([]any), 2)
	require.Equal(t, float64(2), list["total"])
	require.Equal(t, float64(100), list["limit"], "absent limit echoes the applied default")
	require.Equal(t, float64(0), list["offset"])
	status, body, _ = doReq(t, app, "GET", admin+"/campaigns"+qA+"&limit=9999&offset=-5", nil, superToken)
	require.Equal(t, http.StatusOK, status)
	list, _ = body["results"].(map[string]any)
	require.Equal(t, float64(500), list["limit"], "over-ceiling limit echoes the applied ceiling")
	require.Equal(t, float64(0), list["offset"], "negative offset echoes 0")
	status, body, _ = doReq(t, app, "GET", admin+"/campaigns"+qA+"&limit=1&offset=1", nil, superToken)
	require.Equal(t, http.StatusOK, status)
	list, _ = body["results"].(map[string]any)
	require.Len(t, list["data"].([]any), 1)
	require.Equal(t, float64(2), list["total"], "explicit pagination total, no silent cap")
	require.Equal(t, float64(1), list["limit"])
	require.Equal(t, float64(1), list["offset"])
	status, body, _ = doReq(t, app, "GET", admin+"/campaigns/"+campaignID+qA, nil, superToken)
	require.Equal(t, http.StatusOK, status)
	require.Equal(t, float64(2), body["results"].(map[string]any)["recipients_total"])

	// Opt-outs CRUD + cross-tenant 404 on delete.
	status, body, _ = doReq(t, app, "POST", admin+"/opt-outs"+qA,
		map[string]any{"phone": "+966500000099", "reason": "asked"}, superToken)
	require.Equal(t, http.StatusCreated, status, "body: %v", body)
	status, _, _ = doReq(t, app, "DELETE", admin+"/opt-outs/966500000099?tenant_id="+tenantB, nil, superToken)
	require.Equal(t, http.StatusNotFound, status)
	status, body, _ = doReq(t, app, "GET", admin+"/opt-outs"+qA, nil, superToken)
	require.Equal(t, http.StatusOK, status)
	list, _ = body["results"].(map[string]any)
	require.Equal(t, float64(1), list["total"])
	require.Equal(t, float64(100), list["limit"])
	// Removal without a NEWER opt-in attestation is refused (409):
	// an opt-out cannot be silently lifted.
	status, body, _ = doReq(t, app, "DELETE", admin+"/opt-outs/966500000099"+qA, nil, superToken)
	require.Equal(t, http.StatusConflict, status, "body: %v", body)
	require.Equal(t, "BLAST_OPT_OUT_REMOVAL_REFUSED", body["code"])

	// Opt-ins audit list carries the CSV evidence.
	status, body, _ = doReq(t, app, "GET", admin+"/opt-ins"+qA, nil, superToken)
	require.Equal(t, http.StatusOK, status)
	list, _ = body["results"].(map[string]any)
	require.Equal(t, float64(2), list["total"])
	require.Equal(t, float64(100), list["limit"])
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

// TestBlastListAndPlanGateContract pins the exact wire shapes the
// Lite UI (Gowa-Lite #55) consumes: Blast lists are
// {code,message,results:{data,total,limit,offset}} (pagination
// inside results, never siblings of it), the preview proof is
// {results:{preview_token,draft_hash,connection_id,...}} for the
// sender pair the UI sends, and admin plans carry
// gate_locked — at the list response level and on every single-plan
// response — reflecting LITE_BLAST_FEATURE_GATE.
func TestBlastListAndPlanGateContract(t *testing.T) {
	requireExactKeys := func(m map[string]any, keys ...string) {
		t.Helper()
		got := make([]string, 0, len(m))
		for k := range m {
			got = append(got, k)
		}
		sort.Strings(got)
		want := append([]string(nil), keys...)
		sort.Strings(want)
		require.Equal(t, want, got)
	}

	// Gate locked (env not "open"): lists still answer, empty page.
	t.Setenv(service.BlastFeatureGateEnv, "")
	_, _, _, _, app, tokenA, _ := seedSendEnv(t)
	tenantA := tenantIDForToken(t, app, tokenA)
	superToken := setupSuperAdmin(t, app, "blast-contract-passcode")
	for _, path := range []string{
		"/api/admin/blast/campaigns?tenant_id=" + tenantA + "&limit=2&offset=0",
		"/api/admin/blast/opt-outs?tenant_id=" + tenantA + "&limit=2&offset=0",
		"/api/admin/blast/opt-ins?tenant_id=" + tenantA + "&limit=2&offset=0",
	} {
		status, body, _ := doReq(t, app, "GET", path, nil, superToken)
		require.Equal(t, http.StatusOK, status, "%s body: %v", path, body)
		requireExactKeys(body, "code", "message", "results")
		require.Equal(t, "SUCCESS", body["code"], path)
		require.Equal(t, "ok", body["message"], path)
		results, ok := body["results"].(map[string]any)
		require.True(t, ok, "%s results must be an object, body: %v", path, body)
		requireExactKeys(results, "data", "total", "limit", "offset")
		data, ok := results["data"].([]any)
		require.True(t, ok, "%s data must be an array, body: %v", path, body)
		require.Empty(t, data, path)
		require.Equal(t, float64(0), results["total"], path)
		require.Equal(t, float64(2), results["limit"], path)
		require.Equal(t, float64(0), results["offset"], path)
	}

	// UI side of the same contract: the vendored Lite UI (pin
	// 7873354) must read the lists exactly as the server sends
	// them — results() unwraps {results:{data,total,...}}, then
	// the Blast panels read page.data / page.total off the query
	// (minified: .data?.data / .data?.total in the chunk that
	// queries blast-opt-outs). If either side changes alone —
	// server shape above, or UI reads here — this test fails.
	files, err := filepath.Glob(filepath.Join("..", "ui", "dist", "assets", "*.js"))
	require.NoError(t, err)
	require.NotEmpty(t, files, "vendored UI dist not found")
	var blastPanel, blastCalls, blastPreview string
	for _, file := range files {
		raw, err := os.ReadFile(file)
		require.NoError(t, err)
		if strings.Contains(string(raw), "blast-opt-outs") {
			blastPanel = string(raw)
		}
		if strings.Contains(string(raw), "/admin/blast/campaigns") &&
			strings.Contains(string(raw), "/admin/blast/opt-outs") {
			blastCalls = string(raw)
		}
		if strings.Contains(string(raw), "/admin/blast/preview") {
			blastPreview = string(raw)
		}
	}
	require.NotEmpty(t, blastCalls,
		"vendored UI no longer calls the Blast list endpoints (/admin/blast/campaigns, /admin/blast/opt-outs)")
	require.Contains(t, blastCalls, ".results",
		"vendored UI no longer unwraps the {results:...} envelope for Blast lists")
	require.NotEmpty(t, blastPanel, "vendored UI Blast panel chunk not found")
	require.Contains(t, blastPanel, ".data?.data",
		"vendored UI no longer reads results.data for Blast lists — server/UI list contract drift")
	require.Contains(t, blastPanel, ".data?.total",
		"vendored UI no longer reads results.total for Blast lists — server/UI list contract drift")

	// Preview proof, both sides (round 3): the vendored UI calls
	// /admin/blast/preview (request-helper chunk posts the payload
	// generically) and the Blast panel chunk builds that payload
	// with preview_token + connection_id (sender pair) and reads
	// draft_hash off the preview response.
	require.NotEmpty(t, blastPreview,
		"vendored UI no longer calls /admin/blast/preview — preview-proof contract drift")
	require.Contains(t, blastPreview, "connection_id",
		"vendored UI request chunk no longer carries connection_id — preview-proof contract drift")
	require.Contains(t, blastPanel, "preview_token",
		"vendored UI no longer sends preview_token on create — preview-proof contract drift")
	require.Contains(t, blastPanel, "draft_hash",
		"vendored UI Blast panel no longer reads draft_hash — preview-proof contract drift")
	require.Contains(t, blastPanel, "connection_id",
		"vendored UI Blast panel no longer carries connection_id (sender pair) — preview-proof contract drift")

	// Server side of the preview proof: POST /admin/blast/preview
	// with the sender pair answers preview_token + draft_hash for
	// exactly that pair (gate locked is fine — preview is how the
	// proof is minted; creation is what the gate refuses).
	previewStatus, previewBody, _ := doReq(t, app, "POST",
		"/api/admin/blast/preview?tenant_id="+tenantA,
		map[string]any{
			"device_id": hInboxDevA, "connection_id": "",
			"message_template": "Hi {{name}}", "csv_text": blastTestCSV,
			"scheduled_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
		}, superToken)
	require.Equal(t, http.StatusOK, previewStatus, "preview body: %v", previewBody)
	requireExactKeys(previewBody, "code", "message", "results")
	preview, ok := previewBody["results"].(map[string]any)
	require.True(t, ok, "preview results must be an object, body: %v", previewBody)
	requireExactKeys(preview, "blast_enabled", "total_rows", "valid_count",
		"excluded_count", "excluded", "sample", "preview_token",
		"draft_hash", "preview_expires_at", "device_id", "connection_id",
		"scheduled_at", "interval_seconds")
	require.NotEmpty(t, preview["preview_token"],
		"server preview no longer returns preview_token — preview-proof contract drift")
	require.NotEmpty(t, preview["draft_hash"],
		"server preview no longer returns draft_hash — preview-proof contract drift")
	require.Equal(t, hInboxDevA, preview["device_id"])
	require.Equal(t, "", preview["connection_id"], "embedded sender pair echoes back")

	// Plans, gate locked: list level + POST/GET/PUT single plan.
	st := openTestStore(t)
	adminApp := testApp(st)
	token := setupSuperAdmin(t, adminApp, "passcode123")
	planBody := map[string]any{
		"name": "Contract", "max_devices": 0, "max_users": 0,
		"storage_quota_bytes": 0, "disk_quota_bytes": 0, "duration_days": 0,
	}
	status, body := doJSONAs(t, adminApp, "POST", "/api/admin/plans", planBody, token)
	require.Equal(t, http.StatusCreated, status, "body: %v", body)
	require.Equal(t, true, body["gate_locked"], "POST single plan, gate locked")
	planID, _ := body["id"].(string)
	require.NotEmpty(t, planID)

	status, body = doJSONAs(t, adminApp, "GET", "/api/admin/plans", nil, token)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	requireExactKeys(body, "plans", "gate_locked")
	require.Equal(t, true, body["gate_locked"], "plans list, gate locked")
	plans, ok := body["plans"].([]any)
	require.True(t, ok, "plans must be an array, body: %v", body)
	require.Len(t, plans, 1)
	require.Equal(t, true, plans[0].(map[string]any)["gate_locked"], "plan row, gate locked")

	status, body = doJSONAs(t, adminApp, "GET", "/api/admin/plans/"+planID, nil, token)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	require.Equal(t, true, body["gate_locked"], "GET single plan, gate locked")
	status, body = doJSONAs(t, adminApp, "PUT", "/api/admin/plans/"+planID, planBody, token)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	require.Equal(t, true, body["gate_locked"], "PUT single plan, gate locked")

	// Gate open: the same surfaces flip to false.
	t.Setenv(service.BlastFeatureGateEnv, "open")
	status, body = doJSONAs(t, adminApp, "GET", "/api/admin/plans", nil, token)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	requireExactKeys(body, "plans", "gate_locked")
	require.Equal(t, false, body["gate_locked"], "plans list, gate open")
	plans, _ = body["plans"].([]any)
	require.Len(t, plans, 1)
	require.Equal(t, false, plans[0].(map[string]any)["gate_locked"], "plan row, gate open")
	status, body = doJSONAs(t, adminApp, "GET", "/api/admin/plans/"+planID, nil, token)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	require.Equal(t, false, body["gate_locked"], "GET single plan, gate open")
	status, body = doJSONAs(t, adminApp, "PUT", "/api/admin/plans/"+planID, planBody, token)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	require.Equal(t, false, body["gate_locked"], "PUT single plan, gate open")
	planBody["name"] = "ContractOpen"
	status, body = doJSONAs(t, adminApp, "POST", "/api/admin/plans", planBody, token)
	require.Equal(t, http.StatusCreated, status, "body: %v", body)
	require.Equal(t, false, body["gate_locked"], "POST single plan, gate open")
}
