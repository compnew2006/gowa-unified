package handler_test

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/handler"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/gofiber/fiber/v3"
	"github.com/stretchr/testify/require"
)

// PR6 (send/WS) webhook tests: the GOWA → Lite webhook receiver
// (Lite server/routes/gowa-webhook.ts). HMAC-SHA256 over the RAW body
// against the per-connection stored secret, verified BEFORE parsing;
// the env secret is never a fallback.

// mustConnection creates a gateway connection without probing the
// (unreachable) test URL, optionally flipping it to enabled afterwards
// (the legacy-route lookup only considers enabled connections).
func mustConnection(t *testing.T, ctx context.Context, st *store.Store, gw *service.GatewayService, name, secret string, enabled bool) string {
	t.Helper()
	created, err := gw.CreateConnection(ctx, service.GatewayConnectionInput{
		Name: name, URL: "http://127.0.0.1:9/", WebhookSecret: secret, Enabled: false,
	})
	require.NoError(t, err)
	if enabled {
		_, err := st.ExecForTest(ctx, "UPDATE gowa_connections SET enabled = 1 WHERE id = ?", created.ID)
		require.NoError(t, err)
	}
	return created.ID
}

func signWebhook(t *testing.T, secret string, body []byte) string {
	t.Helper()
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func webhookApp(t *testing.T, st *store.Store) (*fiber.App, *service.GatewayService, *service.EventIngest, string) {
	t.Helper()
	app, gateways, ingest, tenantID, _ := webhookAppWithHub(t, st)
	return app, gateways, ingest, tenantID
}

func webhookAppWithHub(t *testing.T, st *store.Store) (*fiber.App, *service.GatewayService, *service.EventIngest, string, *handlerFakeHub) {
	t.Helper()
	ctx := context.Background()
	tenants := service.NewTenantService(st)
	gateways := service.NewGatewayService(st)
	hub := &handlerFakeHub{}
	ingest := service.NewEventIngest(st, tenants, hub)
	auth := service.NewAuthService(st, tenants)
	app := fiber.New()
	api := app.Group("/api")
	handler.RegisterAuthRoutes(api, auth)
	// Production mount order (registerLiteAPI in src/cmd/rest.go,
	// L-28): the public webhook routes register on the parent BEFORE
	// the shared authed group exists — Fiber group middleware at the
	// /api prefix runs for parent routes registered after it, so
	// creating authed first leaked RequireAuth onto the HMAC-only
	// webhook (valid delivery, no Lite session → 401 before the
	// signature check). Admin group last, as in production. Keep
	// this helper in production order so the leak class cannot
	// regress unnoticed.
	handler.RegisterWebhookRoutes(api, ingest, gateways)
	authed := api.Group("", auth.RequireAuth)
	handler.RegisterTenancyRoutes(authed, tenants)
	handler.RegisterAdminRoutes(api.Group("", auth.RequireAuth, auth.RequireSuperAdmin),
		tenants, service.NewPlanService(st))
	// One tenant owning the embedded device, so ingested events land.
	token := mustTenantAdmin(t, app, st, 0, "hook")
	tenantID := tenantIDForToken(t, app, token)
	require.NoError(t, st.MapDevice(ctx, hInboxDevA, tenantID, "Line A"))
	return app, gateways, ingest, tenantID, hub
}

func postWebhook(t *testing.T, app *fiber.App, path string, body []byte, sig string) int {
	t.Helper()
	status, _ := postWebhookCode(t, app, path, body, sig)
	return status
}

func postWebhookCode(t *testing.T, app *fiber.App, path string, body []byte, sig string) (int, string) {
	t.Helper()
	req := httptest.NewRequest("POST", path, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if sig != "" {
		req.Header.Set("X-Hub-Signature-256", sig)
	}
	resp, err := app.Test(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	var decoded map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&decoded)
	code, _ := decoded["code"].(string)
	return resp.StatusCode, code
}

func webhookPayload(t *testing.T, event string) []byte {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"event": event, "device_id": hInboxDevA,
		"payload": map[string]any{
			"id": "wh1", "chat_id": hInboxChatA1, "from": "999@s.whatsapp.net",
			"body": "via webhook", "is_from_me": false,
			"timestamp": "2026-12-11T10:00:00Z",
		},
	})
	require.NoError(t, err)
	return raw
}

func TestWebhookPerConnectionHMAC(t *testing.T) {
	st := openTestStore(t)
	app, gateways, _, tenantID := webhookApp(t, st)
	ctx := service.WithTenant(context.Background(), tenantID, false)
	connID := mustConnection(t, ctx, st, gateways, "Remote 1", "hook-secret", false)

	body := webhookPayload(t, "message")
	path := "/api/webhooks/gowa/" + connID

	// Valid signature → 200 and the message is cached under the
	// verifying connection's id (M4 stamping).
	status := postWebhook(t, app, path, body, signWebhook(t, "hook-secret", body))
	require.Equal(t, http.StatusOK, status)
	got, err := st.GetCachedMessage(ctx, tenantID, connID, hInboxDevA, hInboxChatA1, "wh1")
	require.NoError(t, err)
	require.Equal(t, "via webhook", got.Content)

	// Wrong secret → 401 INVALID_SIGNATURE.
	status = postWebhook(t, app, path, body, signWebhook(t, "wrong-secret", body))
	require.Equal(t, http.StatusUnauthorized, status)

	// Missing signature → 401.
	status = postWebhook(t, app, path, body, "")
	require.Equal(t, http.StatusUnauthorized, status)

	// Tampered body with the original signature → 401.
	tampered := bytes.Replace(body, []byte("via webhook"), []byte("tampered!!"), 1)
	status = postWebhook(t, app, path, tampered, signWebhook(t, "hook-secret", body))
	require.Equal(t, http.StatusUnauthorized, status)

	// Unknown connection id → 404 CONNECTION_NOT_FOUND.
	status = postWebhook(t, app, "/api/webhooks/gowa/does-not-exist", body,
		signWebhook(t, "hook-secret", body))
	require.Equal(t, http.StatusNotFound, status)
}

func TestWebhookNoSecretIsDisabled(t *testing.T) {
	st := openTestStore(t)
	app, gateways, _, tenantID := webhookApp(t, st)
	ctx := service.WithTenant(context.Background(), tenantID, false)
	connID := mustConnection(t, ctx, st, gateways, "No Secret", "", false)

	// A connection with no stored secret rejects every webhook with
	// 401 WEBHOOK_DISABLED — never a misleading 404, never the env
	// secret as a fallback.
	status := postWebhook(t, app, "/api/webhooks/gowa/"+connID,
		webhookPayload(t, "message"), signWebhook(t, "anything", webhookPayload(t, "message")))
	require.Equal(t, http.StatusUnauthorized, status)
}

func TestWebhookLegacyRouteUsesFirstEnabledSecret(t *testing.T) {
	st := openTestStore(t)
	app, gateways, _, tenantID := webhookApp(t, st)
	ctx := service.WithTenant(context.Background(), tenantID, false)
	connID := mustConnection(t, ctx, st, gateways, "Legacy", "legacy-secret", true)

	body := webhookPayload(t, "message")
	// The legacy route verifies against the first enabled connection's
	// stored secret — the env var is never consulted.
	status := postWebhook(t, app, "/api/webhooks/gowa", body, signWebhook(t, "legacy-secret", body))
	require.Equal(t, http.StatusOK, status)

	status = postWebhook(t, app, "/api/webhooks/gowa", body, signWebhook(t, "env-secret", body))
	require.Equal(t, http.StatusUnauthorized, status)

	// M4: the legacy route stamps the resolved first-enabled
	// connection's id on ingest — the message is cached under it,
	// not under "".
	got, err := st.GetCachedMessage(ctx, tenantID, connID, hInboxDevA, hInboxChatA1, "wh1")
	require.NoError(t, err)
	require.Equal(t, "via webhook", got.Content)
	_, err = st.GetCachedMessage(ctx, tenantID, "", hInboxDevA, hInboxChatA1, "wh1")
	require.ErrorIs(t, err, store.ErrNotFound)
}

// TestWebhookLegacyRouteFirstEnabledWithoutSecretIsDisabled covers the
// M4 secret half: the legacy route verifies against THE first enabled
// connection's stored secret — when it stores none, the route is
// disabled (401 WEBHOOK_DISABLED), even though a later enabled
// connection has a secret. The created_at values pin the order: the
// no-secret connection is first.
func TestWebhookLegacyRouteFirstEnabledWithoutSecretIsDisabled(t *testing.T) {
	st := openTestStore(t)
	app, gateways, _, tenantID := webhookApp(t, st)
	ctx := service.WithTenant(context.Background(), tenantID, false)
	noSecret := mustConnection(t, ctx, st, gateways, "No Secret First", "", true)
	withSecret := mustConnection(t, ctx, st, gateways, "Has Secret Second", "second-secret", true)
	_, err := st.ExecForTest(ctx, "UPDATE gowa_connections SET created_at = ? WHERE id = ?", 1000, noSecret)
	require.NoError(t, err)
	_, err = st.ExecForTest(ctx, "UPDATE gowa_connections SET created_at = ? WHERE id = ?", 2000, withSecret)
	require.NoError(t, err)

	body := webhookPayload(t, "message")
	req := httptest.NewRequest("POST", "/api/webhooks/gowa", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hub-Signature-256", signWebhook(t, "second-secret", body))
	resp, err := app.Test(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	require.Equal(t, http.StatusUnauthorized, resp.StatusCode)
	var decoded map[string]any
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&decoded))
	require.Equal(t, "WEBHOOK_DISABLED", decoded["code"])
}

// TestWebhookCrossTenantIsDropped covers I2 at the HTTP layer, on both
// routes: a delivery signed with tenant B's connection secret naming
// tenant A's device is answered 200 (well-formed, never retry it) but
// ingests nothing — no cached row under either connection key.
func TestWebhookCrossTenantIsDropped(t *testing.T) {
	st := openTestStore(t)
	app, gateways, _, tenantID := webhookApp(t, st)
	ctxA := service.WithTenant(context.Background(), tenantID, false)
	tokenB := mustTenantAdmin(t, app, st, 0, "hook-b")
	tenantB := tenantIDForToken(t, app, tokenB)
	ctxB := service.WithTenant(context.Background(), tenantB, false)
	connB := mustConnection(t, ctxB, st, gateways, "Beta", "beta-secret", true)

	body := webhookPayload(t, "message")

	// Scoped route: verified by B's secret, device belongs to A.
	status := postWebhook(t, app, "/api/webhooks/gowa/"+connB, body, signWebhook(t, "beta-secret", body))
	require.Equal(t, http.StatusOK, status)

	// Legacy route: B's is the only enabled connection, so it is the
	// first enabled — verified by B's secret, device belongs to A.
	status = postWebhook(t, app, "/api/webhooks/gowa", body, signWebhook(t, "beta-secret", body))
	require.Equal(t, http.StatusOK, status)

	_, err := st.GetCachedMessage(ctxA, tenantID, connB, hInboxDevA, hInboxChatA1, "wh1")
	require.ErrorIs(t, err, store.ErrNotFound)
	_, err = st.GetCachedMessage(ctxA, tenantID, "", hInboxDevA, hInboxChatA1, "wh1")
	require.ErrorIs(t, err, store.ErrNotFound)
}

func TestWebhookUnknownEventIsNoContent(t *testing.T) {
	st := openTestStore(t)
	app, gateways, _, tenantID := webhookApp(t, st)
	ctx := service.WithTenant(context.Background(), tenantID, false)
	connID := mustConnection(t, ctx, st, gateways, "Remote 1", "hook-secret", false)

	// An event code the Lite protocol does not map is acknowledged
	// with 204, not an error (Lite gowa-webhook.ts).
	body := webhookPayload(t, "presence")
	status := postWebhook(t, app, "/api/webhooks/gowa/"+connID, body,
		signWebhook(t, "hook-secret", body))
	require.Equal(t, http.StatusNoContent, status)
}

func TestWebhookMalformedPayloadIs400(t *testing.T) {
	st := openTestStore(t)
	app, gateways, _, tenantID := webhookApp(t, st)
	ctx := service.WithTenant(context.Background(), tenantID, false)
	connID := mustConnection(t, ctx, st, gateways, "Remote 1", "hook-secret", false)
	path := "/api/webhooks/gowa/" + connID

	// Invalid JSON → 400 (signature is verified over the raw bytes
	// first, so the HMAC here is over the invalid body itself).
	body := []byte("{not json")
	status := postWebhook(t, app, path, body, signWebhook(t, "hook-secret", body))
	require.Equal(t, http.StatusBadRequest, status)

	// Valid JSON but no device id → 400 INVALID_WEBHOOK_PAYLOAD.
	body2, err := json.Marshal(map[string]any{"event": "message", "payload": map[string]any{}})
	require.NoError(t, err)
	status = postWebhook(t, app, path, body2, signWebhook(t, "hook-secret", body2))
	require.Equal(t, http.StatusBadRequest, status)
}

// TestWebhookProductionMountOrder is the L-28 regression test, run
// against the production mount order webhookApp mirrors (auth →
// public webhook → shared authed group → admin last): a valid-HMAC
// delivery with NO Lite session is accepted and cached, an invalid
// signature is rejected by the HMAC check itself (not by leaked
// session middleware), and tenant/admin routes still require a
// session.
func TestWebhookProductionMountOrder(t *testing.T) {
	st := openTestStore(t)
	app, gateways, _, tenantID := webhookApp(t, st)
	ctx := service.WithTenant(context.Background(), tenantID, false)
	connID := mustConnection(t, ctx, st, gateways, "Remote 1", "hook-secret", false)
	path := "/api/webhooks/gowa/" + connID
	body := webhookPayload(t, "message")

	// Valid HMAC, no session → 200 and cached.
	status, code := postWebhookCode(t, app, path, body, signWebhook(t, "hook-secret", body))
	require.Equal(t, http.StatusOK, status)
	require.Equal(t, "SUCCESS", code)
	got, err := st.GetCachedMessage(ctx, tenantID, connID, hInboxDevA, hInboxChatA1, "wh1")
	require.NoError(t, err)
	require.Equal(t, "via webhook", got.Content)

	// Invalid HMAC, no session → 401 from the signature check.
	status, code = postWebhookCode(t, app, path, body, signWebhook(t, "wrong-secret", body))
	require.Equal(t, http.StatusUnauthorized, status)
	require.Equal(t, "INVALID_SIGNATURE", code)

	// Authed tenant route and admin route still 401 without a
	// session — the reorder weakened nothing.
	status, _, _ = doReq(t, app, "GET", "/api/tenancy", nil, "")
	require.Equal(t, http.StatusUnauthorized, status)
	status, _, _ = doReq(t, app, "GET", "/api/admin/plans", nil, "")
	require.Equal(t, http.StatusUnauthorized, status)
}

// TestWebhookPersistFailureIsRetried is the L-29 regression test: a
// transient persist failure must NOT be acknowledged — the sender
// retries only non-2xx, so answering 200 would lose the event. The
// fault is an aborting trigger on cached_messages; once it clears,
// redelivery of the same signed body succeeds exactly once (L-03
// claim rollback + fingerprint dedup make the retry safe).
func TestWebhookPersistFailureIsRetried(t *testing.T) {
	st := openTestStore(t)
	app, gateways, _, tenantID := webhookApp(t, st)
	ctx := service.WithTenant(context.Background(), tenantID, false)
	connID := mustConnection(t, ctx, st, gateways, "Remote 1", "hook-secret", false)
	path := "/api/webhooks/gowa/" + connID
	body := webhookPayload(t, "message")
	sig := signWebhook(t, "hook-secret", body)

	_, err := st.ExecForTest(ctx, `CREATE TRIGGER lite_test_persist_fault
		BEFORE INSERT ON cached_messages
		BEGIN SELECT RAISE(ABORT, 'injected persist failure'); END`)
	require.NoError(t, err)

	status, code := postWebhookCode(t, app, path, body, sig)
	require.Equal(t, http.StatusServiceUnavailable, status)
	require.Equal(t, "INGEST_UNAVAILABLE", code)
	_, err = st.GetCachedMessage(ctx, tenantID, connID, hInboxDevA, hInboxChatA1, "wh1")
	require.ErrorIs(t, err, store.ErrNotFound)

	// Fault clears: the sender's redelivery lands exactly once.
	_, err = st.ExecForTest(ctx, "DROP TRIGGER lite_test_persist_fault")
	require.NoError(t, err)
	status, _ = postWebhookCode(t, app, path, body, sig)
	require.Equal(t, http.StatusOK, status)
	got, err := st.GetCachedMessage(ctx, tenantID, connID, hInboxDevA, hInboxChatA1, "wh1")
	require.NoError(t, err)
	require.Equal(t, "via webhook", got.Content)

	// A further redelivery is a duplicate: 200, no second persist
	// (same seq), no error.
	status, _ = postWebhookCode(t, app, path, body, sig)
	require.Equal(t, http.StatusOK, status)
	again, err := st.GetCachedMessage(ctx, tenantID, connID, hInboxDevA, hInboxChatA1, "wh1")
	require.NoError(t, err)
	require.Equal(t, got.Seq, again.Seq)
}

// TestWebhookUnknownDeviceIsDropped covers the permanent side of
// L-29: a well-formed, validly signed delivery naming a device no
// tenant owns is acknowledged 200 (never retry it forever) and
// ingests nothing. Cross-tenant is covered by
// TestWebhookCrossTenantIsDropped.
func TestWebhookUnknownDeviceIsDropped(t *testing.T) {
	st := openTestStore(t)
	app, gateways, _, tenantID := webhookApp(t, st)
	ctx := service.WithTenant(context.Background(), tenantID, false)
	connID := mustConnection(t, ctx, st, gateways, "Remote 1", "hook-secret", false)

	raw, err := json.Marshal(map[string]any{
		"event": "message", "device_id": "0000000000@s.whatsapp.net",
		"payload": map[string]any{
			"id": "wh-unknown", "chat_id": hInboxChatA1, "from": "999@s.whatsapp.net",
			"body": "nobody owns this device", "is_from_me": false,
			"timestamp": "2026-12-11T10:00:00Z",
		},
	})
	require.NoError(t, err)
	status := postWebhook(t, app, "/api/webhooks/gowa/"+connID, raw, signWebhook(t, "hook-secret", raw))
	require.Equal(t, http.StatusOK, status)
	_, err = st.GetCachedMessage(ctx, tenantID, connID, "0000000000@s.whatsapp.net", hInboxChatA1, "wh-unknown")
	require.ErrorIs(t, err, store.ErrNotFound)
}

// TestWebhookMessageWithoutIDIs400 covers the malformed side of
// L-29: a message envelope whose payload carries no message id is a
// permanent client error (400), not a retryable failure and not a
// silent 200.
func TestWebhookMessageWithoutIDIs400(t *testing.T) {
	st := openTestStore(t)
	app, gateways, _, tenantID := webhookApp(t, st)
	ctx := service.WithTenant(context.Background(), tenantID, false)
	connID := mustConnection(t, ctx, st, gateways, "Remote 1", "hook-secret", false)

	raw, err := json.Marshal(map[string]any{
		"event": "message", "device_id": hInboxDevA,
		"payload": map[string]any{
			"chat_id": hInboxChatA1, "from": "999@s.whatsapp.net",
			"body": "no id", "is_from_me": false,
			"timestamp": "2026-12-11T10:00:00Z",
		},
	})
	require.NoError(t, err)
	status, code := postWebhookCode(t, app, "/api/webhooks/gowa/"+connID, raw,
		signWebhook(t, "hook-secret", raw))
	require.Equal(t, http.StatusBadRequest, status)
	require.Equal(t, "INVALID_WEBHOOK_PAYLOAD", code)
}

// TestWebhookRawPayloadIsStripped is the defensive-strip regression
// test: if an operator enables upstream WHATSAPP_WEBHOOK_INCLUDE_RAW
// by mistake, payload.raw (whatsmeow info + protojson with media
// keys/messageSecret, all devices, no tenant isolation) must be
// deleted by the Lite receiver right after decoding — it reaches
// neither storage, nor the WS broadcast, nor the log — while every
// other field ingests exactly as before.
func TestWebhookRawPayloadIsStripped(t *testing.T) {
	st := openTestStore(t)
	app, gateways, _, tenantID, hub := webhookAppWithHub(t, st)
	ctx := service.WithTenant(context.Background(), tenantID, false)
	connID := mustConnection(t, ctx, st, gateways, "Remote 1", "hook-secret", false)

	var logBuf bytes.Buffer
	prevLog := log.Writer()
	log.SetOutput(&logBuf)
	defer log.SetOutput(prevLog)

	const sentinel = "FAKE-RAW-SECRET-DO-NOT-LEAK"
	body, err := json.Marshal(map[string]any{
		"event": "message", "device_id": hInboxDevA,
		"payload": map[string]any{
			"id": "wh-raw", "chat_id": hInboxChatA1, "from": "999@s.whatsapp.net",
			"body": "via webhook", "is_from_me": false,
			"timestamp": "2026-12-11T10:00:00Z",
			"raw": map[string]any{
				"info": map[string]any{"ID": "wh-raw"},
				"message": map[string]any{
					"imageMessage":  map[string]any{"mediaKey": sentinel},
					"messageSecret": sentinel,
				},
			},
		},
	})
	require.NoError(t, err)

	// HMAC/tenant routing unchanged: valid signature over the raw
	// body (raw included) still verifies and ingests.
	status := postWebhook(t, app, "/api/webhooks/gowa/"+connID, body,
		signWebhook(t, "hook-secret", body))
	require.Equal(t, http.StatusOK, status)

	// Stored exactly as a no-raw event, with no trace of raw.
	got, err := st.GetCachedMessage(ctx, tenantID, connID, hInboxDevA, hInboxChatA1, "wh-raw")
	require.NoError(t, err)
	require.Equal(t, "via webhook", got.Content)
	storedJSON, err := json.Marshal(got)
	require.NoError(t, err)
	require.NotContains(t, string(storedJSON), sentinel)
	require.NotContains(t, string(storedJSON), `"raw"`)

	// Broadcast happened, with no trace of raw.
	require.NotEmpty(t, hub.events)
	framesJSON, err := json.Marshal(hub.events)
	require.NoError(t, err)
	require.NotContains(t, string(framesJSON), sentinel)
	require.NotContains(t, string(framesJSON), `"raw"`)

	// Nothing raw reached the log.
	require.NotContains(t, logBuf.String(), sentinel)
}
