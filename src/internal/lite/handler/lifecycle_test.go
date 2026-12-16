package handler_test

import (
	"context"
	"net/http"
	"strconv"
	"testing"

	domainChat "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/chat"
	domainDevice "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/device"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/handler"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/gofiber/fiber/v3"
	"github.com/stretchr/testify/require"
)

// PR12 handler tests: HTTP-level auth + tenancy + error codes on the
// lifecycle / notes / chat-state / ratings routes, with a fake chat
// usecase for the embedded archive/pin remote sync.

const (
	hLifeDevA   = "1111111111@s.whatsapp.net"
	hLifeChatA1 = "3333333333@s.whatsapp.net"
	hLifeChatA2 = "4444444444@s.whatsapp.net"
)

// handlerFakeChatUsecase records embedded archive/pin calls (the
// LiteChatStateUsecase the lifecycle service syncs through).
type handlerFakeChatUsecase struct {
	archived map[string]bool
	pinned   map[string]bool
	deleted  map[string]bool
}

func (f *handlerFakeChatUsecase) ArchiveChat(_ context.Context, req domainChat.ArchiveChatRequest) (domainChat.ArchiveChatResponse, error) {
	if f.archived == nil {
		f.archived = map[string]bool{}
	}
	f.archived[req.ChatJID] = req.Archived
	return domainChat.ArchiveChatResponse{}, nil
}

func (f *handlerFakeChatUsecase) PinChat(_ context.Context, req domainChat.PinChatRequest) (domainChat.PinChatResponse, error) {
	if f.pinned == nil {
		f.pinned = map[string]bool{}
	}
	f.pinned[req.ChatJID] = req.Pinned
	return domainChat.PinChatResponse{}, nil
}

func (f *handlerFakeChatUsecase) DeleteChat(_ context.Context, req domainChat.DeleteChatRequest) error {
	if f.deleted == nil {
		f.deleted = map[string]bool{}
	}
	f.deleted[req.ChatJID] = true
	return nil
}

func testLifecycleApp(t *testing.T, st *store.Store, fake *handlerFakeDevices, chats *handlerFakeChatUsecase) *fiber.App {
	t.Helper()
	tenants := service.NewTenantService(st)
	plans := service.NewPlanService(st)
	auth := service.NewAuthService(st, tenants)
	gateways := service.NewGatewayService(st)
	devices := service.NewDeviceService(st, tenants, fake, gateways)
	lifecycle := service.NewLifecycleService(st, devices, chats,
		func(ctx context.Context, _ string) (context.Context, error) { return ctx, nil }, nil)
	app := fiber.New()
	api := app.Group("/api")
	handler.RegisterAuthRoutes(api, auth)
	authed := api.Group("", auth.RequireAuth)
	handler.RegisterLifecycleRoutes(authed, lifecycle)
	handler.RegisterAdminRoutes(api.Group("", auth.RequireAuth, auth.RequireSuperAdmin), tenants, plans)
	return app
}

func TestLifecycleRoutesRequireAuth(t *testing.T) {
	st := openTestStore(t)
	app := testLifecycleApp(t, st, newHandlerFakeDevices(), &handlerFakeChatUsecase{})

	for _, tc := range []struct{ method, path string }{
		{"GET", "/api/unified/assignable-agents?deviceId=dev-a"},
		{"POST", "/api/unified/chats/bulk-lifecycle"},
		{"GET", "/api/unified/chats/dev-a/3333333333%40s.whatsapp.net/lifecycle"},
		{"POST", "/api/unified/chats/dev-a/3333333333%40s.whatsapp.net/claim"},
		{"POST", "/api/unified/chats/dev-a/3333333333%40s.whatsapp.net/assign"},
		{"POST", "/api/unified/chats/dev-a/3333333333%40s.whatsapp.net/release"},
		{"POST", "/api/unified/chats/dev-a/3333333333%40s.whatsapp.net/close"},
		{"POST", "/api/unified/chats/dev-a/3333333333%40s.whatsapp.net/reopen"},
		{"GET", "/api/unified/chats/dev-a/3333333333%40s.whatsapp.net/notes"},
		{"GET", "/api/unified/chats/dev-a/3333333333%40s.whatsapp.net/notes/1/history"},
		{"POST", "/api/unified/chats/dev-a/3333333333%40s.whatsapp.net/notes"},
		{"PATCH", "/api/unified/chats/dev-a/3333333333%40s.whatsapp.net/notes/1"},
		{"DELETE", "/api/unified/chats/dev-a/3333333333%40s.whatsapp.net/notes/1"},
		{"POST", "/api/unified/chats/dev-a/3333333333%40s.whatsapp.net/archive"},
		{"POST", "/api/unified/chats/dev-a/3333333333%40s.whatsapp.net/pin"},
		{"POST", "/api/unified/chats/dev-a/3333333333%40s.whatsapp.net/block"},
		{"POST", "/api/unified/chats/dev-a/3333333333%40s.whatsapp.net/clear"},
		{"POST", "/api/unified/chats/dev-a/3333333333%40s.whatsapp.net/delete"},
		{"GET", "/api/me/ratings"},
		{"GET", "/api/users/ratings"},
		{"GET", "/api/users/1/ratings"},
	} {
		status, _, _ := doReq(t, app, tc.method, tc.path, nil, "")
		require.Equal(t, http.StatusUnauthorized, status, "%s %s", tc.method, tc.path)
	}
}

func TestLifecycleHTTPFlow(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	fake := newHandlerFakeDevices()
	chats := &handlerFakeChatUsecase{}
	dev, err := fake.AddDevice(ctx, domainDevice.AddRequest{DeviceID: "main-a"})
	require.NoError(t, err)
	fake.setLoggedIn(dev.ID, hLifeDevA, "1111111111")

	app := testLifecycleApp(t, st, fake, chats)
	tokenA := mustTenantAdmin(t, app, st, 0, "life-a")
	tokenB := mustTenantAdmin(t, app, st, 0, "life-b")
	tenantA := tenantIDForToken(t, app, tokenA)
	require.NoError(t, st.MapDevice(ctx, hLifeDevA, tenantA, "Line A"))

	// PR15: a close queues a rating only when the close-rating
	// setting is enabled for the device (Lite queueChatCloseRating)
	// — enable it, or rating_queued below is false. The key is the
	// Lite scopedDeviceKey pair with the empty (embedded)
	// connection: "close_rating_enabled:" + "" + "::" + device.
	require.NoError(t, st.SetSetting(service.WithTenant(ctx, tenantA, false), tenantA, "close_rating_enabled:::"+hLifeDevA, "true"))

	chatPath := "/api/unified/chats/" + hLifeDevA + "/" + hLifeChatA1

	// Claim → open; assignable-agents lists the admin.
	status, body, _ := doReq(t, app, "POST", chatPath+"/claim", map[string]any{}, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	results, _ := body["results"].(map[string]any)
	assignment, _ := results["assignment"].(map[string]any)
	require.Equal(t, "open", assignment["status"])

	status, body, _ = doReq(t, app, "GET", "/api/unified/assignable-agents?deviceId="+hLifeDevA, nil, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	agents, _ := body["results"].([]any)
	require.NotEmpty(t, agents)

	// Note create + list.
	status, body, _ = doReq(t, app, "POST", chatPath+"/notes",
		map[string]any{"content": "http note"}, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	note, _ := body["results"].(map[string]any)
	require.Equal(t, "http note", note["content"])
	noteID := note["id"].(float64)

	status, body, _ = doReq(t, app, "GET", chatPath+"/notes", nil, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	results, _ = body["results"].(map[string]any)
	notes, _ := results["notes"].([]any)
	require.Len(t, notes, 1)

	// Close queues a rating (the admin is the assignee, so the row
	// belongs to them — still unrated, so /me/ratings is empty).
	status, body, _ = doReq(t, app, "POST", chatPath+"/close",
		map[string]any{"reason": "done"}, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	results, _ = body["results"].(map[string]any)
	require.Equal(t, true, results["rating_queued"])

	status, body, _ = doReq(t, app, "GET", "/api/me/ratings", nil, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	results, _ = body["results"].(map[string]any)
	require.Equal(t, float64(0), results["count"])

	// Reopen, then archive/pin/block through the fake chat usecase.
	status, body, _ = doReq(t, app, "POST", chatPath+"/reopen", map[string]any{}, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)

	status, body, _ = doReq(t, app, "POST", chatPath+"/archive",
		map[string]any{"archived": true}, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	results, _ = body["results"].(map[string]any)
	require.Equal(t, true, results["archived"])
	require.Equal(t, true, results["synced_remote"])
	require.True(t, chats.archived[hLifeChatA1])

	status, body, _ = doReq(t, app, "POST", chatPath+"/pin",
		map[string]any{"pinned": true}, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	require.True(t, chats.pinned[hLifeChatA1])

	status, body, _ = doReq(t, app, "POST", chatPath+"/block",
		map[string]any{"blocked": true}, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	results, _ = body["results"].(map[string]any)
	require.Equal(t, true, results["is_blocked"])

	// Note history is empty (no content edit yet); deleting the note
	// works, and a second delete is a 404.
	status, body, _ = doReq(t, app, "GET",
		chatPath+"/notes/"+floatID(noteID)+"/history", nil, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	status, body, _ = doReq(t, app, "DELETE",
		chatPath+"/notes/"+floatID(noteID), nil, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	status, body, _ = doReq(t, app, "DELETE",
		chatPath+"/notes/"+floatID(noteID), nil, tokenA)
	require.Equal(t, http.StatusNotFound, status, "body: %v", body)

	// Clear + delete; every later write on the deleted chat 404s
	// CHAT_DELETED.
	status, body, _ = doReq(t, app, "POST", chatPath+"/clear", map[string]any{}, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	status, body, _ = doReq(t, app, "POST", chatPath+"/delete", map[string]any{}, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)

	status, body, _ = doReq(t, app, "POST", chatPath+"/claim", map[string]any{}, tokenA)
	require.Equal(t, http.StatusNotFound, status, "body: %v", body)
	require.Equal(t, "CHAT_DELETED", body["code"])
	// Reads are NOT tombstone-guarded in Lite (only writes are):
	// the notes rows were purged with the chat, so the list is
	// 200 with zero notes.
	status, body, _ = doReq(t, app, "GET", chatPath+"/notes", nil, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	results, _ = body["results"].(map[string]any)
	notes, _ = results["notes"].([]any)
	require.Empty(t, notes)

	// Cross-tenant: tenant B's admin cannot reach tenant A's chat.
	status, body, _ = doReq(t, app, "GET", chatPath+"/lifecycle", nil, tokenB)
	require.Equal(t, http.StatusNotFound, status, "body: %v", body)
	require.Equal(t, "NOT_FOUND", body["code"])
}

// floatID formats a float64 id back to its integer path form.
func floatID(f float64) string {
	return strconv.FormatInt(int64(f), 10)
}

// Percent-encoded route params must decode (Lite security.ts
// decodeRouteParam): the UI sends JIDs via encodeURIComponent, and
// Fiber leaves route params encoded, so an undecoded %40 would
// normalize into a phantom JID ("3333333333%40s.whatsapp.net" →
// "333333333340@s.whatsapp.net" — caught by the PR12 smoke boot).
func TestLifecycleEncodedJIDDecodes(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	fake := newHandlerFakeDevices()
	dev, err := fake.AddDevice(ctx, domainDevice.AddRequest{DeviceID: "main-a"})
	require.NoError(t, err)
	fake.setLoggedIn(dev.ID, hLifeDevA, "1111111111")

	app := testLifecycleApp(t, st, fake, &handlerFakeChatUsecase{})
	tokenA := mustTenantAdmin(t, app, st, 0, "life-enc")
	tenantA := tenantIDForToken(t, app, tokenA)
	require.NoError(t, st.MapDevice(ctx, hLifeDevA, tenantA, "Line A"))

	encChat := "/api/unified/chats/" + hLifeDevA + "/3333333333%40s.whatsapp.net"
	status, body, _ := doReq(t, app, "POST", encChat+"/claim", map[string]any{}, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	results, _ := body["results"].(map[string]any)
	assignment, _ := results["assignment"].(map[string]any)
	require.Equal(t, hLifeChatA1, assignment["chat_jid"])

	status, body, _ = doReq(t, app, "GET", encChat+"/lifecycle", nil, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	results, _ = body["results"].(map[string]any)
	assignment, _ = results["assignment"].(map[string]any)
	require.Equal(t, hLifeChatA1, assignment["chat_jid"])
}

func TestLifecycleHTTPBulk(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	fake := newHandlerFakeDevices()
	dev, err := fake.AddDevice(ctx, domainDevice.AddRequest{DeviceID: "main-a"})
	require.NoError(t, err)
	fake.setLoggedIn(dev.ID, hLifeDevA, "1111111111")

	app := testLifecycleApp(t, st, fake, &handlerFakeChatUsecase{})
	tokenA := mustTenantAdmin(t, app, st, 0, "life-bulk")
	tenantA := tenantIDForToken(t, app, tokenA)
	require.NoError(t, st.MapDevice(ctx, hLifeDevA, tenantA, "Line A"))

	status, body, _ := doReq(t, app, "POST", "/api/unified/chats/bulk-lifecycle",
		map[string]any{
			"action": "close",
			"items": []map[string]any{
				{"device_id": hLifeDevA, "chat_jid": hLifeChatA1},
				{"device_id": hLifeDevA, "chat_jid": hLifeChatA2},
				{"device_id": hLifeDevA, "chat_jid": "120363000000000000@g.us"},
			},
		}, tokenA)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	results, _ := body["results"].(map[string]any)
	succeeded, _ := results["succeeded"].([]any)
	failed, _ := results["failed"].([]any)
	require.Len(t, succeeded, 2)
	require.Len(t, failed, 1)
	require.Equal(t, "UNSUPPORTED_CHAT_TYPE", failed[0].(map[string]any)["code"])
}

// L-02: bulk-lifecycle is gated by action with the single routes'
// permissions (close/reopen chats:close, assign/release
// chats:assign). A chats:read-only role gets 403 FORBIDDEN for every
// action with no state change; holding one of the two permissions
// allows only its actions; the super-admin is denied at the gate
// (R20); an unknown action is a 403 identical to a valid action's
// without either permission and the service's 400
// VALIDATION_ERROR with one; a cross-tenant item
// stays a per-item NOT_FOUND with no state change.
func TestLifecycleHTTPBulkPermissionGate(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	fake := newHandlerFakeDevices()
	dev, err := fake.AddDevice(ctx, domainDevice.AddRequest{DeviceID: "main-a"})
	require.NoError(t, err)
	fake.setLoggedIn(dev.ID, hLifeDevA, "1111111111")

	app := testLifecycleApp(t, st, fake, &handlerFakeChatUsecase{})
	tokenA := mustTenantAdmin(t, app, st, 0, "life-bulk-gate-a")
	tokenB := mustTenantAdmin(t, app, st, 0, "life-bulk-gate-b")
	tenantA := tenantIDForToken(t, app, tokenA)
	require.NoError(t, st.MapDevice(ctx, hLifeDevA, tenantA, "Line A"))

	readToken := mustLimitedToken(t, app, st, tokenA, "Bulk Read Only", "bulk-read", []string{"chats:read"})
	closeToken := mustLimitedToken(t, app, st, tokenA, "Bulk Closer", "bulk-close", []string{"chats:read", "chats:close"})
	assignToken := mustLimitedToken(t, app, st, tokenA, "Bulk Assigner", "bulk-assign", []string{"chats:read", "chats:assign"})
	assignSU, err := st.GetSessionUser(ctx, assignToken)
	require.NoError(t, err)

	bulk := func(token, action string, assignedUserID *int64) (int, map[string]any) {
		t.Helper()
		body := map[string]any{
			"action": action,
			"items":  []map[string]any{{"device_id": hLifeDevA, "chat_jid": hLifeChatA1}},
		}
		if assignedUserID != nil {
			body["assigned_user_id"] = *assignedUserID
		}
		status, resp, _ := doReq(t, app, "POST", "/api/unified/chats/bulk-lifecycle", body, token)
		return status, resp
	}
	assignment := func() map[string]any {
		t.Helper()
		status, body, _ := doReq(t, app, "GET",
			"/api/unified/chats/"+hLifeDevA+"/"+hLifeChatA1+"/lifecycle", nil, tokenA)
		require.Equal(t, http.StatusOK, status, "body: %v", body)
		results, _ := body["results"].(map[string]any)
		got, _ := results["assignment"].(map[string]any)
		return got
	}
	requirePending := func() {
		t.Helper()
		got := assignment()
		require.Equal(t, "pending", got["status"])
		require.Nil(t, got["assigned_user_id"])
	}
	requireBulkOK := func(token, action string, assignedUserID *int64) {
		t.Helper()
		status, body := bulk(token, action, assignedUserID)
		require.Equal(t, http.StatusOK, status, "action %s body: %v", action, body)
		results, _ := body["results"].(map[string]any)
		succeeded, _ := results["succeeded"].([]any)
		failed, _ := results["failed"].([]any)
		require.Len(t, succeeded, 1, "action %s body: %v", action, body)
		require.Empty(t, failed, "action %s body: %v", action, body)
	}
	requireBulkForbidden := func(token, action string, assignedUserID *int64) {
		t.Helper()
		status, body := bulk(token, action, assignedUserID)
		require.Equal(t, http.StatusForbidden, status, "action %s body: %v", action, body)
		require.Equal(t, "FORBIDDEN", body["code"], "action %s", action)
	}

	// No session → 401, even with a well-formed body.
	status, _ := bulk("", "close", nil)
	require.Equal(t, http.StatusUnauthorized, status)

	// chats:read only → 403 for every action, no state change.
	for _, action := range []string{"close", "reopen", "assign", "release"} {
		requireBulkForbidden(readToken, action, &assignSU.User.ID)
	}
	_, body := bulk(readToken, "close", nil)
	require.Equal(t, "you do not have permission to perform this action", body["message"])
	requirePending()

	// Each single permission allows only its own actions. A padded
	// action is trimmed before gating, so it cannot bypass.
	requireBulkForbidden(closeToken, "assign", &assignSU.User.ID)
	requireBulkForbidden(closeToken, "release", nil)
	requireBulkForbidden(assignToken, "close", nil)
	requireBulkForbidden(assignToken, "reopen", nil)
	requireBulkForbidden(assignToken, " close ", nil)
	requirePending()

	// Authorized actions succeed and move the state.
	requireBulkOK(closeToken, "close", nil)
	require.Equal(t, "closed", assignment()["status"])
	requireBulkOK(closeToken, "reopen", nil)
	requirePending()
	requireBulkOK(assignToken, "assign", &assignSU.User.ID)
	got := assignment()
	require.Equal(t, "open", got["status"])
	require.Equal(t, float64(assignSU.User.ID), got["assigned_user_id"])
	requireBulkOK(assignToken, "release", nil)
	requirePending()

	// R20: the super-admin holds every key but is denied at the gate.
	superToken := setupSuperAdmin(t, app, "bulk-gate-super-passcode")
	for _, action := range []string{"close", "reopen", "assign", "release"} {
		requireBulkForbidden(superToken, action, &assignSU.User.ID)
	}
	requirePending()

	// Unknown action: 403 without either bulk permission, with a
	// body identical to a valid action's 403 (exact message and
	// whole-body equality — no action-validity oracle), for both
	// the read-only role and the R20 super-admin; 401 with no
	// session; 400 validation with either bulk permission.
	_, validReadBody := bulk(readToken, "close", nil)
	status, body = bulk(readToken, "explode", nil)
	require.Equal(t, http.StatusForbidden, status, "body: %v", body)
	require.Equal(t, validReadBody["message"], body["message"])
	require.Equal(t, validReadBody, body)
	_, validSuperBody := bulk(superToken, "close", nil)
	status, body = bulk(superToken, "explode", nil)
	require.Equal(t, http.StatusForbidden, status, "body: %v", body)
	require.Equal(t, validSuperBody["message"], body["message"])
	require.Equal(t, validSuperBody, body)
	status, _ = bulk("", "explode", nil)
	require.Equal(t, http.StatusUnauthorized, status)
	for _, token := range []string{closeToken, assignToken} {
		status, body = bulk(token, "explode", nil)
		require.Equal(t, http.StatusBadRequest, status, "body: %v", body)
		require.Equal(t, "VALIDATION_ERROR", body["code"])
	}
	requirePending()

	// Cross-tenant: tenant B's admin passes the gate but the item is
	// a per-item NOT_FOUND — no success, no state change, no detail
	// beyond the generic code.
	status, body = bulk(tokenB, "close", nil)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	results, _ := body["results"].(map[string]any)
	succeeded, _ := results["succeeded"].([]any)
	failed, _ := results["failed"].([]any)
	require.Empty(t, succeeded)
	require.Len(t, failed, 1)
	require.Equal(t, "NOT_FOUND", failed[0].(map[string]any)["code"])
	requirePending()
}
