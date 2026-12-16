package handler_test

import (
	"context"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	domainApp "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/app"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/domains/chatstorage"
	domainDevice "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/device"
	domainGroup "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/group"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/domains/pagination"
	domainUser "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/user"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/handler"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/gofiber/fiber/v3"
	"github.com/stretchr/testify/require"
	"go.mau.fi/whatsmeow/types"
)

// Group routes (PR11, inventory groups.ts): all 20 behind RequireAuth
// + groups:read/write/manage (PR9). Cross-tenant device → 404.
// Envelopes are Lite's {code: "SUCCESS", message, results}.

// testGroupDeviceKey carries the resolved device into the handler-test
// fakes (mirrors the service tests' groupTestDeviceCtx).
type testGroupDeviceKey struct{}

func testGroupDeviceCtx(ctx context.Context, deviceID string) (context.Context, error) {
	return context.WithValue(ctx, testGroupDeviceKey{}, deviceID), nil
}

func testGroupDeviceFromCtx(ctx context.Context) string {
	if v, ok := ctx.Value(testGroupDeviceKey{}).(string); ok {
		return v
	}
	return ""
}

// fakeGroupDeviceUsecase is a minimal IDeviceUsecase for the handler
// tests: one logged-in device, "dev-a".
type fakeGroupDeviceUsecase struct {
	mu      sync.Mutex
	devices map[string]*domainDevice.Device
}

func newFakeGroupDeviceUsecase() *fakeGroupDeviceUsecase {
	return &fakeGroupDeviceUsecase{devices: map[string]*domainDevice.Device{
		"dev-a": {ID: "dev-a", JID: "111111111111@s.whatsapp.net", State: domainDevice.DeviceStateLoggedIn},
	}}
}

func (f *fakeGroupDeviceUsecase) ListDevices(_ context.Context, _ pagination.Request) (pagination.Page[domainDevice.Device], error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]domainDevice.Device, 0, len(f.devices))
	for _, d := range f.devices {
		out = append(out, *d)
	}
	return pagination.Page[domainDevice.Device]{Data: out, Pagination: pagination.Metadata{Total: len(out)}}, nil
}

func (f *fakeGroupDeviceUsecase) GetDevice(_ context.Context, deviceID string) (*domainDevice.Device, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if d, ok := f.devices[deviceID]; ok {
		cp := *d
		return &cp, nil
	}
	return nil, errFakeGroupDeviceNotFound
}

var errFakeGroupDeviceNotFound = errFakeGroup("device not found")

type errFakeGroup string

func (e errFakeGroup) Error() string { return string(e) }

// v10 per-device proxy surface; Lite does not call it yet.
func (f *fakeGroupDeviceUsecase) SetDeviceProxy(_ context.Context, _, _ string) (domainDevice.ProxySettings, error) {
	return domainDevice.ProxySettings{}, nil
}

func (f *fakeGroupDeviceUsecase) GetDeviceProxy(_ context.Context, _ string) (domainDevice.ProxySettings, error) {
	return domainDevice.ProxySettings{}, nil
}

func (f *fakeGroupDeviceUsecase) CheckDeviceProxy(_ context.Context, _, _ string) (domainDevice.ProxyCheck, error) {
	return domainDevice.ProxyCheck{}, nil
}

// v10 passkey pairing surface; Lite does not call it yet.
func (f *fakeGroupDeviceUsecase) PasskeyChallenge(_ context.Context, _ string) (domainApp.PasskeyChallengeResponse, error) {
	return domainApp.PasskeyChallengeResponse{}, nil
}

func (f *fakeGroupDeviceUsecase) PasskeyResponse(_ context.Context, _ string, _ *types.WebAuthnResponse) error {
	return nil
}

func (f *fakeGroupDeviceUsecase) PasskeyConfirm(_ context.Context, _ string) error {
	return nil
}

func (f *fakeGroupDeviceUsecase) AddDevice(_ context.Context, _ domainDevice.AddRequest) (*domainDevice.Device, error) {
	return nil, errFakeGroup("not implemented in tests")
}

func (f *fakeGroupDeviceUsecase) RemoveDevice(_ context.Context, _ string) error {
	return errFakeGroup("not implemented in tests")
}

func (f *fakeGroupDeviceUsecase) LoginDevice(_ context.Context, _ string) (domainApp.LoginResponse, error) {
	return domainApp.LoginResponse{}, errFakeGroup("not implemented in tests")
}

func (f *fakeGroupDeviceUsecase) LoginDeviceWithCode(_ context.Context, _, _ string) (string, error) {
	return "", errFakeGroup("not implemented in tests")
}

func (f *fakeGroupDeviceUsecase) LogoutDevice(_ context.Context, _ string) error {
	return errFakeGroup("not implemented in tests")
}

func (f *fakeGroupDeviceUsecase) ReconnectDevice(_ context.Context, _ string) error {
	return errFakeGroup("not implemented in tests")
}

func (f *fakeGroupDeviceUsecase) GetStatus(_ context.Context, _ string) (domainApp.StatusResponse, error) {
	return domainApp.StatusResponse{IsConnected: true, IsLoggedIn: true}, nil
}

func (f *fakeGroupDeviceUsecase) SetDeviceWebhook(_ context.Context, _, _ string) error { return nil }

func (f *fakeGroupDeviceUsecase) GetDeviceWebhook(_ context.Context, _ string) (string, error) {
	return "", nil
}

func (f *fakeGroupDeviceUsecase) PatchDeviceWebhookConfig(_ context.Context, _ string, _ chatstorage.DeviceWebhookPatch) (*chatstorage.DeviceWebhookConfig, error) {
	return &chatstorage.DeviceWebhookConfig{}, nil
}

func (f *fakeGroupDeviceUsecase) GetDeviceWebhookConfig(_ context.Context, _ string) (*chatstorage.DeviceWebhookConfig, error) {
	return nil, nil
}

// fakeGroupHandlerUsecase is a compact in-memory group usecase +
// lister for the handler tests.
type fakeGroupHandlerUsecase struct {
	mu        sync.Mutex
	groups    map[string]map[string]*fakeGroupHandlerState
	mutations int
}

type fakeGroupHandlerState struct {
	jid          string
	name         string
	participants []string
	requests     []string
}

func newFakeGroupHandlerUsecase() *fakeGroupHandlerUsecase {
	f := &fakeGroupHandlerUsecase{groups: map[string]map[string]*fakeGroupHandlerState{}}
	f.groups["dev-a"] = map[string]*fakeGroupHandlerState{
		"111111111111-1111111111@g.us": {
			jid: "111111111111-1111111111@g.us", name: "Alpha Group",
			participants: []string{"966500000001@s.whatsapp.net", "966500000002@s.whatsapp.net"},
			requests:     []string{"966500000009@s.whatsapp.net"},
		},
	}
	f.groups["111111111111@s.whatsapp.net"] = f.groups["dev-a"]
	return f
}

func (f *fakeGroupHandlerUsecase) state(ctx context.Context, jid string) (*fakeGroupHandlerState, error) {
	dev := testGroupDeviceFromCtx(ctx)
	f.mu.Lock()
	defer f.mu.Unlock()
	if g, ok := f.groups[dev][jid]; ok {
		return g, nil
	}
	return nil, errFakeGroup("group not found")
}

func (f *fakeGroupHandlerUsecase) MyListGroups(ctx context.Context, _ domainUser.MyListGroupsRequest) (domainUser.MyListGroupsResponse, error) {
	dev := testGroupDeviceFromCtx(ctx)
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []domainUser.GroupSummary{}
	for _, g := range f.groups[dev] {
		out = append(out, domainUser.GroupSummary{
			JID: g.jid, Name: g.name,
			ParticipantCount: len(g.participants),
		})
	}
	return domainUser.MyListGroupsResponse{Data: out}, nil
}

func (f *fakeGroupHandlerUsecase) JoinGroupWithLink(_ context.Context, req domainGroup.JoinGroupWithLinkRequest) (string, error) {
	if strings.TrimSpace(req.Link) == "" {
		return "", errFakeGroup("link is required")
	}
	return "joined-1@g.us", nil
}

func (f *fakeGroupHandlerUsecase) LeaveGroup(ctx context.Context, req domainGroup.LeaveGroupRequest) error {
	if _, err := f.state(ctx, req.GroupID); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.groups[testGroupDeviceFromCtx(ctx)], req.GroupID)
	return nil
}

func (f *fakeGroupHandlerUsecase) CreateGroup(ctx context.Context, req domainGroup.CreateGroupRequest) (string, error) {
	if strings.TrimSpace(req.Title) == "" {
		return "", errFakeGroup("title is required")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	dev := testGroupDeviceFromCtx(ctx)
	if f.groups[dev] == nil {
		f.groups[dev] = map[string]*fakeGroupHandlerState{}
	}
	f.groups[dev]["created-1@g.us"] = &fakeGroupHandlerState{jid: "created-1@g.us", name: req.Title, participants: req.Participants}
	return "created-1@g.us", nil
}

func (f *fakeGroupHandlerUsecase) GetGroupInfoFromLink(_ context.Context, req domainGroup.GetGroupInfoFromLinkRequest) (domainGroup.GetGroupInfoFromLinkResponse, error) {
	if strings.TrimSpace(req.Link) == "" {
		return domainGroup.GetGroupInfoFromLinkResponse{}, errFakeGroup("link is required")
	}
	return domainGroup.GetGroupInfoFromLinkResponse{GroupID: "999999999999-9999999999@g.us", Name: "Linked Group", ParticipantCount: 7}, nil
}

func (f *fakeGroupHandlerUsecase) GetGroupInviteLink(ctx context.Context, req domainGroup.GetGroupInviteLinkRequest) (domainGroup.GetGroupInviteLinkResponse, error) {
	if _, err := f.state(ctx, req.GroupID); err != nil {
		return domainGroup.GetGroupInviteLinkResponse{}, err
	}
	return domainGroup.GetGroupInviteLinkResponse{InviteLink: "https://chat.whatsapp.com/invite-x", GroupID: req.GroupID}, nil
}

func (f *fakeGroupHandlerUsecase) GroupInfo(ctx context.Context, req domainGroup.GroupInfoRequest) (domainGroup.GroupInfoResponse, error) {
	g, err := f.state(ctx, req.GroupID)
	if err != nil {
		return domainGroup.GroupInfoResponse{}, err
	}
	return domainGroup.GroupInfoResponse{
		JID: g.jid, Name: g.name,
		ParticipantCount: len(g.participants),
	}, nil
}

func (f *fakeGroupHandlerUsecase) ManageParticipant(ctx context.Context, req domainGroup.ParticipantRequest) ([]domainGroup.ParticipantStatus, error) {
	g, err := f.state(ctx, req.GroupID)
	if err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []domainGroup.ParticipantStatus{}
	for _, p := range req.Participants {
		switch req.Action {
		case "add":
			g.participants = append(g.participants, p)
		case "remove":
			kept := g.participants[:0]
			for _, q := range g.participants {
				if q != p {
					kept = append(kept, q)
				}
			}
			g.participants = kept
		}
		out = append(out, domainGroup.ParticipantStatus{Participant: p, Status: "success", Message: "Action success"})
	}
	return out, nil
}

func (f *fakeGroupHandlerUsecase) GetGroupParticipants(ctx context.Context, req domainGroup.GetGroupParticipantsRequest) (domainGroup.GetGroupParticipantsResponse, error) {
	g, err := f.state(ctx, req.GroupID)
	if err != nil {
		return domainGroup.GetGroupParticipantsResponse{}, err
	}
	resp := domainGroup.GetGroupParticipantsResponse{GroupID: g.jid, Name: g.name}
	for _, p := range g.participants {
		resp.Data = append(resp.Data, domainGroup.GroupParticipant{
			JID: p, PhoneNumber: strings.TrimSuffix(p, "@s.whatsapp.net"),
		})
	}
	return resp, nil
}

func (f *fakeGroupHandlerUsecase) GetGroupRequestParticipants(ctx context.Context, req domainGroup.GetGroupRequestParticipantsRequest) (domainGroup.GroupJoinRequestsResponse, error) {
	g, err := f.state(ctx, req.GroupID)
	if err != nil {
		return domainGroup.GroupJoinRequestsResponse{}, err
	}
	out := []domainGroup.GetGroupRequestParticipantsResponse{}
	for _, p := range g.requests {
		out = append(out, domainGroup.GetGroupRequestParticipantsResponse{
			JID: p, PhoneNumber: strings.TrimSuffix(p, "@s.whatsapp.net"),
		})
	}
	return domainGroup.GroupJoinRequestsResponse{Data: out}, nil
}

func (f *fakeGroupHandlerUsecase) ManageGroupRequestParticipants(ctx context.Context, req domainGroup.GroupRequestParticipantsRequest) ([]domainGroup.ParticipantStatus, error) {
	g, err := f.state(ctx, req.GroupID)
	if err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []domainGroup.ParticipantStatus{}
	for _, p := range req.Participants {
		kept := g.requests[:0]
		for _, q := range g.requests {
			if q != p {
				kept = append(kept, q)
			}
		}
		g.requests = kept
		out = append(out, domainGroup.ParticipantStatus{Participant: p, Status: "success", Message: "Action success"})
	}
	return out, nil
}

func (f *fakeGroupHandlerUsecase) SetGroupPhoto(ctx context.Context, req domainGroup.SetGroupPhotoRequest) (string, error) {
	if _, err := f.state(ctx, req.GroupID); err != nil {
		return "", err
	}
	if req.Photo == nil {
		return "", nil
	}
	return "pic-1", nil
}

func (f *fakeGroupHandlerUsecase) SetGroupName(ctx context.Context, req domainGroup.SetGroupNameRequest) error {
	g, err := f.state(ctx, req.GroupID)
	if err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	g.name = req.Name
	return nil
}

func (f *fakeGroupHandlerUsecase) SetGroupLocked(_ context.Context, _ domainGroup.SetGroupLockedRequest) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mutations++
	return nil
}

func (f *fakeGroupHandlerUsecase) SetGroupAnnounce(_ context.Context, _ domainGroup.SetGroupAnnounceRequest) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mutations++
	return nil
}

func (f *fakeGroupHandlerUsecase) SetGroupMemberAddMode(_ context.Context, _ domainGroup.SetGroupMemberAddModeRequest) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mutations++
	return nil
}

func (f *fakeGroupHandlerUsecase) SetGroupJoinApproval(_ context.Context, _ domainGroup.SetGroupJoinApprovalRequest) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mutations++
	return nil
}

func (f *fakeGroupHandlerUsecase) SetGroupTopic(ctx context.Context, req domainGroup.SetGroupTopicRequest) error {
	if _, err := f.state(ctx, req.GroupID); err != nil {
		return err
	}
	return nil
}

// testGroupsApp mounts auth + group routes like registerLiteAPI does.
func testGroupsApp(st *store.Store) *fiber.App {
	app, _ := testGroupsAppWithFake(st)
	return app
}

func testGroupsAppWithFake(st *store.Store) (*fiber.App, *fakeGroupHandlerUsecase) {
	auth := service.NewAuthService(st, service.NewTenantService(st))
	tenants := service.NewTenantService(st)
	gateways := service.NewGatewayService(st)
	devices := service.NewDeviceService(st, tenants, newFakeGroupDeviceUsecase(), gateways)
	fake := newFakeGroupHandlerUsecase()
	groups := service.NewGroupService(st, devices, fake, fake, testGroupDeviceCtx)
	app := fiber.New()
	api := app.Group("/api")
	handler.RegisterAuthRoutes(api, auth)
	authed := api.Group("", auth.RequireAuth)
	handler.RegisterGroupRoutes(authed, groups)
	return app, fake
}

const groupAlphaHTTPJID = "111111111111-1111111111@g.us"

func TestGroupRoutesRequireAuth(t *testing.T) {
	st := openTestStore(t)
	app := testGroupsApp(st)

	paths := []struct{ method, path string }{
		{"GET", "/api/unified/groups"},
		{"GET", "/api/unified/groups/unread"},
		{"POST", "/api/unified/groups/dev-a/" + groupAlphaHTTPJID + "/read"},
		{"GET", "/api/devices/dev-a/groups"},
		{"POST", "/api/devices/dev-a/groups"},
		{"POST", "/api/devices/dev-a/groups/join-with-link"},
		{"GET", "/api/devices/dev-a/groups/info-from-link?link=https://chat.whatsapp.com/x"},
		{"GET", "/api/devices/dev-a/groups/info?group_id=" + groupAlphaHTTPJID},
		{"POST", "/api/devices/dev-a/groups/leave"},
		{"GET", "/api/devices/dev-a/groups/participants?group_id=" + groupAlphaHTTPJID},
		{"GET", "/api/devices/dev-a/groups/participants/export?group_id=" + groupAlphaHTTPJID},
		{"POST", "/api/devices/dev-a/groups/participants/add"},
		{"GET", "/api/devices/dev-a/groups/participant-requests?group_id=" + groupAlphaHTTPJID},
		{"POST", "/api/devices/dev-a/groups/participant-requests/approve"},
		{"POST", "/api/devices/dev-a/groups/name"},
		{"POST", "/api/devices/dev-a/groups/topic"},
		{"POST", "/api/devices/dev-a/groups/locked"},
		{"POST", "/api/devices/dev-a/groups/announce"},
		{"POST", "/api/devices/dev-a/groups/member-add-mode"},
		{"POST", "/api/devices/dev-a/groups/join-approval"},
		{"GET", "/api/devices/dev-a/groups/invite-link?group_id=" + groupAlphaHTTPJID},
		{"POST", "/api/devices/dev-a/groups/photo"},
	}
	for _, p := range paths {
		status, _, _ := doReq(t, app, p.method, p.path, nil, "")
		require.Equal(t, http.StatusUnauthorized, status, "%s %s", p.method, p.path)
	}
}

func TestGroupListHTTP(t *testing.T) {
	st := openTestStore(t)
	app := testGroupsApp(st)
	mustTenantAdminHTTP(t, st, "Groups HTTP Co", "groups-http-admin", nil)
	token := loginAs(t, app, "groups-http-admin", "password123")
	admin, err := st.GetUserByUsername(context.Background(), "groups-http-admin")
	require.NoError(t, err)
	require.NotNil(t, admin.TenantID)
	require.NoError(t, st.MapDevice(context.Background(), "dev-a", *admin.TenantID, ""))

	status, body, _ := doReq(t, app, "GET", "/api/devices/dev-a/groups", nil, token)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	require.Equal(t, "SUCCESS", body["code"])
	list, _ := body["results"].([]any)
	require.Len(t, list, 1)
	first, _ := list[0].(map[string]any)
	require.Equal(t, groupAlphaHTTPJID, first["JID"])
	require.Equal(t, "Alpha Group", first["Name"])
	require.Equal(t, float64(2), first["ParticipantCount"])
}

func TestGroupCreateHTTP(t *testing.T) {
	st := openTestStore(t)
	app := testGroupsApp(st)
	mustTenantAdminHTTP(t, st, "Groups Create Co", "groups-create-admin", nil)
	token := loginAs(t, app, "groups-create-admin", "password123")
	admin, err := st.GetUserByUsername(context.Background(), "groups-create-admin")
	require.NoError(t, err)
	require.NotNil(t, admin.TenantID)
	require.NoError(t, st.MapDevice(context.Background(), "dev-a", *admin.TenantID, ""))

	status, body, _ := doReq(t, app, "POST", "/api/devices/dev-a/groups",
		map[string]any{"title": "New Group", "participants": []string{"966500000001@s.whatsapp.net"}}, token)
	require.Equal(t, http.StatusCreated, status, "body: %v", body)
	results, _ := body["results"].(map[string]any)
	require.Equal(t, "created-1@g.us", results["group_id"])

	// Empty title → 400.
	status, body, _ = doReq(t, app, "POST", "/api/devices/dev-a/groups",
		map[string]any{"title": "  "}, token)
	require.Equal(t, http.StatusBadRequest, status, "body: %v", body)
	require.Equal(t, "VALIDATION_ERROR", body["code"])
}

func TestGroupParticipantsHTTP(t *testing.T) {
	st := openTestStore(t)
	app := testGroupsApp(st)
	mustTenantAdminHTTP(t, st, "Groups Parts Co", "groups-parts-admin", nil)
	token := loginAs(t, app, "groups-parts-admin", "password123")
	admin, err := st.GetUserByUsername(context.Background(), "groups-parts-admin")
	require.NoError(t, err)
	require.NotNil(t, admin.TenantID)
	require.NoError(t, st.MapDevice(context.Background(), "dev-a", *admin.TenantID, ""))

	status, body, _ := doReq(t, app, "GET",
		"/api/devices/dev-a/groups/participants?group_id="+groupAlphaHTTPJID, nil, token)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	results, _ := body["results"].(map[string]any)
	require.Equal(t, groupAlphaHTTPJID, results["group_id"])
	parts, _ := results["participants"].([]any)
	require.Len(t, parts, 2)

	// Add a participant.
	status, body, _ = doReq(t, app, "POST", "/api/devices/dev-a/groups/participants/add",
		map[string]any{"group_id": groupAlphaHTTPJID, "participants": []string{"966500000003@s.whatsapp.net"}}, token)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	statuses, _ := body["results"].([]any)
	require.Len(t, statuses, 1)

	// Unknown action → 400.
	status, body, _ = doReq(t, app, "POST", "/api/devices/dev-a/groups/participants/explode",
		map[string]any{"group_id": groupAlphaHTTPJID, "participants": []string{"966500000003@s.whatsapp.net"}}, token)
	require.Equal(t, http.StatusBadRequest, status, "body: %v", body)

	// Export is a CSV download.
	status, raw, headers := doReqRaw(t, app, "GET",
		"/api/devices/dev-a/groups/participants/export?group_id="+groupAlphaHTTPJID, token)
	require.Equal(t, http.StatusOK, status)
	require.Contains(t, headers.Get("Content-Type"), "text/csv")
	require.Contains(t, headers.Get("Content-Disposition"), "participants.csv")
	require.Contains(t, string(raw), "participant_jid,phone_number,lid,display_name,role")
	require.Contains(t, string(raw), "966500000001@s.whatsapp.net")
}

func TestGroupParticipantRequestsHTTP(t *testing.T) {
	st := openTestStore(t)
	app := testGroupsApp(st)
	mustTenantAdminHTTP(t, st, "Groups Reqs Co", "groups-reqs-admin", nil)
	token := loginAs(t, app, "groups-reqs-admin", "password123")
	admin, err := st.GetUserByUsername(context.Background(), "groups-reqs-admin")
	require.NoError(t, err)
	require.NotNil(t, admin.TenantID)
	require.NoError(t, st.MapDevice(context.Background(), "dev-a", *admin.TenantID, ""))

	status, body, _ := doReq(t, app, "GET",
		"/api/devices/dev-a/groups/participant-requests?group_id="+groupAlphaHTTPJID, nil, token)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	reqs, _ := body["results"].([]any)
	require.Len(t, reqs, 1)

	status, body, _ = doReq(t, app, "POST", "/api/devices/dev-a/groups/participant-requests/approve",
		map[string]any{"group_id": groupAlphaHTTPJID, "participants": []string{"966500000009@s.whatsapp.net"}}, token)
	require.Equal(t, http.StatusOK, status, "body: %v", body)

	status, body, _ = doReq(t, app, "GET",
		"/api/devices/dev-a/groups/participant-requests?group_id="+groupAlphaHTTPJID, nil, token)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	reqs, _ = body["results"].([]any)
	require.Empty(t, reqs)

	// Unknown decision → 400.
	status, body, _ = doReq(t, app, "POST", "/api/devices/dev-a/groups/participant-requests/maybe",
		map[string]any{"group_id": groupAlphaHTTPJID, "participants": []string{"966500000009@s.whatsapp.net"}}, token)
	require.Equal(t, http.StatusBadRequest, status, "body: %v", body)
}

func TestGroupForbiddenWithoutPermission(t *testing.T) {
	st := openTestStore(t)
	app := testGroupsApp(st)
	mustTenantAdminHTTP(t, st, "Groups 403 Co", "groups-403-admin", nil)
	adminToken := loginAs(t, app, "groups-403-admin", "password123")
	admin, err := st.GetUserByUsername(context.Background(), "groups-403-admin")
	require.NoError(t, err)
	require.NotNil(t, admin.TenantID)
	require.NoError(t, st.MapDevice(context.Background(), "dev-a", *admin.TenantID, ""))

	// Read-only role: reads pass, writes/manages fail.
	agentToken := mustLimitedToken(t, app, st, adminToken, "groups-reader", "groups-403-agent", []string{"groups:read"})
	status, _, _ := doReq(t, app, "GET", "/api/devices/dev-a/groups", nil, agentToken)
	require.Equal(t, http.StatusOK, status)
	for _, p := range []struct{ method, path string }{
		{"POST", "/api/devices/dev-a/groups"},
		{"POST", "/api/devices/dev-a/groups/leave"},
		{"POST", "/api/devices/dev-a/groups/name"},
		{"POST", "/api/devices/dev-a/groups/photo"},
	} {
		status, body, _ := doReq(t, app, p.method, p.path, map[string]any{"group_id": groupAlphaHTTPJID}, agentToken)
		require.Equal(t, http.StatusForbidden, status, "%s %s body: %v", p.method, p.path, body)
	}

	// Invite-link reset needs groups:manage even for a reader.
	status, body, _ := doReq(t, app, "GET",
		"/api/devices/dev-a/groups/invite-link?group_id="+groupAlphaHTTPJID+"&reset=true", nil, agentToken)
	require.Equal(t, http.StatusForbidden, status, "body: %v", body)
	status, _, _ = doReq(t, app, "GET",
		"/api/devices/dev-a/groups/invite-link?group_id="+groupAlphaHTTPJID, nil, agentToken)
	require.Equal(t, http.StatusOK, status)

	// With groups:manage the reset passes.
	manageToken := mustLimitedToken(t, app, st, adminToken, "groups-manager", "groups-403-manager",
		[]string{"groups:read", "groups:manage"})
	status, body, _ = doReq(t, app, "GET",
		"/api/devices/dev-a/groups/invite-link?group_id="+groupAlphaHTTPJID+"&reset=true", nil, manageToken)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
}

func TestGroupCrossTenantHTTP404(t *testing.T) {
	st := openTestStore(t)
	app := testGroupsApp(st)
	mustTenantAdminHTTP(t, st, "Groups A Co", "groups-a-admin", nil)
	mustTenantAdminHTTP(t, st, "Groups B Co", "groups-b-admin", nil)
	tokenA := loginAs(t, app, "groups-a-admin", "password123")
	adminB, err := st.GetUserByUsername(context.Background(), "groups-b-admin")
	require.NoError(t, err)
	require.NotNil(t, adminB.TenantID)
	// The device belongs to tenant B.
	require.NoError(t, st.MapDevice(context.Background(), "dev-a", *adminB.TenantID, ""))

	status, body, _ := doReq(t, app, "GET", "/api/devices/dev-a/groups", nil, tokenA)
	require.Equal(t, http.StatusNotFound, status, "body: %v", body)
	status, _, _ = doReq(t, app, "POST", "/api/devices/dev-a/groups",
		map[string]any{"title": "Sneaky"}, tokenA)
	require.Equal(t, http.StatusNotFound, status)
}

func TestGroupUnifiedHTTP(t *testing.T) {
	st := openTestStore(t)
	app := testGroupsApp(st)
	mustTenantAdminHTTP(t, st, "Groups Unified Co", "groups-unified-admin", nil)
	token := loginAs(t, app, "groups-unified-admin", "password123")
	admin, err := st.GetUserByUsername(context.Background(), "groups-unified-admin")
	require.NoError(t, err)
	require.NotNil(t, admin.TenantID)
	require.NoError(t, st.MapDevice(context.Background(), "dev-a", *admin.TenantID, ""))

	status, body, _ := doReq(t, app, "GET", "/api/unified/groups", nil, token)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	results, _ := body["results"].(map[string]any)
	require.Equal(t, float64(1), results["groups_count"])
	require.Equal(t, float64(0), results["newsletters_count"])
	items, _ := results["items"].([]any)
	require.Len(t, items, 1)
	item, _ := items[0].(map[string]any)
	require.Equal(t, "group", item["kind"])
	require.Equal(t, groupAlphaHTTPJID, item["jid"])

	status, body, _ = doReq(t, app, "GET", "/api/unified/groups/unread", nil, token)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	results, _ = body["results"].(map[string]any)
	require.Equal(t, float64(0), results["total_unread"])

	status, body, _ = doReq(t, app, "POST",
		"/api/unified/groups/dev-a/"+groupAlphaHTTPJID+"/read", nil, token)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	results, _ = body["results"].(map[string]any)
	require.Equal(t, groupAlphaHTTPJID, results["chat_jid"])
	require.NotNil(t, results["last_read_seq"])

	// A non-group JID is 400.
	status, body, _ = doReq(t, app, "POST",
		"/api/unified/groups/dev-a/111@s.whatsapp.net/read", nil, token)
	require.Equal(t, http.StatusBadRequest, status, "body: %v", body)
}

func TestGroupPhotoHTTP(t *testing.T) {
	st := openTestStore(t)
	app := testGroupsApp(st)
	mustTenantAdminHTTP(t, st, "Groups Photo Co", "groups-photo-admin", nil)
	token := loginAs(t, app, "groups-photo-admin", "password123")
	admin, err := st.GetUserByUsername(context.Background(), "groups-photo-admin")
	require.NoError(t, err)
	require.NotNil(t, admin.TenantID)
	require.NoError(t, st.MapDevice(context.Background(), "dev-a", *admin.TenantID, ""))

	// Valid base64 PNG (1x1).
	png := base64.StdEncoding.EncodeToString([]byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a})
	status, body, _ := doReq(t, app, "POST", "/api/devices/dev-a/groups/photo",
		map[string]any{
			"group_id": groupAlphaHTTPJID, "filename": "pic.png",
			"mimeType": "image/png", "dataBase64": png,
		}, token)
	require.Equal(t, http.StatusOK, status, "body: %v", body)
	results, _ := body["results"].(map[string]any)
	require.Equal(t, "pic-1", results["picture_id"])

	// Unsupported mime → 400.
	status, body, _ = doReq(t, app, "POST", "/api/devices/dev-a/groups/photo",
		map[string]any{
			"group_id": groupAlphaHTTPJID, "filename": "pic.svg",
			"mimeType": "image/svg+xml", "dataBase64": png,
		}, token)
	require.Equal(t, http.StatusBadRequest, status, "body: %v", body)
	require.Equal(t, "VALIDATION_ERROR", body["code"])

	// Bad base64 → 400.
	status, body, _ = doReq(t, app, "POST", "/api/devices/dev-a/groups/photo",
		map[string]any{
			"group_id": groupAlphaHTTPJID, "filename": "pic.png",
			"mimeType": "image/png", "dataBase64": "!!!not-base64!!!",
		}, token)
	require.Equal(t, http.StatusBadRequest, status, "body: %v", body)
}

// S3: the UI percent-encodes :deviceId/:jid (encodeURIComponent), so
// %40 paths must resolve like literal-@ paths. Before the fix the
// groups handler read both params raw: the encoded device 404ed and
// group mark-read 400ed ("invalid group id" — %40g.us is not @g.us).
func TestGroupEncodedDeviceAndMarkReadHTTP(t *testing.T) {
	st := openTestStore(t)
	app := testGroupsApp(st)
	mustTenantAdminHTTP(t, st, "Groups Encoded Co", "groups-encoded-admin", nil)
	token := loginAs(t, app, "groups-encoded-admin", "password123")
	admin, err := st.GetUserByUsername(context.Background(), "groups-encoded-admin")
	require.NoError(t, err)
	require.NotNil(t, admin.TenantID)
	require.NoError(t, st.MapDevice(context.Background(), "dev-a", *admin.TenantID, ""))

	encDevice := "111111111111%40s.whatsapp.net"
	encGroup := "111111111111-1111111111%40g.us"
	status, body, _ := doReq(t, app, "POST",
		"/api/unified/groups/"+encDevice+"/"+encGroup+"/read", nil, token)
	require.Equal(t, http.StatusOK, status, "encoded mark-read body: %v", body)
	results, _ := body["results"].(map[string]any)
	require.Equal(t, groupAlphaHTTPJID, results["chat_jid"])

	status, body, _ = doReq(t, app, "GET", "/api/devices/"+encDevice+"/groups", nil, token)
	require.Equal(t, http.StatusOK, status, "encoded deviceId list body: %v", body)
	list, _ := body["results"].([]any)
	require.Len(t, list, 1)
}

// Instinct #219 partial: a malformed JSON body must halt the handler
// with 400 and invoke NO mutation (decodeJSON used to write 400 then
// return nil, letting the zero-value request proceed).
func TestGroupSettingsInvalidJSONNoMutation(t *testing.T) {
	st := openTestStore(t)
	app, fake := testGroupsAppWithFake(st)
	mustTenantAdminHTTP(t, st, "Groups JSON Co", "groups-json-admin", nil)
	token := loginAs(t, app, "groups-json-admin", "password123")
	admin, err := st.GetUserByUsername(context.Background(), "groups-json-admin")
	require.NoError(t, err)
	require.NotNil(t, admin.TenantID)
	require.NoError(t, st.MapDevice(context.Background(), "dev-a", *admin.TenantID, ""))

	for _, path := range []string{
		"/api/devices/dev-a/groups/locked",
		"/api/devices/dev-a/groups/announce",
		"/api/devices/dev-a/groups/member-add-mode",
		"/api/devices/dev-a/groups/join-approval",
	} {
		req := httptest.NewRequest("POST", path, strings.NewReader(`{"group_id":`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := app.Test(req)
		require.NoError(t, err)
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		require.Equal(t, http.StatusBadRequest, resp.StatusCode, "%s body: %s", path, raw)
		require.Contains(t, string(raw), "VALIDATION_ERROR", path)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	require.Zero(t, fake.mutations, "rejected JSON must not reach the usecase")

	// Bad group JID is the same 400 on the embedded path, no mutation.
	status, body, _ := doReq(t, app, "POST", "/api/devices/dev-a/groups/member-add-mode",
		map[string]any{"group_id": "111@s.whatsapp.net", "member_add_mode": "admin_add"}, token)
	require.Equal(t, http.StatusBadRequest, status, "body: %v", body)
	require.Zero(t, fake.mutations)
}
