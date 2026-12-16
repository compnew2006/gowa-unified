package service_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	domainDevice "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/device"
	domainGroup "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/group"
	domainUser "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/user"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	pkgError "github.com/aldinokemal/go-whatsapp-web-multidevice/pkg/error"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
	"go.mau.fi/whatsmeow/types"
)

// Groups (PR11): Lite's group surface (Gowa-Lite @ 0814ff8,
// server/routes/groups.ts + server/services/group-operations.ts +
// server/services/group-directory.ts + server/services/group-directory-handlers.ts),
// delegated to GOWA's group usecase (embedded) or the remote gateway's
// /group/* REST endpoints (remote). Tenancy is the device→tenant
// mapping (PR2): a group on another tenant's device is 404.
//
// Verified Lite semantics:
// - list: GET /user/my/groups per device; ParticipantCount is
//   max(explicit count, len(Participants)) (resolveGroupMemberCount).
// - create: title required; participants are strings only.
// - participant actions: add/remove/promote/demote; requests:
//   approve/reject only; both require group_id + >= 1 participant.
// - invite-link reset=true requires groups:manage (403 otherwise —
//   enforced at the HTTP layer; see handler tests).
// - unified list: one entry per group JID (lowercased) across the
//   caller's devices; same JID on two devices merges accounts,
//   participant_count = max, unread summed; a failing device lands in
//   device_errors, never fails the directory; newsletters are NOT in
//   this PR (no PR owns misc/newsletters — newsletters_count is 0).
// - unread: cached_messages seq-based counts (same store as inbox);
//   mark-read writes the read state (no group-existence check, Lite
//   markGroupRead) and returns the global max cached seq.
// - photo: JSON base64 upload (filename/mimeType/dataBase64), mime in
//   jpeg/jpg/png/webp/gif, decoded size 1..5 MiB; no photo = remove.
//
// Hand-computed seed:
// - Tenant A, dev-a ("" conn): Alpha "111111111111-1111111111@g.us"
//   (3 participants, unread 2: 3 inbound candidates, read seq 1),
//   Beta "222222222222-2222222222@g.us" (1 participant, unread 1:
//   1 inbound, no read row). Alpha has 1 pending join request.
// - Tenant B, dev-b: Gamma "333333333333-3333333333@g.us".
// - Remote gw-1, remote-1 (tenant A): Remote "444444444444-4444444444@g.us".

const (
	groupAlphaJID  = "111111111111-1111111111@g.us"
	groupBetaJID   = "222222222222-2222222222@g.us"
	groupGammaJID  = "333333333333-3333333333@g.us"
	groupRemoteJID = "444444444444-4444444444@g.us"
	groupDevAID    = "dev-a"
	groupDevAJID   = "111111111111@s.whatsapp.net"
	groupDevBID    = "dev-b"
	groupDevBJID   = "222222222222@s.whatsapp.net"
)

// groupTestDeviceKey carries the resolved device (slot id for embedded,
// gateway id for remote) into the fakes, mirroring what the real
// EmbeddedDeviceContext does (whatsapp.ContextWithDevice).
type groupTestDeviceKey struct{}

func groupTestDeviceCtx(ctx context.Context, deviceID string) (context.Context, error) {
	return context.WithValue(ctx, groupTestDeviceKey{}, deviceID), nil
}

func groupTestDeviceFromCtx(ctx context.Context) string {
	if v, ok := ctx.Value(groupTestDeviceKey{}).(string); ok {
		return v
	}
	return ""
}

// fakeGroupState is one in-memory group for the fake usecase.
type fakeGroupState struct {
	jid          string
	name         string
	topic        string
	locked       bool
	announce     bool
	memberAddMode string
	joinApproval bool
	participants []string // phone JIDs, e.g. 966500000001@s.whatsapp.net
	requests     []string // pending join-request phone JIDs
	pictureID    string
}

// fakeGroupUsecase is an in-memory LiteGroupUsecase: no whatsmeow, no
// network. Groups live per device id (the ctx device key).
type fakeGroupUsecase struct {
	mu        sync.Mutex
	groups    map[string]map[string]*fakeGroupState // device -> jid -> group
	seq       int
	engineErr error
}

func newFakeGroupUsecase() *fakeGroupUsecase {
	return &fakeGroupUsecase{groups: map[string]map[string]*fakeGroupState{}}
}

func (f *fakeGroupUsecase) seed(deviceID, jid, name, topic string, participants, requests []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.groups[deviceID] == nil {
		f.groups[deviceID] = map[string]*fakeGroupState{}
	}
	f.groups[deviceID][jid] = &fakeGroupState{
		jid: jid, name: name, topic: topic,
		participants: append([]string{}, participants...),
		requests:     append([]string{}, requests...),
	}
}

func (f *fakeGroupUsecase) group(ctx context.Context, jid string) (*fakeGroupState, error) {
	dev := groupTestDeviceFromCtx(ctx)
	f.mu.Lock()
	defer f.mu.Unlock()
	if g, ok := f.groups[dev][jid]; ok {
		return g, nil
	}
	return nil, fmt.Errorf("group %s not found on device %s", jid, dev)
}

func (f *fakeGroupUsecase) JoinGroupWithLink(ctx context.Context, req domainGroup.JoinGroupWithLinkRequest) (string, error) {
	if strings.TrimSpace(req.Link) == "" {
		return "", fmt.Errorf("link is required")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seq++
	jid := fmt.Sprintf("joined-%d@g.us", f.seq)
	dev := groupTestDeviceFromCtx(ctx)
	if f.groups[dev] == nil {
		f.groups[dev] = map[string]*fakeGroupState{}
	}
	f.groups[dev][jid] = &fakeGroupState{jid: jid, name: "Joined Group"}
	return jid, nil
}

func (f *fakeGroupUsecase) LeaveGroup(ctx context.Context, req domainGroup.LeaveGroupRequest) error {
	g, err := f.group(ctx, req.GroupID)
	if err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.groups[groupTestDeviceFromCtx(ctx)], g.jid)
	return nil
}

func (f *fakeGroupUsecase) CreateGroup(ctx context.Context, req domainGroup.CreateGroupRequest) (string, error) {
	if strings.TrimSpace(req.Title) == "" {
		return "", fmt.Errorf("title is required")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seq++
	jid := fmt.Sprintf("created-%d@g.us", f.seq)
	dev := groupTestDeviceFromCtx(ctx)
	if f.groups[dev] == nil {
		f.groups[dev] = map[string]*fakeGroupState{}
	}
	f.groups[dev][jid] = &fakeGroupState{jid: jid, name: req.Title, participants: append([]string{}, req.Participants...)}
	return jid, nil
}

func (f *fakeGroupUsecase) GetGroupInfoFromLink(ctx context.Context, req domainGroup.GetGroupInfoFromLinkRequest) (domainGroup.GetGroupInfoFromLinkResponse, error) {
	if strings.TrimSpace(req.Link) == "" {
		return domainGroup.GetGroupInfoFromLinkResponse{}, fmt.Errorf("link is required")
	}
	return domainGroup.GetGroupInfoFromLinkResponse{
		GroupID: "999999999999-9999999999@g.us", Name: "Linked Group",
		Topic: "linked topic", ParticipantCount: 7,
		CreatedAt: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC),
	}, nil
}

func (f *fakeGroupUsecase) GetGroupInviteLink(ctx context.Context, req domainGroup.GetGroupInviteLinkRequest) (domainGroup.GetGroupInviteLinkResponse, error) {
	if _, err := f.group(ctx, req.GroupID); err != nil {
		return domainGroup.GetGroupInviteLinkResponse{}, err
	}
	link := "https://chat.whatsapp.com/invite-" + req.GroupID
	if req.Reset {
		link += "-reset"
	}
	return domainGroup.GetGroupInviteLinkResponse{InviteLink: link, GroupID: req.GroupID}, nil
}

func (f *fakeGroupUsecase) GroupInfo(ctx context.Context, req domainGroup.GroupInfoRequest) (domainGroup.GroupInfoResponse, error) {
	g, err := f.group(ctx, req.GroupID)
	if err != nil {
		return domainGroup.GroupInfoResponse{}, err
	}
	return domainGroup.GroupInfoResponse{
		JID:              g.jid,
		Name:             g.name,
		Topic:            g.topic,
		IsLocked:         g.locked,
		IsAnnounce:       g.announce,
		ParticipantCount: len(g.participants),
	}, nil
}

func (f *fakeGroupUsecase) ManageParticipant(ctx context.Context, req domainGroup.ParticipantRequest) ([]domainGroup.ParticipantStatus, error) {
	if f.engineErr != nil {
		return nil, f.engineErr
	}
	g, err := f.group(ctx, req.GroupID)
	if err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]domainGroup.ParticipantStatus, 0, len(req.Participants))
	for _, p := range req.Participants {
		switch req.Action {
		case "add", "promote":
			if !containsStr(g.participants, p) {
				g.participants = append(g.participants, p)
			}
		case "remove", "demote":
			g.participants = removeStr(g.participants, p)
		default:
			return nil, fmt.Errorf("unknown participant action %q", req.Action)
		}
		out = append(out, domainGroup.ParticipantStatus{Participant: p, Status: "success", Message: "Action success"})
	}
	return out, nil
}

func (f *fakeGroupUsecase) GetGroupParticipants(ctx context.Context, req domainGroup.GetGroupParticipantsRequest) (domainGroup.GetGroupParticipantsResponse, error) {
	g, err := f.group(ctx, req.GroupID)
	if err != nil {
		return domainGroup.GetGroupParticipantsResponse{}, err
	}
	resp := domainGroup.GetGroupParticipantsResponse{GroupID: g.jid, Name: g.name}
	for _, p := range g.participants {
		resp.Data = append(resp.Data, domainGroup.GroupParticipant{
			JID: p, PhoneNumber: strings.TrimSuffix(p, "@s.whatsapp.net"), DisplayName: "Member " + p,
		})
	}
	return resp, nil
}

func (f *fakeGroupUsecase) GetGroupRequestParticipants(ctx context.Context, req domainGroup.GetGroupRequestParticipantsRequest) (domainGroup.GroupJoinRequestsResponse, error) {
	g, err := f.group(ctx, req.GroupID)
	if err != nil {
		return domainGroup.GroupJoinRequestsResponse{}, err
	}
	out := make([]domainGroup.GetGroupRequestParticipantsResponse, 0, len(g.requests))
	for _, p := range g.requests {
		out = append(out, domainGroup.GetGroupRequestParticipantsResponse{
			JID: p, PhoneNumber: strings.TrimSuffix(p, "@s.whatsapp.net"),
			DisplayName: "Requester " + p,
			RequestedAt: time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC),
		})
	}
	return domainGroup.GroupJoinRequestsResponse{Data: out}, nil
}

func (f *fakeGroupUsecase) ManageGroupRequestParticipants(ctx context.Context, req domainGroup.GroupRequestParticipantsRequest) ([]domainGroup.ParticipantStatus, error) {
	g, err := f.group(ctx, req.GroupID)
	if err != nil {
		return nil, err
	}
	if req.Action != "approve" && req.Action != "reject" {
		return nil, fmt.Errorf("unknown request decision %q", req.Action)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]domainGroup.ParticipantStatus, 0, len(req.Participants))
	for _, p := range req.Participants {
		g.requests = removeStr(g.requests, p)
		if req.Action == "approve" && !containsStr(g.participants, p) {
			g.participants = append(g.participants, p)
		}
		out = append(out, domainGroup.ParticipantStatus{
			Participant: p, Status: "success",
			Message: fmt.Sprintf("Action %s success", req.Action),
		})
	}
	return out, nil
}

func (f *fakeGroupUsecase) SetGroupPhoto(ctx context.Context, req domainGroup.SetGroupPhotoRequest) (string, error) {
	if f.engineErr != nil {
		return "", f.engineErr
	}
	g, err := f.group(ctx, req.GroupID)
	if err != nil {
		return "", err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if req.Photo == nil {
		g.pictureID = ""
		return "", nil
	}
	g.pictureID = "pic-1"
	return "pic-1", nil
}

func (f *fakeGroupUsecase) SetGroupName(ctx context.Context, req domainGroup.SetGroupNameRequest) error {
	g, err := f.group(ctx, req.GroupID)
	if err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	g.name = req.Name
	return nil
}

func (f *fakeGroupUsecase) SetGroupLocked(ctx context.Context, req domainGroup.SetGroupLockedRequest) error {
	g, err := f.group(ctx, req.GroupID)
	if err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	g.locked = req.Locked
	return nil
}

func (f *fakeGroupUsecase) SetGroupAnnounce(ctx context.Context, req domainGroup.SetGroupAnnounceRequest) error {
	g, err := f.group(ctx, req.GroupID)
	if err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	g.announce = req.Announce
	return nil
}

func (f *fakeGroupUsecase) SetGroupMemberAddMode(ctx context.Context, req domainGroup.SetGroupMemberAddModeRequest) error {
	g, err := f.group(ctx, req.GroupID)
	if err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	g.memberAddMode = req.MemberAddMode
	return nil
}

func (f *fakeGroupUsecase) SetGroupJoinApproval(ctx context.Context, req domainGroup.SetGroupJoinApprovalRequest) error {
	g, err := f.group(ctx, req.GroupID)
	if err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	g.joinApproval = req.JoinApproval != nil && *req.JoinApproval
	return nil
}

func (f *fakeGroupUsecase) SetGroupTopic(ctx context.Context, req domainGroup.SetGroupTopicRequest) error {
	g, err := f.group(ctx, req.GroupID)
	if err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	g.topic = req.Topic
	return nil
}

func mustParseJID(s string) types.JID {
	jid, err := types.ParseJID(s)
	if err != nil {
		panic(err)
	}
	return jid
}

func containsStr(list []string, v string) bool {
	for _, s := range list {
		if s == v {
			return true
		}
	}
	return false
}

func removeStr(list []string, v string) []string {
	out := list[:0]
	for _, s := range list {
		if s != v {
			out = append(out, s)
		}
	}
	return out
}

// fakeGroupLister is an in-memory LiteGroupLister: MyListGroups per
// device id (the ctx device key), as types.GroupInfo values — the
// shape GOWA's user usecase returns.
type fakeGroupLister struct {
	mu     sync.Mutex
	groups map[string][]types.GroupInfo // device -> groups
	errs   map[string]error
}

func newFakeGroupLister() *fakeGroupLister {
	return &fakeGroupLister{groups: map[string][]types.GroupInfo{}, errs: map[string]error{}}
}

func (f *fakeGroupLister) seed(deviceID string, groups ...types.GroupInfo) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.groups[deviceID] = append(f.groups[deviceID], groups...)
}

// set replaces the whole list for a device (used to re-seed a
// first-seen device with an empty group name for the merge tests).
func (f *fakeGroupLister) set(deviceID string, groups ...types.GroupInfo) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.groups[deviceID] = append([]types.GroupInfo{}, groups...)
}

func (f *fakeGroupLister) fail(deviceID string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.errs[deviceID] = err
}

func (f *fakeGroupLister) MyListGroups(ctx context.Context, _ domainUser.MyListGroupsRequest) (domainUser.MyListGroupsResponse, error) {
	dev := groupTestDeviceFromCtx(ctx)
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.errs[dev]; err != nil {
		return domainUser.MyListGroupsResponse{}, err
	}
	out := make([]domainUser.GroupSummary, 0, len(f.groups[dev]))
	for _, g := range f.groups[dev] {
		out = append(out, domainUser.GroupSummary{
			JID: g.JID.String(), Name: g.Name,
			ParticipantCount: g.ParticipantCount, CreatedAt: g.GroupCreated,
		})
	}
	return domainUser.MyListGroupsResponse{Data: out}, nil
}

func testGroupInfo(jid, name, topic string, count int, participants ...types.GroupParticipant) types.GroupInfo {
	return types.GroupInfo{
		JID:              mustParseJID(jid),
		GroupName:        types.GroupName{Name: name},
		GroupTopic:       types.GroupTopic{Topic: topic},
		ParticipantCount: count,
		Participants:     participants,
	}
}

// groupsFixture seeds two tenants, their devices, and the fakes.
// Returns the service + tenant contexts + the tenant rows.
func groupsFixture(t *testing.T, st *store.Store) (*service.GroupService, context.Context, context.Context, *store.User, *store.Tenant, *store.Tenant) {
	svc, ctxA, ctxB, adminA, tenantA, tenantB, _ := groupsFixtureWithLister(t, st)
	return svc, ctxA, ctxB, adminA, tenantA, tenantB
}

// groupsFixtureWithLister is groupsFixture plus the fake lister, so
// merge tests can re-seed a first-seen device's groups.
func groupsFixtureWithLister(t *testing.T, st *store.Store) (*service.GroupService, context.Context, context.Context, *store.User, *store.Tenant, *store.Tenant, *fakeGroupLister) {
	svc, ctxA, ctxB, adminA, tenantA, tenantB, lister, _ := groupsFixtureFull(t, st)
	return svc, ctxA, ctxB, adminA, tenantA, tenantB, lister
}

func groupsFixtureFull(t *testing.T, st *store.Store) (*service.GroupService, context.Context, context.Context, *store.User, *store.Tenant, *store.Tenant, *fakeGroupLister, *fakeGroupUsecase) {
	t.Helper()
	ctx := context.Background()
	tenants := service.NewTenantService(st)
	plan := mustPlan(t, st, 0, 0, 0)
	tenantA, adminA, err := tenants.CreateTenantWithAdmin(
		ctx, "Groups Co A", plan.ID, nil, "groups-admin-a", "pw123456", "Groups Admin A")
	require.NoError(t, err)
	tenantB, _, err := tenants.CreateTenantWithAdmin(
		ctx, "Groups Co B", plan.ID, nil, "groups-admin-b", "pw123456", "Groups Admin B")
	require.NoError(t, err)

	// Devices: dev-a (tenant A, logged in) and dev-b (tenant B).
	fakeDevices := newFakeDeviceUsecase()
	seedFakeGroupDevice(t, fakeDevices, groupDevAID, groupDevAJID)
	seedFakeGroupDevice(t, fakeDevices, groupDevBID, groupDevBJID)
	require.NoError(t, st.MapDevice(ctx, groupDevAID, tenantA.ID, ""))
	require.NoError(t, st.MapDevice(ctx, groupDevBJID, tenantB.ID, ""))
	require.NoError(t, st.MapDevice(ctx, groupDevBID, tenantB.ID, ""))

	groups := newFakeGroupUsecase()
	groups.seed(groupDevAID, groupAlphaJID, "Alpha Group", "Alpha topic",
		[]string{"966500000001@s.whatsapp.net", "966500000002@s.whatsapp.net", "966500000003@s.whatsapp.net"},
		[]string{"966500000009@s.whatsapp.net"})
	groups.seed(groupDevAID, groupBetaJID, "Beta Group", "",
		[]string{"966500000001@s.whatsapp.net"}, nil)
	groups.seed(groupDevBID, groupGammaJID, "Gamma Group", "",
		[]string{"966500000001@s.whatsapp.net"}, nil)

	lister := newFakeGroupLister()
	// Seeded under BOTH ids the service passes: the slot alias (the
	// per-device path builds its ctx from the slot id) and the storage
	// JID (the unified path builds its ctx from the scoped device's
	// canonical id).
	lister.seed(groupDevAID,
		testGroupInfo(groupAlphaJID, "Alpha Group", "Alpha topic", 3),
		testGroupInfo(groupBetaJID, "Beta Group", "", 1),
	)
	lister.seed(groupDevAJID,
		testGroupInfo(groupAlphaJID, "Alpha Group", "Alpha topic", 3),
		testGroupInfo(groupBetaJID, "Beta Group", "", 1),
	)
	lister.seed(groupDevBID, testGroupInfo(groupGammaJID, "Gamma Group", "", 2))

	gateways := service.NewGatewayService(st)
	devices := service.NewDeviceService(st, tenants, fakeDevices, gateways)
	svc := service.NewGroupService(st, devices, groups, lister, groupTestDeviceCtx)
	return svc, service.WithTenant(ctx, tenantA.ID, false),
		service.WithTenant(ctx, tenantB.ID, false), adminA, tenantA, tenantB, lister, groups
}

func seedFakeGroupDevice(t *testing.T, f *fakeDeviceUsecase, id, jid string) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	f.devices[id] = &domainDevice.Device{ID: id, JID: jid, State: domainDevice.DeviceStateLoggedIn, CreatedAt: time.Now()}
}

func TestGroupList(t *testing.T) {
	st := openTestStore(t)
	svc, ctxA, _, _, _, _ := groupsFixture(t, st)

	groups, err := svc.ListGroups(ctxA, &store.SessionUser{}, groupDevAID, "")
	require.NoError(t, err)
	require.Len(t, groups, 2)
	require.Equal(t, groupAlphaJID, groups[0].JID.String())
	require.Equal(t, "Alpha Group", groups[0].GroupName.Name)
	// v10 group summaries carry no topic; GroupInfo still does.
	require.Equal(t, "", groups[0].GroupTopic.Topic)
	require.Equal(t, 3, groups[0].ParticipantCount)
	require.Equal(t, groupBetaJID, groups[1].JID.String())
	require.Equal(t, 1, groups[1].ParticipantCount)
}

func TestGroupListCrossTenantIs404(t *testing.T) {
	st := openTestStore(t)
	svc, ctxA, ctxB, _, _, _ := groupsFixture(t, st)

	// Tenant A's device is invisible to tenant B, and vice versa.
	_, err := svc.ListGroups(ctxB, &store.SessionUser{}, groupDevAID, "")
	require.ErrorIs(t, err, store.ErrNotFound)
	_, err = svc.ListGroups(ctxA, &store.SessionUser{}, groupDevBID, "")
	require.ErrorIs(t, err, store.ErrNotFound)
	// Unknown device is the same 404.
	_, err = svc.ListGroups(ctxA, &store.SessionUser{}, "no-such-device", "")
	require.ErrorIs(t, err, store.ErrNotFound)
}

func TestGroupCreate(t *testing.T) {
	st := openTestStore(t)
	svc, ctxA, _, _, _, _ := groupsFixture(t, st)

	id, err := svc.CreateGroup(ctxA, &store.SessionUser{}, groupDevAID, "", "New Group", []string{"966500000001@s.whatsapp.net"})
	require.NoError(t, err)
	require.NotEmpty(t, id)
	require.True(t, strings.HasSuffix(id, "@g.us"), "group id: %q", id)

	// The created group is immediately visible in the fake's state.
	info, err := svc.GroupInfo(ctxA, &store.SessionUser{}, groupDevAID, "", id)
	require.NoError(t, err)
	require.Equal(t, "New Group", info.GroupName.Name)

	// Empty title is a validation error (Lite: اسم المجموعة مطلوب).
	_, err = svc.CreateGroup(ctxA, &store.SessionUser{}, groupDevAID, "", "  ", nil)
	require.Error(t, err)
	require.IsType(t, &service.ValidationError{}, err)
}

func TestGroupCreateCrossTenantIs404(t *testing.T) {
	st := openTestStore(t)
	svc, ctxA, _, _, _, _ := groupsFixture(t, st)

	_, err := svc.CreateGroup(ctxA, &store.SessionUser{}, groupDevBID, "", "Sneaky Group", nil)
	require.ErrorIs(t, err, store.ErrNotFound)
}

func TestGroupParticipants(t *testing.T) {
	st := openTestStore(t)
	svc, ctxA, _, _, _, _ := groupsFixture(t, st)

	resp, err := svc.ListParticipants(ctxA, &store.SessionUser{}, groupDevAID, "", groupAlphaJID)
	require.NoError(t, err)
	require.Equal(t, groupAlphaJID, resp.GroupID)
	require.Equal(t, "Alpha Group", resp.Name)
	require.Len(t, resp.Participants, 3)
	require.Equal(t, "966500000001@s.whatsapp.net", resp.Participants[0].JID)

	// Add a fourth participant.
	statuses, err := svc.ManageParticipants(ctxA, &store.SessionUser{}, groupDevAID, "", groupAlphaJID, "add",
		[]string{"966500000004@s.whatsapp.net"})
	require.NoError(t, err)
	require.Len(t, statuses, 1)
	require.Equal(t, "success", statuses[0].Status)
	resp, err = svc.ListParticipants(ctxA, &store.SessionUser{}, groupDevAID, "", groupAlphaJID)
	require.NoError(t, err)
	require.Len(t, resp.Participants, 4)

	// Remove it again.
	statuses, err = svc.ManageParticipants(ctxA, &store.SessionUser{}, groupDevAID, "", groupAlphaJID, "remove",
		[]string{"966500000004@s.whatsapp.net"})
	require.NoError(t, err)
	require.Equal(t, "success", statuses[0].Status)
	resp, err = svc.ListParticipants(ctxA, &store.SessionUser{}, groupDevAID, "", groupAlphaJID)
	require.NoError(t, err)
	require.Len(t, resp.Participants, 3)

	// Promote / demote run without error.
	_, err = svc.ManageParticipants(ctxA, &store.SessionUser{}, groupDevAID, "", groupAlphaJID, "promote",
		[]string{"966500000002@s.whatsapp.net"})
	require.NoError(t, err)
	_, err = svc.ManageParticipants(ctxA, &store.SessionUser{}, groupDevAID, "", groupAlphaJID, "demote",
		[]string{"966500000002@s.whatsapp.net"})
	require.NoError(t, err)

	// Unknown action / missing group / empty participants are
	// validation errors (Lite: إجراء المشاركين غير صالح).
	_, err = svc.ManageParticipants(ctxA, &store.SessionUser{}, groupDevAID, "", groupAlphaJID, "explode",
		[]string{"966500000002@s.whatsapp.net"})
	require.Error(t, err)
	require.IsType(t, &service.ValidationError{}, err)
	_, err = svc.ManageParticipants(ctxA, &store.SessionUser{}, groupDevAID, "", groupAlphaJID, "add", nil)
	require.Error(t, err)
	require.IsType(t, &service.ValidationError{}, err)
	_, err = svc.ManageParticipants(ctxA, &store.SessionUser{}, groupDevAID, "", "", "add",
		[]string{"966500000002@s.whatsapp.net"})
	require.Error(t, err)
	require.IsType(t, &service.ValidationError{}, err)
}

func TestGroupParticipantsCrossTenantIs404(t *testing.T) {
	st := openTestStore(t)
	svc, ctxA, _, _, _, _ := groupsFixture(t, st)

	_, err := svc.ListParticipants(ctxA, &store.SessionUser{}, groupDevBID, "", groupGammaJID)
	require.ErrorIs(t, err, store.ErrNotFound)
	_, err = svc.ManageParticipants(ctxA, &store.SessionUser{}, groupDevBID, "", groupGammaJID, "add",
		[]string{"966500000001@s.whatsapp.net"})
	require.ErrorIs(t, err, store.ErrNotFound)
}

func TestGroupParticipantRequests(t *testing.T) {
	st := openTestStore(t)
	svc, ctxA, _, _, _, _ := groupsFixture(t, st)

	reqs, err := svc.ListParticipantRequests(ctxA, &store.SessionUser{}, groupDevAID, "", groupAlphaJID)
	require.NoError(t, err)
	require.Len(t, reqs, 1)
	require.Equal(t, "966500000009@s.whatsapp.net", reqs[0].JID)

	// Approve: the requester joins and the request disappears.
	statuses, err := svc.DecideParticipantRequests(ctxA, &store.SessionUser{}, groupDevAID, "", groupAlphaJID, "approve",
		[]string{"966500000009@s.whatsapp.net"})
	require.NoError(t, err)
	require.Len(t, statuses, 1)
	require.Equal(t, "success", statuses[0].Status)
	reqs, err = svc.ListParticipantRequests(ctxA, &store.SessionUser{}, groupDevAID, "", groupAlphaJID)
	require.NoError(t, err)
	require.Empty(t, reqs)
	resp, err := svc.ListParticipants(ctxA, &store.SessionUser{}, groupDevAID, "", groupAlphaJID)
	require.NoError(t, err)
	require.Len(t, resp.Participants, 4)

	// Reject on an empty request list still answers success per
	// participant (the usecase reports per-participant outcomes).
	_, err = svc.DecideParticipantRequests(ctxA, &store.SessionUser{}, groupDevAID, "", groupAlphaJID, "reject",
		[]string{"966500000010@s.whatsapp.net"})
	require.NoError(t, err)

	// Unknown decision / empty participants are validation errors.
	_, err = svc.DecideParticipantRequests(ctxA, &store.SessionUser{}, groupDevAID, "", groupAlphaJID, "maybe",
		[]string{"966500000010@s.whatsapp.net"})
	require.Error(t, err)
	require.IsType(t, &service.ValidationError{}, err)
	_, err = svc.DecideParticipantRequests(ctxA, &store.SessionUser{}, groupDevAID, "", groupAlphaJID, "approve", nil)
	require.Error(t, err)
	require.IsType(t, &service.ValidationError{}, err)
}

func TestGroupParticipantRequestsCrossTenantIs404(t *testing.T) {
	st := openTestStore(t)
	svc, ctxA, _, _, _, _ := groupsFixture(t, st)

	_, err := svc.ListParticipantRequests(ctxA, &store.SessionUser{}, groupDevBID, "", groupGammaJID)
	require.ErrorIs(t, err, store.ErrNotFound)
}

func TestGroupInfoInviteLeaveSettings(t *testing.T) {
	st := openTestStore(t)
	svc, ctxA, _, _, _, _ := groupsFixture(t, st)

	// Group info.
	info, err := svc.GroupInfo(ctxA, &store.SessionUser{}, groupDevAID, "", groupAlphaJID)
	require.NoError(t, err)
	require.Equal(t, "Alpha Group", info.GroupName.Name)
	require.Equal(t, "Alpha topic", info.GroupTopic.Topic)

	// Info from link.
	fromLink, err := svc.GroupInfoFromLink(ctxA, &store.SessionUser{}, groupDevAID, "", "https://chat.whatsapp.com/abc")
	require.NoError(t, err)
	require.Equal(t, "Linked Group", fromLink.Name)
	require.Equal(t, 7, fromLink.ParticipantCount)
	_, err = svc.GroupInfoFromLink(ctxA, &store.SessionUser{}, groupDevAID, "", "  ")
	require.Error(t, err)
	require.IsType(t, &service.ValidationError{}, err)

	// Join with link.
	joined, err := svc.JoinGroupWithLink(ctxA, &store.SessionUser{}, groupDevAID, "", "https://chat.whatsapp.com/abc")
	require.NoError(t, err)
	require.True(t, strings.HasSuffix(joined, "@g.us"))
	_, err = svc.JoinGroupWithLink(ctxA, &store.SessionUser{}, groupDevAID, "", "")
	require.Error(t, err)
	require.IsType(t, &service.ValidationError{}, err)

	// Invite link (+ reset variant).
	invite, err := svc.GetGroupInviteLink(ctxA, &store.SessionUser{}, groupDevAID, "", groupAlphaJID, false)
	require.NoError(t, err)
	require.Equal(t, groupAlphaJID, invite.GroupID)
	require.Contains(t, invite.InviteLink, "chat.whatsapp.com")
	reset, err := svc.GetGroupInviteLink(ctxA, &store.SessionUser{}, groupDevAID, "", groupAlphaJID, true)
	require.NoError(t, err)
	require.NotEqual(t, invite.InviteLink, reset.InviteLink)

	// Name / topic / locked / announce round-trip through the fake.
	require.NoError(t, svc.SetGroupName(ctxA, &store.SessionUser{}, groupDevAID, "", groupBetaJID, "Beta Renamed"))
	info, err = svc.GroupInfo(ctxA, &store.SessionUser{}, groupDevAID, "", groupBetaJID)
	require.NoError(t, err)
	require.Equal(t, "Beta Renamed", info.GroupName.Name)
	require.NoError(t, svc.SetGroupTopic(ctxA, &store.SessionUser{}, groupDevAID, "", groupBetaJID, "new topic"))
	info, err = svc.GroupInfo(ctxA, &store.SessionUser{}, groupDevAID, "", groupBetaJID)
	require.NoError(t, err)
	require.Equal(t, "new topic", info.GroupTopic.Topic)
	require.NoError(t, svc.SetGroupLocked(ctxA, &store.SessionUser{}, groupDevAID, "", groupBetaJID, true))
	info, err = svc.GroupInfo(ctxA, &store.SessionUser{}, groupDevAID, "", groupBetaJID)
	require.NoError(t, err)
	require.True(t, info.GroupLocked.IsLocked)
	require.NoError(t, svc.SetGroupAnnounce(ctxA, &store.SessionUser{}, groupDevAID, "", groupBetaJID, true))
	info, err = svc.GroupInfo(ctxA, &store.SessionUser{}, groupDevAID, "", groupBetaJID)
	require.NoError(t, err)
	require.True(t, info.GroupAnnounce.IsAnnounce)

	// Missing group id is a validation error on every setter.
	require.Error(t, svc.SetGroupName(ctxA, &store.SessionUser{}, groupDevAID, "", "", "x"))
	require.Error(t, svc.SetGroupTopic(ctxA, &store.SessionUser{}, groupDevAID, "", "", "x"))
	require.Error(t, svc.SetGroupLocked(ctxA, &store.SessionUser{}, groupDevAID, "", "", true))
	require.Error(t, svc.SetGroupAnnounce(ctxA, &store.SessionUser{}, groupDevAID, "", "", true))
	require.Error(t, svc.SetGroupMemberAddMode(ctxA, &store.SessionUser{}, groupDevAID, "", "", "admin_add"))
	require.Error(t, svc.SetGroupJoinApproval(ctxA, &store.SessionUser{}, groupDevAID, "", "", true))
	_, err = svc.GetGroupInviteLink(ctxA, &store.SessionUser{}, groupDevAID, "", "", false)
	require.Error(t, err)

	// Photo set + remove (nil upload = remove, Lite/GOWA semantics).
	picID, err := svc.SetGroupPhoto(ctxA, &store.SessionUser{}, groupDevAID, "", groupBetaJID,
		&service.GroupPhotoUpload{Filename: "pic.png", Data: []byte{0x89, 0x50, 0x4e, 0x47}})
	require.NoError(t, err)
	require.Equal(t, "pic-1", picID)
	picID, err = svc.SetGroupPhoto(ctxA, &store.SessionUser{}, groupDevAID, "", groupBetaJID, nil)
	require.NoError(t, err)
	require.Equal(t, "", picID)

	// Leave removes the group from the device.
	require.NoError(t, svc.LeaveGroup(ctxA, &store.SessionUser{}, groupDevAID, "", groupBetaJID))
	_, err = svc.GroupInfo(ctxA, &store.SessionUser{}, groupDevAID, "", groupBetaJID)
	require.Error(t, err)
}

func TestGroupExportParticipants(t *testing.T) {
	st := openTestStore(t)
	svc, ctxA, _, _, _, _ := groupsFixture(t, st)

	filename, csvBytes, err := svc.ExportParticipants(ctxA, &store.SessionUser{}, groupDevAID, "", groupAlphaJID)
	require.NoError(t, err)
	require.Contains(t, filename, "participants.csv")
	lines := strings.Split(strings.TrimSpace(string(csvBytes)), "\n")
	require.Len(t, lines, 4) // header + 3 participants
	require.Equal(t, "participant_jid,phone_number,lid,display_name,role", lines[0])
	require.Contains(t, lines[1], "966500000001@s.whatsapp.net")
}

func TestGroupListUnified(t *testing.T) {
	st := openTestStore(t)
	svc, ctxA, _, adminA, tenantA, _ := groupsFixture(t, st)
	ctx := context.Background()

	// Seed unread candidates: Alpha 3 inbound (read seq 1 → unread 2),
	// Beta 1 inbound (no read row → unread 1). Gamma belongs to tenant
	// B and must never leak into tenant A's counts.
	now := time.Now()
	stored, err := st.UpsertCachedMessages(ctx, tenantA.ID, []store.CachedMessage{
		{ConnectionID: "", DeviceID: groupDevAJID, ChatJID: groupAlphaJID, ID: "a1", Content: "m1", TimestampMs: now.Add(-time.Hour).UnixMilli()},
		{ConnectionID: "", DeviceID: groupDevAJID, ChatJID: groupAlphaJID, ID: "a2", Content: "m2", TimestampMs: now.Add(-50 * time.Minute).UnixMilli()},
		{ConnectionID: "", DeviceID: groupDevAJID, ChatJID: groupAlphaJID, ID: "a3", Content: "m3", TimestampMs: now.Add(-40 * time.Minute).UnixMilli()},
		{ConnectionID: "", DeviceID: groupDevAJID, ChatJID: groupBetaJID, ID: "b1", Content: "m4", TimestampMs: now.Add(-30 * time.Minute).UnixMilli()},
	}, store.UpsertCachedOptions{MarkUnreadCandidate: true})
	require.NoError(t, err)
	require.Len(t, stored, 4)
	// Tenant B's Gamma message (same wall-clock, other tenant).
	tenantB, err := st.GetUserByUsername(ctx, "groups-admin-b")
	require.NoError(t, err)
	require.NotNil(t, tenantB.TenantID)
	_, err = st.UpsertCachedMessages(ctx, *tenantB.TenantID, []store.CachedMessage{
		{ConnectionID: "", DeviceID: groupDevBID, ChatJID: groupGammaJID, ID: "g1", Content: "m5", TimestampMs: now.Add(-30 * time.Minute).UnixMilli()},
	}, store.UpsertCachedOptions{MarkUnreadCandidate: true})
	require.NoError(t, err)
	// Mark Alpha read through the first seeded message's seq, so 2 of
	// its 3 candidates stay unread.
	require.NoError(t, st.MarkChatRead(ctx, tenantA.ID, adminA.ID, "", groupDevAJID, groupAlphaJID, stored[0].Seq, now))

	res, err := svc.ListUnifiedGroups(ctxA, sessionUserFor(t, adminA), nil)
	require.NoError(t, err)
	require.Len(t, res.Items, 2)
	require.Equal(t, 2, res.GroupsCount)
	require.Equal(t, 0, res.NewslettersCount)
	require.Equal(t, 3, res.TotalUnread) // Alpha 2 + Beta 1
	byJID := map[string]service.UnifiedGroupItem{}
	for _, it := range res.Items {
		byJID[it.JID] = it
	}
	require.Equal(t, "Alpha Group", byJID[groupAlphaJID].Name)
	require.Equal(t, 3, byJID[groupAlphaJID].ParticipantCount)
	require.Equal(t, 2, byJID[groupAlphaJID].UnreadCount)
	require.Equal(t, 1, byJID[groupBetaJID].UnreadCount)
	require.Equal(t, "group", byJID[groupAlphaJID].Kind)
	// The device id is the canonical storage identity (JID), as in
	// the inbox's unified chats — not the slot alias.
	require.Equal(t, groupDevAJID, byJID[groupAlphaJID].DeviceID)
	require.NotEmpty(t, res.Accounts)
	require.Empty(t, res.DeviceErrors)

	// deviceIds filter: only Beta's device pair is requested — but the
	// filter is per DEVICE, so both groups of dev-a still show. An
	// unknown/cross-tenant selector is 404 (tenancy contract).
	res, err = svc.ListUnifiedGroups(ctxA, sessionUserFor(t, adminA), []string{groupDevAJID})
	require.NoError(t, err)
	require.Len(t, res.Items, 2)
	_, err = svc.ListUnifiedGroups(ctxA, sessionUserFor(t, adminA), []string{"no-such-device"})
	require.ErrorIs(t, err, store.ErrNotFound)
}

func TestGroupListUnifiedDedupeAcrossDevices(t *testing.T) {
	st := openTestStore(t)
	svc, ctxA, _, adminA, tenantA, _ := groupsFixture(t, st)
	ctx := context.Background()

	// A second tenant-A device (remote, stubbed below) lists the SAME
	// Alpha JID: the unified list must merge it into one entry with
	// two accounts, participant_count = max, unread summed.
	remote := newStubGowaServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/devices":
			writeGowaEnvelope(w, gowaDevicesPage([]map[string]any{{
				"id": "remote-1", "jid": "966500000001@s.whatsapp.net",
				"display_name": "Remote One", "state": "logged_in",
			}}))
		case r.Method == http.MethodGet && r.URL.Path == "/user/my/groups":
			writeGowaEnvelope(w, map[string]any{"data": []map[string]any{{
				"jid": groupAlphaJID, "name": "Alpha Group",
				"participant_count": 5,
			}}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	conn := &store.GatewayConnection{
		TenantID: tenantA.ID, Name: "gw-1", URL: remote.URL, Enabled: true, Status: "unknown",
	}
	created, err := st.CreateGatewayConnection(ctx, conn)
	require.NoError(t, err)
	require.NoError(t, st.MapDevice(ctx, "remote-1", tenantA.ID, ""))
	require.NoError(t, st.MapDevice(ctx, "966500000001@s.whatsapp.net", tenantA.ID, ""))
	_ = created

	now := time.Now()
	_, err = st.UpsertCachedMessages(ctx, tenantA.ID, []store.CachedMessage{
		{ConnectionID: created.ID, DeviceID: "966500000001@s.whatsapp.net", ChatJID: groupAlphaJID, ID: "r1", Content: "m", TimestampMs: now.Add(-10 * time.Minute).UnixMilli()},
	}, store.UpsertCachedOptions{MarkUnreadCandidate: true})
	require.NoError(t, err)

	res, err := svc.ListUnifiedGroups(ctxA, sessionUserFor(t, adminA), nil)
	require.NoError(t, err)
	require.Len(t, res.Items, 2)
	var alpha service.UnifiedGroupItem
	for _, it := range res.Items {
		if it.JID == groupAlphaJID {
			alpha = it
		}
	}
	require.Equal(t, groupAlphaJID, alpha.JID)
	require.Len(t, alpha.Accounts, 2)
	require.Equal(t, 5, alpha.ParticipantCount) // max(3 embedded, 5 remote)
	require.Equal(t, 1, alpha.UnreadCount)      // remote cached message
}

// stubRemoteAlphaGroup adds a second tenant-A (remote) device that
// lists the same Alpha JID with the given name/topic/count, so the
// unified directory merges it into the embedded Alpha entry.
func stubRemoteAlphaGroup(t *testing.T, st *store.Store, tenantA *store.Tenant, name, topic string, count int) {
	t.Helper()
	ctx := context.Background()
	remote := newStubGowaServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/devices":
			writeGowaEnvelope(w, gowaDevicesPage([]map[string]any{{
				"id": "remote-1", "jid": "966500000001@s.whatsapp.net",
				"display_name": "Remote One", "state": "logged_in",
			}}))
		case r.Method == http.MethodGet && r.URL.Path == "/user/my/groups":
			// v10 summary shape: no topic on list endpoints.
			_ = topic
			writeGowaEnvelope(w, map[string]any{"data": []map[string]any{{
				"jid": groupAlphaJID, "name": name,
				"participant_count": count,
			}}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	created, err := st.CreateGatewayConnection(ctx, &store.GatewayConnection{
		TenantID: tenantA.ID, Name: "gw-1", URL: remote.URL, Enabled: true, Status: "unknown",
	})
	require.NoError(t, err)
	require.NoError(t, st.MapDevice(ctx, "remote-1", tenantA.ID, ""))
	require.NoError(t, st.MapDevice(ctx, "966500000001@s.whatsapp.net", tenantA.ID, ""))
	_ = created
}

// I1: a first-seen device reports the group with an empty name and a
// later device reports the real name with no topic and no higher
// participant count — the merged entry's name AND its embedded
// Group.Name must both equal the real name (Lite
// deduplicateUnifiedDirectoryItems sets group.Name = mergedName).
func TestGroupListUnifiedMergeSyncsEmbeddedName(t *testing.T) {
	st := openTestStore(t)
	svc, ctxA, _, adminA, tenantA, _, lister := groupsFixtureWithLister(t, st)

	lister.set(groupDevAID,
		testGroupInfo(groupAlphaJID, "", "Alpha topic", 3),
		testGroupInfo(groupBetaJID, "Beta Group", "", 1),
	)
	lister.set(groupDevAJID,
		testGroupInfo(groupAlphaJID, "", "Alpha topic", 3),
		testGroupInfo(groupBetaJID, "Beta Group", "", 1),
	)
	stubRemoteAlphaGroup(t, st, tenantA, "Alpha Group", "", 3)

	res, err := svc.ListUnifiedGroups(ctxA, sessionUserFor(t, adminA), nil)
	require.NoError(t, err)
	require.Len(t, res.Items, 2)
	var alpha service.UnifiedGroupItem
	for _, it := range res.Items {
		if it.JID == groupAlphaJID {
			alpha = it
		}
	}
	require.Equal(t, "Alpha Group", alpha.Name)
	require.Equal(t, "Alpha Group", alpha.Group.GroupName.Name)
	require.Equal(t, "", alpha.Group.GroupTopic.Topic) // v10 summary: no topic
	require.Equal(t, 3, alpha.ParticipantCount)
}

// M2 (fixed as part of I1's sync): a higher-count incoming record
// with a different non-empty topic must not overwrite an existing
// non-empty topic — Lite keeps Topic: existing || incoming even when
// the incoming record wins on count.
func TestGroupListUnifiedMergeHigherCountKeepsExistingTopic(t *testing.T) {
	st := openTestStore(t)
	svc, ctxA, _, adminA, tenantA, _, _ := groupsFixtureWithLister(t, st)

	stubRemoteAlphaGroup(t, st, tenantA, "Alpha Group", "Remote topic", 5)

	res, err := svc.ListUnifiedGroups(ctxA, sessionUserFor(t, adminA), nil)
	require.NoError(t, err)
	require.Len(t, res.Items, 2)
	var alpha service.UnifiedGroupItem
	for _, it := range res.Items {
		if it.JID == groupAlphaJID {
			alpha = it
		}
	}
	require.Equal(t, 5, alpha.ParticipantCount) // max(3 embedded, 5 remote)
	require.Equal(t, "Alpha Group", alpha.Name)
	require.Equal(t, "Alpha Group", alpha.Group.GroupName.Name)
	require.Equal(t, "", alpha.Group.GroupTopic.Topic) // v10 summary: no topic
}

func TestGroupListUnifiedRemoteFailureIsDeviceError(t *testing.T) {
	st := openTestStore(t)
	svc, ctxA, _, adminA, tenantA, _ := groupsFixture(t, st)
	ctx := context.Background()

	// Remote gateway lists the device but its /user/my/groups fails:
	// the directory still answers 200 with the embedded groups plus a
	// device error for the remote device (Lite: failing device never
	// fails the directory).
	remote := newStubGowaServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/devices":
			writeGowaEnvelope(w, gowaDevicesPage([]map[string]any{{
				"id": "remote-1", "jid": "966500000001@s.whatsapp.net",
				"display_name": "Remote One", "state": "logged_in",
			}}))
		case r.Method == http.MethodGet && r.URL.Path == "/user/my/groups":
			w.WriteHeader(http.StatusInternalServerError)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": "BOOM", "message": "upstream down"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	_, err := st.CreateGatewayConnection(ctx, &store.GatewayConnection{
		TenantID: tenantA.ID, Name: "gw-1", URL: remote.URL, Enabled: true, Status: "unknown",
	})
	require.NoError(t, err)
	require.NoError(t, st.MapDevice(ctx, "remote-1", tenantA.ID, ""))

	res, err := svc.ListUnifiedGroups(ctxA, sessionUserFor(t, adminA), nil)
	require.NoError(t, err)
	require.Len(t, res.Items, 2) // embedded groups only
	require.Len(t, res.DeviceErrors, 1)
	// The error carries the device's canonical id (the storage JID),
	// not the gateway's slot id.
	require.Equal(t, "966500000001@s.whatsapp.net", res.DeviceErrors[0].DeviceID)
	require.NotEmpty(t, res.DeviceErrors[0].Message)
}

func TestGroupsUnreadAndMarkRead(t *testing.T) {
	st := openTestStore(t)
	svc, ctxA, ctxB, adminA, tenantA, _ := groupsFixture(t, st)
	ctx := context.Background()

	now := time.Now()
	_, err := st.UpsertCachedMessages(ctx, tenantA.ID, []store.CachedMessage{
		{ConnectionID: "", DeviceID: groupDevAJID, ChatJID: groupAlphaJID, ID: "a1", Content: "m1", TimestampMs: now.Add(-time.Hour).UnixMilli()},
		{ConnectionID: "", DeviceID: groupDevAJID, ChatJID: groupAlphaJID, ID: "a2", Content: "m2", TimestampMs: now.Add(-50 * time.Minute).UnixMilli()},
		{ConnectionID: "", DeviceID: groupDevAJID, ChatJID: "111@s.whatsapp.net", ID: "p1", Content: "not a group", TimestampMs: now.Add(-40 * time.Minute).UnixMilli()},
	}, store.UpsertCachedOptions{MarkUnreadCandidate: true})
	require.NoError(t, err)

	total, err := svc.GroupsUnread(ctxA, sessionUserFor(t, adminA))
	require.NoError(t, err)
	require.Equal(t, 2, total) // only the two group messages count

	// Marking Alpha read drops its unread to zero.
	seq, err := svc.MarkGroupRead(ctxA, sessionUserFor(t, adminA), groupDevAID, groupAlphaJID, "")
	require.NoError(t, err)
	require.Positive(t, seq)
	total, err = svc.GroupsUnread(ctxA, sessionUserFor(t, adminA))
	require.NoError(t, err)
	require.Equal(t, 0, total)

	// Tenant B sees nothing of tenant A's groups.
	adminB, err := st.GetUserByUsername(ctx, "groups-admin-b")
	require.NoError(t, err)
	total, err = svc.GroupsUnread(ctxB, sessionUserFor(t, adminB))
	require.NoError(t, err)
	require.Equal(t, 0, total)

	// A non-group JID is a validation error; a cross-tenant device
	// is 404.
	_, err = svc.MarkGroupRead(ctxA, sessionUserFor(t, adminA), groupDevAID, "111@s.whatsapp.net", "")
	require.Error(t, err)
	require.IsType(t, &service.ValidationError{}, err)
	_, err = svc.MarkGroupRead(ctxA, sessionUserFor(t, adminA), groupDevBID, groupGammaJID, "")
	require.ErrorIs(t, err, store.ErrNotFound)
}

func TestGroupRemoteList(t *testing.T) {
	st := openTestStore(t)
	svc, ctxA, _, _, tenantA, _ := groupsFixture(t, st)
	ctx := context.Background()

	remote := newStubGowaServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/devices" {
			writeGowaEnvelope(w, gowaDevicesPage([]map[string]any{{
				"id": "remote-1", "jid": "966500000001@s.whatsapp.net",
				"display_name": "Remote One", "state": "logged_in",
			}}))
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/user/my/groups" {
			require.Equal(t, "remote-1", r.Header.Get("X-Device-Id"))
			writeGowaEnvelope(w, map[string]any{"data": []map[string]any{{
				"jid": groupRemoteJID, "name": "Remote Group", "participant_count": 4,
			}}})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	})
	_, err := st.CreateGatewayConnection(ctx, &store.GatewayConnection{
		TenantID: tenantA.ID, Name: "gw-1", URL: remote.URL, Enabled: true, Status: "unknown",
	})
	require.NoError(t, err)
	require.NoError(t, st.MapDevice(ctx, "remote-1", tenantA.ID, ""))

	groups, err := svc.ListGroups(ctxA, &store.SessionUser{}, "remote-1", "")
	require.NoError(t, err)
	require.Len(t, groups, 1)
	require.Equal(t, groupRemoteJID, groups[0].JID.String())
	require.Equal(t, "Remote Group", groups[0].GroupName.Name)
	require.Equal(t, 4, groups[0].ParticipantCount)
}

// sessionUserFor builds a *store.SessionUser for the given user row
// (the service needs the user id for read states / unread counts).
func sessionUserFor(t *testing.T, u *store.User) *store.SessionUser {
	t.Helper()
	return &store.SessionUser{User: u}
}

// newStubGowaServer is a minimal GOWA stub: the mux answers only the
// routes the test registers; anything else is 404.
func newStubGowaServer(t *testing.T, handle http.HandlerFunc) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(handle)
	t.Cleanup(srv.Close)
	return srv
}

// TestGroupsUnreadLiveDevicesOnlyAfterPrune (PR18, spec D32 R-B5):
// after pruning, GroupsUnread counts only messages from devices that
// still exist for the tenant; another tenant's stale rows are
// untouched by the prune.
func TestGroupsUnreadLiveDevicesOnlyAfterPrune(t *testing.T) {
	st := openTestStore(t)
	svc, ctxA, ctxB, adminA, tenantA, tenantB := groupsFixture(t, st)
	ctx := context.Background()
	now := time.Now()

	// The cached rows are keyed by the storage JID (spec D7, live sink
	// cmd/rest.go) — map that id for tenant A, like production ingest
	// requires (GetDeviceTenant must resolve it).
	require.NoError(t, st.MapDevice(ctx, groupDevAJID, tenantA.ID, ""))

	seed := func(tenant, device, chat, id string) {
		_, err := st.UpsertCachedMessages(ctx, tenant, []store.CachedMessage{
			{ConnectionID: "", DeviceID: device, ChatJID: chat, ID: id,
				Content: "hi", TimestampMs: now.UnixMilli()},
		}, store.UpsertCachedOptions{MarkUnreadCandidate: true})
		require.NoError(t, err)
	}
	// Tenant A: 2 unread from the live device, 1 from a removed one.
	seed(tenantA.ID, groupDevAJID, groupAlphaJID, "live-1")
	seed(tenantA.ID, groupDevAJID, groupAlphaJID, "live-2")
	seed(tenantA.ID, "gone-dev", groupBetaJID, "gone-1")
	// Tenant B: 1 unread from a removed device (must survive A's prune).
	seed(tenantB.ID, "gone-dev-b", groupGammaJID, "gone-b-1")

	total, err := svc.GroupsUnread(ctxA, sessionUserFor(t, adminA))
	require.NoError(t, err)
	require.Equal(t, 3, total) // stale row still counted before pruning

	pruned, err := st.PruneCachedMessagesForRemovedDevices(ctx, tenantA.ID)
	require.NoError(t, err)
	require.Equal(t, int64(1), pruned)

	total, err = svc.GroupsUnread(ctxA, sessionUserFor(t, adminA))
	require.NoError(t, err)
	require.Equal(t, 2, total) // live devices only

	adminB, err := st.GetUserByUsername(ctx, "groups-admin-b")
	require.NoError(t, err)
	total, err = svc.GroupsUnread(ctxB, sessionUserFor(t, adminB))
	require.NoError(t, err)
	require.Equal(t, 1, total) // tenant B untouched by tenant A's prune
}

// Upstream v10.5 group membership controls: member-add mode and join
// approval round-trip embedded, bad mode is validation before the
// gateway, cross-tenant device is 404 (tenancy before grant).
func TestGroupMembershipControls(t *testing.T) {
	st := openTestStore(t)
	svc, ctxA, ctxB, _, _, _ := groupsFixture(t, st)

	require.NoError(t, svc.SetGroupMemberAddMode(ctxA, &store.SessionUser{}, groupDevAID, "", groupBetaJID, "admin_add"))
	require.NoError(t, svc.SetGroupMemberAddMode(ctxA, &store.SessionUser{}, groupDevAID, "", groupBetaJID, "all_member_add"))
	err := svc.SetGroupMemberAddMode(ctxA, &store.SessionUser{}, groupDevAID, "", groupBetaJID, "admin")
	require.Error(t, err)
	require.IsType(t, &service.ValidationError{}, err)

	require.NoError(t, svc.SetGroupJoinApproval(ctxA, &store.SessionUser{}, groupDevAID, "", groupBetaJID, true))
	require.NoError(t, svc.SetGroupJoinApproval(ctxA, &store.SessionUser{}, groupDevAID, "", groupBetaJID, false))

	// Cross-tenant: tenant B acting on tenant A's device is 404.
	require.ErrorIs(t, svc.SetGroupMemberAddMode(ctxB, &store.SessionUser{}, groupDevAID, "", groupBetaJID, "admin_add"), store.ErrNotFound)
	require.ErrorIs(t, svc.SetGroupJoinApproval(ctxB, &store.SessionUser{}, groupDevAID, "", groupBetaJID, true), store.ErrNotFound)
}

// Instinct #226 caveat: embedded engine validation errors in member
// management / group photo map to Lite ValidationError (400), parity
// with remote, never raw 500.
func TestGroupMemberPhotoEngineErrorParity(t *testing.T) {
	st := openTestStore(t)
	svc, ctxA, _, _, _, _, _, fake := groupsFixtureFull(t, st)
	fake.engineErr = pkgError.ValidationError("invalid participant")
	_, err := svc.ManageParticipants(ctxA, &store.SessionUser{}, groupDevAID, "", groupAlphaJID, "add",
		[]string{"966500000010@s.whatsapp.net"})
	require.IsType(t, &service.ValidationError{}, err)
	_, err = svc.SetGroupPhoto(ctxA, &store.SessionUser{}, groupDevAID, "", groupAlphaJID, nil)
	require.IsType(t, &service.ValidationError{}, err)
	// Bad group JID rejected before backend on both paths.
	_, err = svc.ManageParticipants(ctxA, &store.SessionUser{}, groupDevAID, "", "111@s.whatsapp.net", "add",
		[]string{"966500000010@s.whatsapp.net"})
	require.IsType(t, &service.ValidationError{}, err)
}
