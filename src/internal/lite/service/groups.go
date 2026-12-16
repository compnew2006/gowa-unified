package service

import (
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"mime/multipart"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	domainGroup "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/group"
	domainUser "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/user"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/types"
)

// Group service (PR11): Lite's group surface (Gowa-Lite @ 0814ff8,
// server/routes/groups.ts + server/services/group-operations.ts +
// server/services/group-directory.ts +
// server/services/group-directory-handlers.ts).
//
// Every operation is delegated, never reimplemented: embedded devices
// go through GOWA's group usecase (+ user usecase for the joined-group
// list, which is where GOWA owns it — usecase/user.go MyListGroups),
// remote devices go through the remote gateway's /group/* REST
// endpoints (the same paths Lite's gowaFetch calls). Lite-specific
// scoping lives here and in the lite store: the device→tenant mapping
// (PR2 — a group on another tenant's device is 404), the unified
// directory merge, and the seq-based unread counts from
// cached_messages.
//
// No new tables: read states and cached messages are PR4/PR6-owned.
// Newsletters are NOT part of this PR (no PR owns misc/newsletters in
// the plan): the unified directory returns groups only, with
// newsletters_count 0 — a named gap, not an invented figure.

// LiteGroupUsecase is the GOWA group usecase surface this service
// needs (domainGroup.IGroupUsecase, subset spelled out so tests can
// fake it without implementing the whole interface).
type LiteGroupUsecase interface {
	JoinGroupWithLink(ctx context.Context, req domainGroup.JoinGroupWithLinkRequest) (string, error)
	LeaveGroup(ctx context.Context, req domainGroup.LeaveGroupRequest) error
	CreateGroup(ctx context.Context, req domainGroup.CreateGroupRequest) (string, error)
	GetGroupInfoFromLink(ctx context.Context, req domainGroup.GetGroupInfoFromLinkRequest) (domainGroup.GetGroupInfoFromLinkResponse, error)
	GetGroupInviteLink(ctx context.Context, req domainGroup.GetGroupInviteLinkRequest) (domainGroup.GetGroupInviteLinkResponse, error)
	GroupInfo(ctx context.Context, req domainGroup.GroupInfoRequest) (domainGroup.GroupInfoResponse, error)
	ManageParticipant(ctx context.Context, req domainGroup.ParticipantRequest) ([]domainGroup.ParticipantStatus, error)
	GetGroupParticipants(ctx context.Context, req domainGroup.GetGroupParticipantsRequest) (domainGroup.GetGroupParticipantsResponse, error)
	GetGroupRequestParticipants(ctx context.Context, req domainGroup.GetGroupRequestParticipantsRequest) (domainGroup.GroupJoinRequestsResponse, error)
	ManageGroupRequestParticipants(ctx context.Context, req domainGroup.GroupRequestParticipantsRequest) ([]domainGroup.ParticipantStatus, error)
	SetGroupPhoto(ctx context.Context, req domainGroup.SetGroupPhotoRequest) (string, error)
	SetGroupName(ctx context.Context, req domainGroup.SetGroupNameRequest) error
	SetGroupLocked(ctx context.Context, req domainGroup.SetGroupLockedRequest) error
	SetGroupAnnounce(ctx context.Context, req domainGroup.SetGroupAnnounceRequest) error
	SetGroupTopic(ctx context.Context, req domainGroup.SetGroupTopicRequest) error
	SetGroupMemberAddMode(ctx context.Context, req domainGroup.SetGroupMemberAddModeRequest) error
	SetGroupJoinApproval(ctx context.Context, req domainGroup.SetGroupJoinApprovalRequest) error
}

// LiteGroupLister is the GOWA user usecase surface this service needs
// for the joined-group list (domainUser.IUserListing subset).
type LiteGroupLister interface {
	MyListGroups(ctx context.Context, req domainUser.MyListGroupsRequest) (domainUser.MyListGroupsResponse, error)
}

// GroupPhotoUpload is one decoded group-photo upload (the handler
// decodes Lite's JSON base64 payload or passes a multipart file
// through as bytes). Nil/empty Data removes the photo (Lite/GOWA
// semantics: a photo call with no file removes it).
type GroupPhotoUpload struct {
	Filename string
	Data     []byte
}

// UnifiedDirectoryAccountRef is one account a merged directory entry
// was seen on (Lite UnifiedDirectoryAccountRef).
type UnifiedDirectoryAccountRef struct {
	ConnectionID      string `json:"connection_id"`
	DeviceID          string `json:"device_id"`
	DeviceDisplayName string `json:"device_display_name"`
	DeviceState       string `json:"device_state"`
}

// UnifiedGroupItem is one entry of the unified groups directory
// (Lite UnifiedGroupItem — camelCase on the wire is rendered by the
// handler; the service keeps Lite's snake_case field names).
type UnifiedGroupItem struct {
	Kind              string                       `json:"kind"`
	ConnectionID      string                       `json:"connection_id"`
	DeviceID          string                       `json:"device_id"`
	DeviceDisplayName string                       `json:"device_display_name"`
	DeviceState       string                       `json:"device_state"`
	Accounts          []UnifiedDirectoryAccountRef `json:"accounts,omitempty"`
	JID               string                       `json:"jid"`
	Name              string                       `json:"name"`
	ParticipantCount  int                          `json:"participant_count"`
	UnreadCount       int                          `json:"unread_count,omitempty"`
	Group             types.GroupInfo              `json:"group"`
}

// UnifiedDeviceError is one entry of the unified directory's
// device_errors (Lite: {device_id, display_name, message}).
type UnifiedDeviceError struct {
	DeviceID    string `json:"device_id"`
	DisplayName string `json:"display_name"`
	Message     string `json:"message"`
}

// UnifiedGroupsResult is GET /api/unified/groups (Lite
// UnifiedGroupsResponse). NewslettersCount stays 0 until a PR owns
// newsletters (see the package comment).
type UnifiedGroupsResult struct {
	Items            []UnifiedGroupItem   `json:"items"`
	GroupsCount      int                  `json:"groups_count"`
	NewslettersCount int                  `json:"newsletters_count"`
	TotalUnread      int                  `json:"total_unread"`
	Accounts         []AccountSummary     `json:"accounts"`
	DeviceErrors     []UnifiedDeviceError `json:"device_errors"`
}

// GroupService serves Lite groups for one tenant's devices.
type GroupService struct {
	st        *store.Store
	devices   *DeviceService
	groups    LiteGroupUsecase
	lister    LiteGroupLister
	deviceCtx EmbeddedDeviceContext
}

// NewGroupService builds the service. groups/lister are GOWA's
// usecases (embedded path); gateways serve the remote path through
// the resolved device. deviceCtx is injected from cmd/rest.go so this
// package stays free of the whatsapp infrastructure import.
func NewGroupService(st *store.Store, devices *DeviceService, groups LiteGroupUsecase, lister LiteGroupLister, deviceCtx EmbeddedDeviceContext) *GroupService {
	return &GroupService{st: st, devices: devices, groups: groups, lister: lister, deviceCtx: deviceCtx}
}

// --- shared helpers ---

// resolve enforces tenancy for one device (cross-tenant → 404),
// then the caller's device grant (grant parity PR-D: in-tenant but
// ungranted → 403 DEVICE_FORBIDDEN, nil actor fails closed, no
// supervisor bypass), and returns where it lives. Every per-device
// method below starts here, before any input validation or gateway
// call, so a refused call learns nothing and mutates nothing.
func (s *GroupService) resolve(ctx context.Context, actor *store.SessionUser, deviceID, connectionID string) (*ResolvedDevice, error) {
	target, err := s.devices.ResolveDevice(ctx, deviceID, connectionID)
	if err != nil {
		return nil, err
	}
	if err := assertDeviceGrant(actor, target.ConnectionID, target.StorageID); err != nil {
		return nil, err
	}
	return target, nil
}

// embeddedCtx builds the device-scoped context for an embedded call
// (the slot id is what the usecase's client resolution takes).
func (s *GroupService) embeddedCtx(ctx context.Context, target *ResolvedDevice) (context.Context, error) {
	return s.deviceCtx(ctx, target.SlotID)
}

// requireGroupID validates the group JID once, before either
// backend: embedded and remote reject the same bad input with the
// same 400 instead of the embedded engine surfacing a raw 500.
func requireGroupID(groupID string) error {
	groupID = strings.TrimSpace(groupID)
	if groupID == "" {
		return &ValidationError{Msg: "group_id is required"}
	}
	jid, err := types.ParseJID(groupID)
	if err != nil || jid.Server != types.GroupServer || jid.User == "" {
		return &ValidationError{Msg: "group_id must be a group JID (…@g.us)"}
	}
	return nil
}

func requireParticipants(participants []string) ([]string, error) {
	clean := make([]string, 0, len(participants))
	for _, p := range participants {
		if p = strings.TrimSpace(p); p != "" {
			clean = append(clean, p)
		}
	}
	if len(clean) == 0 {
		return nil, &ValidationError{Msg: "at least one participant is required"}
	}
	return clean, nil
}

// normalizeGroupCount is Lite's resolveGroupMemberCount: the explicit
// count wins when positive, else the participants list length.
func normalizeGroupCount(g types.GroupInfo) types.GroupInfo {
	if n := len(g.Participants); g.ParticipantCount <= 0 {
		g.ParticipantCount = n
	} else if n > g.ParticipantCount {
		g.ParticipantCount = n
	}
	return g
}

// participantAction maps Lite's action param to whatsmeow.
func participantAction(action string) (whatsmeow.ParticipantChange, string, error) {
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "add":
		return whatsmeow.ParticipantChangeAdd, "/group/participants", nil
	case "remove":
		return whatsmeow.ParticipantChangeRemove, "/group/participants/remove", nil
	case "promote":
		return whatsmeow.ParticipantChangePromote, "/group/participants/promote", nil
	case "demote":
		return whatsmeow.ParticipantChangeDemote, "/group/participants/demote", nil
	default:
		return "", "", &ValidationError{Msg: "unknown participant action: " + action}
	}
}

// requestDecision maps Lite's decision param to whatsmeow.
func requestDecision(decision string) (whatsmeow.ParticipantRequestChange, error) {
	switch strings.ToLower(strings.TrimSpace(decision)) {
	case "approve":
		return whatsmeow.ParticipantChangeApprove, nil
	case "reject":
		return whatsmeow.ParticipantChangeReject, nil
	default:
		return "", &ValidationError{Msg: "unknown participant-request decision: " + decision}
	}
}

// isGroupJID reports whether a JID is a group JID (Lite isGroupJid).
func isGroupJID(jid string) bool {
	return strings.HasSuffix(strings.ToLower(strings.TrimSpace(jid)), "@g.us")
}

// --- per-device groups ---

// ListGroups lists the groups one device has joined (Lite
// listDeviceGroups → GOWA GET /user/my/groups). An unconnected device
// surfaces GOWA's own outcome (the usecase panics MustLogin — the
// Fiber recovery middleware renders it; the smoke test records the
// exact status).
func (s *GroupService) ListGroups(ctx context.Context, actor *store.SessionUser, deviceID, connectionID string) ([]types.GroupInfo, error) {
	target, err := s.resolve(ctx, actor, deviceID, connectionID)
	if err != nil {
		return nil, err
	}
	if target.Embedded {
		devCtx, err := s.embeddedCtx(ctx, target)
		if err != nil {
			return nil, err
		}
		resp, err := s.lister.MyListGroups(devCtx, domainUser.MyListGroupsRequest{})
		if err != nil {
			return nil, err
		}
		return normalizeGroups(resp.Data), nil
	}
	var resp domainUser.MyListGroupsResponse
	if err := target.Client.FetchForDevice(ctx, http.MethodGet, "/user/my/groups", nil, nil, &resp, target.GatewayID); err != nil {
		return nil, err
	}
	return normalizeGroups(resp.Data), nil
}

// normalizeGroups maps GOWA v10 group summaries onto the types.GroupInfo
// shape the Lite API has always returned. v10 lists carry no roster or
// settings; ParticipantCount is the summary count.
func normalizeGroups(summaries []domainUser.GroupSummary) []types.GroupInfo {
	groups := make([]types.GroupInfo, 0, len(summaries))
	for _, s := range summaries {
		jid, _ := types.ParseJID(s.JID)
		groups = append(groups, normalizeGroupCount(types.GroupInfo{
			JID:              jid,
			GroupName:        types.GroupName{Name: s.Name},
			GroupCreated:     s.CreatedAt,
			ParticipantCount: s.ParticipantCount,
		}))
	}
	return groups
}

// groupInfoFromResponse maps the v10 snake_case group summary onto
// types.GroupInfo. The member roster is no longer embedded (read
// /group/participants); Participants stays empty.
func groupInfoFromResponse(resp domainGroup.GroupInfoResponse) types.GroupInfo {
	jid, _ := types.ParseJID(resp.JID)
	owner, _ := types.ParseJID(resp.OwnerJID)
	ownerPN, _ := types.ParseJID(resp.OwnerPN)
	linked, _ := types.ParseJID(resp.LinkedParentJID)
	return normalizeGroupCount(types.GroupInfo{
		JID:               jid,
		OwnerJID:          owner,
		OwnerPN:           ownerPN,
		GroupName:         types.GroupName{Name: resp.Name, NameSetAt: resp.NameSetAt},
		GroupTopic:        types.GroupTopic{Topic: resp.Topic, TopicSetAt: resp.TopicSetAt, TopicDeleted: resp.TopicDeleted},
		GroupLocked:       types.GroupLocked{IsLocked: resp.IsLocked},
		GroupAnnounce:     types.GroupAnnounce{IsAnnounce: resp.IsAnnounce},
		GroupEphemeral:    types.GroupEphemeral{IsEphemeral: resp.IsEphemeral, DisappearingTimer: resp.DisappearingTimer},
		GroupIncognito:    types.GroupIncognito{IsIncognito: resp.IsIncognito},
		GroupParent:       types.GroupParent{IsParent: resp.IsParent},
		GroupLinkedParent: types.GroupLinkedParent{LinkedParentJID: linked},
		GroupIsDefaultSub: types.GroupIsDefaultSub{IsDefaultSubGroup: resp.IsDefaultSubGroup},
		GroupMembershipApprovalMode: types.GroupMembershipApprovalMode{
			IsJoinApprovalRequired: resp.IsJoinApprovalRequired,
		},
		AddressingMode:     types.AddressingMode(resp.AddressingMode),
		GroupCreated:       resp.CreatedAt,
		CreatorCountryCode: resp.CreatorCountryCode,
		ParticipantCount:   resp.ParticipantCount,
		MemberAddMode:      types.GroupMemberAddMode(resp.MemberAddMode),
		Suspended:          resp.IsSuspended,
	})
}

// CreateGroup creates a group on one device (Lite createDeviceGroup).
// The title is required; participants are strings only (Lite
// parseParticipants — empty entries dropped, empty list allowed).
func (s *GroupService) CreateGroup(ctx context.Context, actor *store.SessionUser, deviceID, connectionID, title string, participants []string) (string, error) {
	target, err := s.resolve(ctx, actor, deviceID, connectionID)
	if err != nil {
		return "", err
	}
	title = strings.TrimSpace(title)
	if title == "" {
		return "", &ValidationError{Msg: "group title is required"}
	}
	clean := make([]string, 0, len(participants))
	for _, p := range participants {
		if p = strings.TrimSpace(p); p != "" {
			clean = append(clean, p)
		}
	}
	if target.Embedded {
		devCtx, err := s.embeddedCtx(ctx, target)
		if err != nil {
			return "", err
		}
		return convertGowaResult(s.groups.CreateGroup(devCtx, domainGroup.CreateGroupRequest{Title: title, Participants: clean}))
	}
	var out struct {
		GroupID string `json:"group_id"`
	}
	err = target.Client.FetchForDevice(ctx, http.MethodPost, "/group", nil,
		map[string]any{"title": title, "participants": clean}, &out, target.GatewayID)
	if err != nil {
		return "", err
	}
	return out.GroupID, nil
}

// JoinGroupWithLink joins a group by invite link (Lite
// joinGroupWithLink). The link is required.
func (s *GroupService) JoinGroupWithLink(ctx context.Context, actor *store.SessionUser, deviceID, connectionID, link string) (string, error) {
	target, err := s.resolve(ctx, actor, deviceID, connectionID)
	if err != nil {
		return "", err
	}
	link = strings.TrimSpace(link)
	if link == "" {
		return "", &ValidationError{Msg: "invite link is required"}
	}
	if target.Embedded {
		devCtx, err := s.embeddedCtx(ctx, target)
		if err != nil {
			return "", err
		}
		return convertGowaResult(s.groups.JoinGroupWithLink(devCtx, domainGroup.JoinGroupWithLinkRequest{Link: link}))
	}
	var out struct {
		GroupID string `json:"group_id"`
	}
	err = target.Client.FetchForDevice(ctx, http.MethodPost, "/group/join-with-link", nil,
		map[string]any{"link": link}, &out, target.GatewayID)
	if err != nil {
		return "", err
	}
	return out.GroupID, nil
}

// GroupInfoFromLink previews a group from its invite link (Lite
// getGroupInfoFromLink). The link is required.
func (s *GroupService) GroupInfoFromLink(ctx context.Context, actor *store.SessionUser, deviceID, connectionID, link string) (domainGroup.GetGroupInfoFromLinkResponse, error) {
	target, err := s.resolve(ctx, actor, deviceID, connectionID)
	if err != nil {
		return domainGroup.GetGroupInfoFromLinkResponse{}, err
	}
	link = strings.TrimSpace(link)
	if link == "" {
		return domainGroup.GetGroupInfoFromLinkResponse{}, &ValidationError{Msg: "invite link is required"}
	}
	if target.Embedded {
		devCtx, err := s.embeddedCtx(ctx, target)
		if err != nil {
			return domainGroup.GetGroupInfoFromLinkResponse{}, err
		}
		return convertGowaResult(s.groups.GetGroupInfoFromLink(devCtx, domainGroup.GetGroupInfoFromLinkRequest{Link: link}))
	}
	var out domainGroup.GetGroupInfoFromLinkResponse
	err = target.Client.FetchForDevice(ctx, http.MethodGet, "/group/info-from-link",
		map[string]string{"link": link}, nil, &out, target.GatewayID)
	if err != nil {
		return domainGroup.GetGroupInfoFromLinkResponse{}, err
	}
	return out, nil
}

// GroupInfo returns one group's info (Lite getGroupInfo → GOWA
// /group/info). The group id is required.
func (s *GroupService) GroupInfo(ctx context.Context, actor *store.SessionUser, deviceID, connectionID, groupID string) (types.GroupInfo, error) {
	target, err := s.resolve(ctx, actor, deviceID, connectionID)
	if err != nil {
		return types.GroupInfo{}, err
	}
	if err := requireGroupID(groupID); err != nil {
		return types.GroupInfo{}, err
	}
	if target.Embedded {
		devCtx, err := s.embeddedCtx(ctx, target)
		if err != nil {
			return types.GroupInfo{}, err
		}
		resp, err := s.groups.GroupInfo(devCtx, domainGroup.GroupInfoRequest{GroupID: groupID})
		if err != nil {
			return types.GroupInfo{}, err
		}
		return groupInfoFromResponse(resp), nil
	}
	var resp domainGroup.GroupInfoResponse
	if err := target.Client.FetchForDevice(ctx, http.MethodGet, "/group/info",
		map[string]string{"group_id": groupID}, nil, &resp, target.GatewayID); err != nil {
		return types.GroupInfo{}, err
	}
	return groupInfoFromResponse(resp), nil
}

// LeaveGroup leaves a group on one device (Lite leaveGroup).
func (s *GroupService) LeaveGroup(ctx context.Context, actor *store.SessionUser, deviceID, connectionID, groupID string) error {
	target, err := s.resolve(ctx, actor, deviceID, connectionID)
	if err != nil {
		return err
	}
	if err := requireGroupID(groupID); err != nil {
		return err
	}
	if target.Embedded {
		devCtx, err := s.embeddedCtx(ctx, target)
		if err != nil {
			return err
		}
		return convertGowaError(s.groups.LeaveGroup(devCtx, domainGroup.LeaveGroupRequest{GroupID: groupID}))
	}
	return target.Client.FetchForDevice(ctx, http.MethodPost, "/group/leave", nil,
		map[string]any{"group_id": groupID}, nil, target.GatewayID)
}

// ParticipantsResult is the Lite participants wire shape. GOWA v10
// paginates its own response ({data, pagination, group_id, name});
// the Lite API keeps the pre-v10 {group_id, name, participants} the
// vendored UI consumes.
type ParticipantsResult struct {
	GroupID      string                         `json:"group_id"`
	Name         string                         `json:"name"`
	Participants []domainGroup.GroupParticipant `json:"participants"`
}

func participantsResult(resp domainGroup.GetGroupParticipantsResponse) ParticipantsResult {
	participants := resp.Data
	if participants == nil {
		participants = []domainGroup.GroupParticipant{}
	}
	return ParticipantsResult{GroupID: resp.GroupID, Name: resp.Name, Participants: participants}
}

// ListParticipants lists one group's participants (Lite
// listGroupParticipants).
func (s *GroupService) ListParticipants(ctx context.Context, actor *store.SessionUser, deviceID, connectionID, groupID string) (ParticipantsResult, error) {
	target, err := s.resolve(ctx, actor, deviceID, connectionID)
	if err != nil {
		return ParticipantsResult{}, err
	}
	if err := requireGroupID(groupID); err != nil {
		return ParticipantsResult{}, err
	}
	if target.Embedded {
		devCtx, err := s.embeddedCtx(ctx, target)
		if err != nil {
			return ParticipantsResult{}, err
		}
		resp, err := s.groups.GetGroupParticipants(devCtx, domainGroup.GetGroupParticipantsRequest{GroupID: groupID})
		if err != nil {
			return ParticipantsResult{}, err
		}
		return participantsResult(resp), nil
	}
	var out domainGroup.GetGroupParticipantsResponse
	err = target.Client.FetchForDevice(ctx, http.MethodGet, "/group/participants",
		map[string]string{"group_id": groupID}, nil, &out, target.GatewayID)
	if err != nil {
		return ParticipantsResult{}, err
	}
	return participantsResult(out), nil
}

// ExportParticipants returns the participants CSV (filename +
// bytes), mirroring GOWA's ExportParticipants columns
// (participant_jid, phone_number, lid, display_name, role) — Lite's
// exportGroupParticipants streams the gateway's CSV verbatim.
func (s *GroupService) ExportParticipants(ctx context.Context, actor *store.SessionUser, deviceID, connectionID, groupID string) (string, []byte, error) {
	target, err := s.resolve(ctx, actor, deviceID, connectionID)
	if err != nil {
		return "", nil, err
	}
	if err := requireGroupID(groupID); err != nil {
		return "", nil, err
	}
	if target.Embedded {
		devCtx, err := s.embeddedCtx(ctx, target)
		if err != nil {
			return "", nil, err
		}
		resp, err := s.groups.GetGroupParticipants(devCtx, domainGroup.GetGroupParticipantsRequest{GroupID: groupID})
		if err != nil {
			return "", nil, err
		}
		return participantsCSVFilename(resp.GroupID), participantsCSV(resp), nil
	}
	ct, data, err := target.Client.FetchRawForDevice(ctx, http.MethodGet, "/group/participants/export",
		map[string]string{"group_id": groupID}, target.GatewayID)
	if err != nil {
		return "", nil, err
	}
	_ = ct
	return participantsCSVFilename(groupID), data, nil
}

// participantsCSVFilename is GOWA's export filename (ui/rest/group.go).
func participantsCSVFilename(groupID string) string {
	safe := strings.ReplaceAll(groupID, "@", "_")
	return fmt.Sprintf("group-%s-participants.csv", safe)
}

// participantsCSV renders the export CSV with GOWA's columns and
// spreadsheet-safe cells (ui/rest/group.go spreadsheetSafeCell —
// formula prefixes get a leading apostrophe).
func participantsCSV(resp domainGroup.GetGroupParticipantsResponse) []byte {
	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	_ = w.Write([]string{"participant_jid", "phone_number", "lid", "display_name", "role"})
	for _, p := range resp.Data {
		role := "member"
		if p.IsSuperAdmin {
			role = "super_admin"
		} else if p.IsAdmin {
			role = "admin"
		}
		_ = w.Write([]string{
			spreadsheetSafeCell(p.JID), spreadsheetSafeCell(p.PhoneNumber),
			spreadsheetSafeCell(p.LID), spreadsheetSafeCell(p.DisplayName),
			spreadsheetSafeCell(role),
		})
	}
	w.Flush()
	return buf.Bytes()
}

// spreadsheetSafeCell prefixes spreadsheet-formula cells (copied
// from ui/rest/group.go — the export must byte-match GOWA's).
func spreadsheetSafeCell(value string) string {
	trimmed := strings.TrimLeft(value, " \t\r\n")
	safe := formulaAfterSeparator.ReplaceAllString(value, "${1}'${2}${3}")
	first, _ := utf8.DecodeRuneInString(trimmed)
	switch first {
	case '=', '+', '-', '@', '\uFF1D', '\uFF0B', '\uFF0D', '\uFF20':
		return "'" + safe
	default:
		return safe
	}
}

// formulaAfterSeparator matches a separator or line break, optional
// spaces, and a formula prefix that would start the next cell (copied
// from ui/rest/group.go).
var formulaAfterSeparator = regexp.MustCompile(`([;,\t\r\n])( *)([=+\-@\x{FF1D}\x{FF0B}\x{FF0D}\x{FF20}])`)

// ManageParticipants runs one participant action (add/remove/promote/
// demote) on a group (Lite manageGroupParticipants). The action must
// be known; the group id and >= 1 participant are required.
func (s *GroupService) ManageParticipants(ctx context.Context, actor *store.SessionUser, deviceID, connectionID, groupID, action string, participants []string) ([]domainGroup.ParticipantStatus, error) {
	target, err := s.resolve(ctx, actor, deviceID, connectionID)
	if err != nil {
		return nil, err
	}
	if err := requireGroupID(groupID); err != nil {
		return nil, err
	}
	change, remotePath, err := participantAction(action)
	if err != nil {
		return nil, err
	}
	clean, err := requireParticipants(participants)
	if err != nil {
		return nil, err
	}
	if target.Embedded {
		devCtx, err := s.embeddedCtx(ctx, target)
		if err != nil {
			return nil, err
		}
		return convertGowaResult(s.groups.ManageParticipant(devCtx, domainGroup.ParticipantRequest{
			GroupID: groupID, Participants: clean, Action: change,
		}))
	}
	var out []domainGroup.ParticipantStatus
	err = target.Client.FetchForDevice(ctx, http.MethodPost, remotePath, nil,
		map[string]any{"group_id": groupID, "participants": clean}, &out, target.GatewayID)
	if err != nil {
		return nil, err
	}
	if out == nil {
		out = []domainGroup.ParticipantStatus{}
	}
	return out, nil
}

// ListParticipantRequests lists a group's pending join requests
// (Lite listParticipantRequests). An empty list is [] (never null).
func (s *GroupService) ListParticipantRequests(ctx context.Context, actor *store.SessionUser, deviceID, connectionID, groupID string) ([]domainGroup.GetGroupRequestParticipantsResponse, error) {
	target, err := s.resolve(ctx, actor, deviceID, connectionID)
	if err != nil {
		return nil, err
	}
	if err := requireGroupID(groupID); err != nil {
		return nil, err
	}
	if target.Embedded {
		devCtx, err := s.embeddedCtx(ctx, target)
		if err != nil {
			return nil, err
		}
		page, err := s.groups.GetGroupRequestParticipants(devCtx, domainGroup.GetGroupRequestParticipantsRequest{GroupID: groupID})
		if err != nil {
			return nil, err
		}
		if page.Data == nil {
			page.Data = []domainGroup.GetGroupRequestParticipantsResponse{}
		}
		return page.Data, nil
	}
	var page domainGroup.GroupJoinRequestsResponse
	err = target.Client.FetchForDevice(ctx, http.MethodGet, "/group/participant-requests",
		map[string]string{"group_id": groupID}, nil, &page, target.GatewayID)
	if err != nil {
		return nil, err
	}
	if page.Data == nil {
		page.Data = []domainGroup.GetGroupRequestParticipantsResponse{}
	}
	return page.Data, nil
}

// DecideParticipantRequests approves or rejects join requests (Lite
// decideParticipantRequests). The decision must be approve/reject;
// the group id and >= 1 participant are required.
func (s *GroupService) DecideParticipantRequests(ctx context.Context, actor *store.SessionUser, deviceID, connectionID, groupID, decision string, participants []string) ([]domainGroup.ParticipantStatus, error) {
	target, err := s.resolve(ctx, actor, deviceID, connectionID)
	if err != nil {
		return nil, err
	}
	if err := requireGroupID(groupID); err != nil {
		return nil, err
	}
	change, err := requestDecision(decision)
	if err != nil {
		return nil, err
	}
	clean, err := requireParticipants(participants)
	if err != nil {
		return nil, err
	}
	if target.Embedded {
		devCtx, err := s.embeddedCtx(ctx, target)
		if err != nil {
			return nil, err
		}
		return convertGowaResult(s.groups.ManageGroupRequestParticipants(devCtx, domainGroup.GroupRequestParticipantsRequest{
			GroupID: groupID, Participants: clean, Action: change,
		}))
	}
	var out []domainGroup.ParticipantStatus
	err = target.Client.FetchForDevice(ctx, http.MethodPost,
		"/group/participant-requests/"+strings.ToLower(strings.TrimSpace(decision)), nil,
		map[string]any{"group_id": groupID, "participants": clean}, &out, target.GatewayID)
	if err != nil {
		return nil, err
	}
	if out == nil {
		out = []domainGroup.ParticipantStatus{}
	}
	return out, nil
}

// SetGroupName renames a group (Lite renameGroup). The group id and
// the name are required.
func (s *GroupService) SetGroupName(ctx context.Context, actor *store.SessionUser, deviceID, connectionID, groupID, name string) error {
	target, err := s.resolve(ctx, actor, deviceID, connectionID)
	if err != nil {
		return err
	}
	if err := requireGroupID(groupID); err != nil {
		return err
	}
	if strings.TrimSpace(name) == "" {
		return &ValidationError{Msg: "group name is required"}
	}
	if target.Embedded {
		devCtx, err := s.embeddedCtx(ctx, target)
		if err != nil {
			return err
		}
		return convertGowaError(s.groups.SetGroupName(devCtx, domainGroup.SetGroupNameRequest{GroupID: groupID, Name: name}))
	}
	return target.Client.FetchForDevice(ctx, http.MethodPost, "/group/name", nil,
		map[string]any{"group_id": groupID, "name": name}, nil, target.GatewayID)
}

// SetGroupTopic sets a group's topic/description (Lite
// updateGroupTopic). The group id is required; an empty topic clears
// it (GOWA semantics).
func (s *GroupService) SetGroupTopic(ctx context.Context, actor *store.SessionUser, deviceID, connectionID, groupID, topic string) error {
	target, err := s.resolve(ctx, actor, deviceID, connectionID)
	if err != nil {
		return err
	}
	if err := requireGroupID(groupID); err != nil {
		return err
	}
	if target.Embedded {
		devCtx, err := s.embeddedCtx(ctx, target)
		if err != nil {
			return err
		}
		return convertGowaError(s.groups.SetGroupTopic(devCtx, domainGroup.SetGroupTopicRequest{GroupID: groupID, Topic: topic}))
	}
	return target.Client.FetchForDevice(ctx, http.MethodPost, "/group/topic", nil,
		map[string]any{"group_id": groupID, "topic": topic}, nil, target.GatewayID)
}

// SetGroupLocked locks/unlocks a group (Lite setGroupLocked). The
// group id is required.
func (s *GroupService) SetGroupLocked(ctx context.Context, actor *store.SessionUser, deviceID, connectionID, groupID string, locked bool) error {
	target, err := s.resolve(ctx, actor, deviceID, connectionID)
	if err != nil {
		return err
	}
	if err := requireGroupID(groupID); err != nil {
		return err
	}
	if target.Embedded {
		devCtx, err := s.embeddedCtx(ctx, target)
		if err != nil {
			return err
		}
		return convertGowaError(s.groups.SetGroupLocked(devCtx, domainGroup.SetGroupLockedRequest{GroupID: groupID, Locked: locked}))
	}
	return target.Client.FetchForDevice(ctx, http.MethodPost, "/group/locked", nil,
		map[string]any{"group_id": groupID, "locked": locked}, nil, target.GatewayID)
}

// SetGroupAnnounce sets announce-only mode (Lite setGroupAnnounce).
// The group id is required.
func (s *GroupService) SetGroupAnnounce(ctx context.Context, actor *store.SessionUser, deviceID, connectionID, groupID string, announce bool) error {
	target, err := s.resolve(ctx, actor, deviceID, connectionID)
	if err != nil {
		return err
	}
	if err := requireGroupID(groupID); err != nil {
		return err
	}
	if target.Embedded {
		devCtx, err := s.embeddedCtx(ctx, target)
		if err != nil {
			return err
		}
		return convertGowaError(s.groups.SetGroupAnnounce(devCtx, domainGroup.SetGroupAnnounceRequest{GroupID: groupID, Announce: announce}))
	}
	return target.Client.FetchForDevice(ctx, http.MethodPost, "/group/announce", nil,
		map[string]any{"group_id": groupID, "announce": announce}, nil, target.GatewayID)
}

// SetGroupMemberAddMode sets who may add members (upstream v10.5
// POST /group/member-add-mode): "admin_add" or "all_member_add".
// Validation mirrors upstream ValidateSetGroupMemberAddMode so a bad
// mode is a 400 before any gateway call, embedded or remote.
func (s *GroupService) SetGroupMemberAddMode(ctx context.Context, actor *store.SessionUser, deviceID, connectionID, groupID, mode string) error {
	target, err := s.resolve(ctx, actor, deviceID, connectionID)
	if err != nil {
		return err
	}
	if err := requireGroupID(groupID); err != nil {
		return err
	}
	mode = strings.TrimSpace(mode)
	if mode != string(types.GroupMemberAddModeAdmin) && mode != string(types.GroupMemberAddModeAllMember) {
		return &ValidationError{Msg: "member_add_mode must be admin_add or all_member_add"}
	}
	if target.Embedded {
		devCtx, err := s.embeddedCtx(ctx, target)
		if err != nil {
			return err
		}
		return convertGowaError(s.groups.SetGroupMemberAddMode(devCtx, domainGroup.SetGroupMemberAddModeRequest{GroupID: groupID, MemberAddMode: mode}))
	}
	return target.Client.FetchForDevice(ctx, http.MethodPost, "/group/member-add-mode", nil,
		map[string]any{"group_id": groupID, "member_add_mode": mode}, nil, target.GatewayID)
}

// SetGroupJoinApproval sets whether joining via invite link needs
// admin approval (upstream v10.5 POST /group/join-approval).
func (s *GroupService) SetGroupJoinApproval(ctx context.Context, actor *store.SessionUser, deviceID, connectionID, groupID string, joinApproval bool) error {
	target, err := s.resolve(ctx, actor, deviceID, connectionID)
	if err != nil {
		return err
	}
	if err := requireGroupID(groupID); err != nil {
		return err
	}
	if target.Embedded {
		devCtx, err := s.embeddedCtx(ctx, target)
		if err != nil {
			return err
		}
		return convertGowaError(s.groups.SetGroupJoinApproval(devCtx, domainGroup.SetGroupJoinApprovalRequest{GroupID: groupID, JoinApproval: &joinApproval}))
	}
	return target.Client.FetchForDevice(ctx, http.MethodPost, "/group/join-approval", nil,
		map[string]any{"group_id": groupID, "join_approval": joinApproval}, nil, target.GatewayID)
}

// GetGroupInviteLink returns a group's invite link (Lite
// getGroupInviteLink). The group id is required. The reset=true
// groups:manage gate lives in the handler (Lite enforces it in
// group-operations, next to the route guard).
func (s *GroupService) GetGroupInviteLink(ctx context.Context, actor *store.SessionUser, deviceID, connectionID, groupID string, reset bool) (domainGroup.GetGroupInviteLinkResponse, error) {
	target, err := s.resolve(ctx, actor, deviceID, connectionID)
	if err != nil {
		return domainGroup.GetGroupInviteLinkResponse{}, err
	}
	if err := requireGroupID(groupID); err != nil {
		return domainGroup.GetGroupInviteLinkResponse{}, err
	}
	if target.Embedded {
		devCtx, err := s.embeddedCtx(ctx, target)
		if err != nil {
			return domainGroup.GetGroupInviteLinkResponse{}, err
		}
		return convertGowaResult(s.groups.GetGroupInviteLink(devCtx, domainGroup.GetGroupInviteLinkRequest{GroupID: groupID, Reset: reset}))
	}
	var out domainGroup.GetGroupInviteLinkResponse
	query := map[string]string{"group_id": groupID}
	if reset {
		query["reset"] = "true"
	}
	err = target.Client.FetchForDevice(ctx, http.MethodGet, "/group/invite-link", query, nil, &out, target.GatewayID)
	if err != nil {
		return domainGroup.GetGroupInviteLinkResponse{}, err
	}
	return out, nil
}

// SetGroupPhoto sets (or, with a nil upload, removes) a group's photo
// (Lite updateGroupPhoto). The group id is required. The bytes are
// wrapped in a multipart FileHeader for the GOWA usecase — the
// usecase's Photo field is the only bytes path it offers (PhotoURL is
// MCP-only).
func (s *GroupService) SetGroupPhoto(ctx context.Context, actor *store.SessionUser, deviceID, connectionID, groupID string, upload *GroupPhotoUpload) (string, error) {
	target, err := s.resolve(ctx, actor, deviceID, connectionID)
	if err != nil {
		return "", err
	}
	if err := requireGroupID(groupID); err != nil {
		return "", err
	}
	if target.Embedded {
		devCtx, err := s.embeddedCtx(ctx, target)
		if err != nil {
			return "", err
		}
		req := domainGroup.SetGroupPhotoRequest{GroupID: groupID}
		if upload != nil && len(upload.Data) > 0 {
			fh, err := fileHeaderFromBytes(upload.Filename, upload.Data)
			if err != nil {
				return "", err
			}
			req.Photo = fh
		}
		return convertGowaResult(s.groups.SetGroupPhoto(devCtx, req))
	}
	if upload == nil || len(upload.Data) == 0 {
		var out domainGroup.SetGroupPhotoResponse
		err = target.Client.FetchForDevice(ctx, http.MethodPost, "/group/photo", nil,
			map[string]any{"group_id": groupID}, &out, target.GatewayID)
		if err != nil {
			return "", err
		}
		return out.PictureID, nil
	}
	fh, err := fileHeaderFromBytes(upload.Filename, upload.Data)
	if err != nil {
		return "", err
	}
	var out domainGroup.SetGroupPhotoResponse
	err = target.Client.PostMultipartForDevice(ctx, "/group/photo", "photo", fh,
		map[string]string{"group_id": groupID}, &out, target.GatewayID)
	if err != nil {
		return "", err
	}
	return out.PictureID, nil
}

// fileHeaderFromBytes builds a working *multipart.FileHeader over
// in-memory bytes (parsed back through a multipart reader, so Open()
// serves the bytes — the same shape a real upload produces).
func fileHeaderFromBytes(filename string, data []byte) (*multipart.FileHeader, error) {
	if filename == "" {
		filename = "upload.png"
	}
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	part, err := w.CreateFormFile("photo", filename)
	if err != nil {
		return nil, err
	}
	if _, err := part.Write(data); err != nil {
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	r := multipart.NewReader(&buf, w.Boundary())
	form, err := r.ReadForm(int64(len(data)) + (1 << 20))
	if err != nil {
		return nil, err
	}
	files := form.File["photo"]
	if len(files) == 0 {
		return nil, errors.New("lite groups: could not build upload file header")
	}
	return files[0], nil
}

// --- unified directory ---

// userDevicePairs resolves the caller's device-pair filter (Lite
// pairsForUser — analytics.go): nil = unrestricted (empty grant),
// otherwise the parsed, deduped (connection, device) pairs. A nil
// actor is NOT unrestricted (grant parity PR-D): callers fail it
// closed before consulting pairs (directory/unread return empty).
func userDevicePairs(user *store.SessionUser) []store.DeviceAccessPair {
	if user == nil || len(user.AllowedDevicePairs) == 0 {
		return nil
	}
	return store.NormalizeDeviceAccessEntries(user.AllowedDevicePairs)
}

// validateDeviceSelector enforces the tenancy contract on an
// explicit ?deviceIds= selection (Instinct batches 1-4 item 8): a
// selected device that is not in the caller's tenant (cross-tenant
// or unknown — indistinguishable) is 404, an in-tenant device
// outside the caller's grant is 403 DEVICE_FORBIDDEN. Previously
// any out-of-grant selection was 403, leaking that a cross-tenant
// device id exists.
// validateDeviceSelector: deterministic precedence for mixed
// selectors — any cross-tenant/unknown id yields 404 even when an
// in-tenant ungranted id is also present (404 wins over 403).
func validateDeviceSelector(selected map[string]bool, scoped []ScopedDevice, pairs []store.DeviceAccessPair, restricted bool) error {
	forbidden := false
	for raw := range selected {
		p := store.ParseDeviceAccessEntry(raw)
		found, granted := false, false
		for _, dev := range scoped {
			if dev.StorageID != p.DeviceID || (p.ConnectionID != "" && p.ConnectionID != dev.ConnectionID) {
				continue
			}
			found = true
			if !restricted || pairAllowed(pairs, dev.ConnectionID, dev.StorageID) {
				granted = true
			}
		}
		if !found {
			return store.ErrNotFound
		}
		if !granted {
			forbidden = true
		}
	}
	if forbidden {
		return ErrDeviceForbidden
	}
	return nil
}

// ListUnifiedGroups returns the unified groups directory (Lite
// listUnifiedDirectory): one entry per group JID across the caller's
// devices, deduped by normalized (lowercased) JID, with unread counts
// from the message cache. deviceIDs is the ?deviceIds= filter (scoped
// "connection::device" keys or bare ids, Lite matchesSelectedDevice);
// a requested id outside the tenant is 404, in-tenant but outside
// the caller's allowed pairs is 403 DEVICE_FORBIDDEN. A failing device lands in device_errors, never
// fails the directory. Devices that are not logged in / connected
// are skipped (Lite).
//
// Grant parity PR-D: items/accounts/total_unread walk granted devices
// only (empty grant = unrestricted, bare = any connection, scoped =
// exact, no supervisor bypass); a nil actor fails closed to an empty
// directory (never the tenant's); down-gateway connection errors are
// grant-scoped like the chat list's.
func (s *GroupService) ListUnifiedGroups(ctx context.Context, user *store.SessionUser, deviceIDs []string) (*UnifiedGroupsResult, error) {
	tenantID, _, err := TenantFromSession(ctx)
	if err != nil {
		return nil, err
	}
	pairs := userDevicePairs(user)
	restricted := grantRestricted(user)
	selected := map[string]bool{}
	for _, raw := range deviceIDs {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		selected[raw] = true
	}
	scoped, connErrs, err := s.devices.ListScopedDevices(ctx)
	if err != nil {
		return nil, err
	}
	// Tenancy first (404 cross-tenant/unknown), then grant (403).
	if err := validateDeviceSelector(selected, scoped, pairs, restricted); err != nil {
		return nil, err
	}
	if user == nil {
		scoped, connErrs = nil, nil
	} else if restricted {
		connErrs = grantScopedConnectionErrors(ctx, s.st, tenantID, user, connErrs)
	}
	// Accounts surface (Lite listDevicesForAllConnections): the
	// caller's accounts, filtered to the requested devices.
	accounts, err := s.devices.ListUnifiedAccounts(ctx, user)
	if err != nil {
		return nil, err
	}
	target := make([]ScopedDevice, 0, len(scoped))
	for _, dev := range scoped {
		if dev.State != "logged_in" && dev.State != "connected" {
			continue
		}
		if restricted && !pairAllowed(pairs, dev.ConnectionID, dev.StorageID) {
			continue
		}
		if len(selected) > 0 && !matchesSelectedDevice(dev, selected, scoped) {
			continue
		}
		target = append(target, dev)
	}
	filteredAccounts := make([]AccountSummary, 0, len(accounts))
	for _, a := range accounts {
		if restricted && !pairAllowed(pairs, a.ConnectionID, a.ID) {
			continue
		}
		if len(selected) > 0 {
			ok := false
			for _, raw := range deviceIDs {
				p := store.ParseDeviceAccessEntry(strings.TrimSpace(raw))
				if (p.ConnectionID == "" || p.ConnectionID == a.ConnectionID) && p.DeviceID == a.ID {
					ok = true
					break
				}
			}
			if !ok {
				continue
			}
		}
		filteredAccounts = append(filteredAccounts, a)
	}

	// Per-device group fetch; a failing device contributes a device
	// error, never a failed directory (Lite).
	type deviceGroups struct {
		dev    ScopedDevice
		groups []types.GroupInfo
	}
	fetched := make([]deviceGroups, 0, len(target))
	// Connection errors are directory-level (Lite maps them to
	// device_id "" + the connection name).
	deviceErrors := make([]UnifiedDeviceError, 0, len(connErrs))
	for _, ce := range connErrs {
		deviceErrors = append(deviceErrors, UnifiedDeviceError{
			DeviceID: "", DisplayName: ce.ConnectionName, Message: ce.Message,
		})
	}
	for _, dev := range target {
		groups, err := s.listGroupsForScoped(ctx, dev)
		if err != nil {
			deviceErrors = append(deviceErrors, UnifiedDeviceError{
				DeviceID:    dev.StorageID,
				DisplayName: firstNonEmpty(dev.DisplayName, dev.StorageID),
				Message:     err.Error(),
			})
			fetched = append(fetched, deviceGroups{dev: dev, groups: nil})
			continue
		}
		fetched = append(fetched, deviceGroups{dev: dev, groups: groups})
	}
	// Unread counts, batched per listed group (same store call as the
	// inbox's cachedEnrichment).
	refs := make([]store.CachedChatRef, 0)
	for _, fg := range fetched {
		for _, g := range fg.groups {
			refs = append(refs, store.CachedChatRef{
				ConnectionID: fg.dev.ConnectionID, DeviceID: fg.dev.StorageID,
				ChatJID: g.JID.String(),
			})
		}
	}
	unread := map[string]int{}
	if len(refs) > 0 && user != nil && user.User != nil {
		if m, err := s.st.GetUnreadCounts(ctx, tenantID, user.User.ID, refs); err == nil {
			unread = m
		}
	}

	// Merge by normalized JID (Lite deduplicateUnifiedDirectoryItems).
	merged := map[string]*UnifiedGroupItem{}
	var order []string
	for _, fg := range fetched {
		for _, g := range fg.groups {
			key := strings.ToLower(strings.TrimSpace(g.JID.String()))
			if key == "" {
				continue
			}
			acc := UnifiedDirectoryAccountRef{
				ConnectionID: fg.dev.ConnectionID, DeviceID: fg.dev.StorageID,
				DeviceDisplayName: firstNonEmpty(fg.dev.DisplayName, fg.dev.StorageID),
				DeviceState:       fg.dev.State,
			}
			count := g.ParticipantCount
			name := g.GroupName.Name
			if name == "" {
				name = g.JID.String()
			}
			u := unread[store.CachedChatKey(store.CachedChatRef{
				ConnectionID: fg.dev.ConnectionID, DeviceID: fg.dev.StorageID, ChatJID: g.JID.String(),
			})]
			existing, ok := merged[key]
			if !ok {
				item := &UnifiedGroupItem{
					Kind: "group", ConnectionID: fg.dev.ConnectionID, DeviceID: fg.dev.StorageID,
					DeviceDisplayName: acc.DeviceDisplayName, DeviceState: fg.dev.State,
					Accounts: []UnifiedDirectoryAccountRef{acc},
					JID:      key, Name: name, ParticipantCount: count, UnreadCount: u, Group: g,
				}
				merged[key] = item
				order = append(order, key)
				continue
			}
			if !containsAccount(existing.Accounts, acc) {
				existing.Accounts = append(existing.Accounts, acc)
			}
			sort.Slice(existing.Accounts, func(i, j int) bool {
				return existing.Accounts[i].DeviceDisplayName < existing.Accounts[j].DeviceDisplayName
			})
			prevMax := existing.ParticipantCount
			if count > existing.ParticipantCount {
				existing.ParticipantCount = count
			}
			existing.UnreadCount += u
			// Prefer a real name over a JID fallback, and a richer
			// group record (Lite's mergedName / preferIncomingGroup).
			if isFallbackName(existing.Name, key) && !isFallbackName(name, key) {
				existing.Name = name
			}
			// Lite's merged topic is existing || incoming, computed
			// before any record replacement below.
			mergedTopic := firstNonEmpty(existing.Group.GroupTopic.Topic, g.GroupTopic.Topic)
			if existing.Group.GroupTopic.Topic == "" && g.GroupTopic.Topic != "" {
				existing.Group = g
			} else if count > prevMax {
				existing.Group = g
			}
			// Sync the embedded record to the merged values (Lite
			// deduplicateUnifiedDirectoryItems): the merged name
			// always wins, and the topic stays existing || incoming
			// even when the incoming record wins on count.
			existing.Group.GroupName.Name = existing.Name
			existing.Group.GroupTopic.Topic = mergedTopic
			existing.Group.ParticipantCount = existing.ParticipantCount
		}
	}
	items := make([]UnifiedGroupItem, 0, len(order))
	totalUnread := 0
	for _, key := range order {
		it := merged[key]
		// Primary account is the first by display name (Lite: the
		// merged entry's device is its first account).
		if len(it.Accounts) > 0 {
			it.ConnectionID = it.Accounts[0].ConnectionID
			it.DeviceID = it.Accounts[0].DeviceID
			it.DeviceDisplayName = it.Accounts[0].DeviceDisplayName
			it.DeviceState = it.Accounts[0].DeviceState
		}
		totalUnread += it.UnreadCount
		items = append(items, *it)
	}
	if items == nil {
		items = []UnifiedGroupItem{}
	}
	if filteredAccounts == nil {
		filteredAccounts = []AccountSummary{}
	}
	if deviceErrors == nil {
		deviceErrors = []UnifiedDeviceError{}
	}
	return &UnifiedGroupsResult{
		Items: items, GroupsCount: len(items), NewslettersCount: 0,
		TotalUnread: totalUnread, Accounts: filteredAccounts, DeviceErrors: deviceErrors,
	}, nil
}

// listGroupsForScoped lists one scoped device's groups (embedded via
// the lister, remote via the gateway) without re-resolving tenancy —
// ListScopedDevices already scoped the device to the caller.
func (s *GroupService) listGroupsForScoped(ctx context.Context, dev ScopedDevice) ([]types.GroupInfo, error) {
	if dev.Embedded {
		devCtx, err := s.deviceCtx(ctx, dev.StorageID)
		if err != nil {
			return nil, err
		}
		resp, err := s.lister.MyListGroups(devCtx, domainUser.MyListGroupsRequest{})
		if err != nil {
			return nil, err
		}
		return normalizeGroups(resp.Data), nil
	}
	if dev.Client == nil {
		return nil, fmt.Errorf("lite groups: no gateway client for device %s", dev.StorageID)
	}
	var resp domainUser.MyListGroupsResponse
	if err := dev.Client.FetchForDevice(ctx, http.MethodGet, "/user/my/groups", nil, nil, &resp, dev.GatewayID); err != nil {
		return nil, err
	}
	return normalizeGroups(resp.Data), nil
}

// pairAllowed reports whether a (connection, device) pair is within
// the caller's allowed pairs (scoped match, or a bare-device grant).
func pairAllowed(allowed []store.DeviceAccessPair, connectionID, deviceID string) bool {
	for _, p := range allowed {
		if p.DeviceID != deviceID {
			continue
		}
		if p.ConnectionID == "" || p.ConnectionID == connectionID {
			return true
		}
	}
	return false
}

// matchesSelectedDevice is Lite's matchesSelectedDevice (U2): a scoped
// "connection::device" key matches exactly that pair; a bare id
// matches only when it names exactly one listed device.
func matchesSelectedDevice(dev ScopedDevice, selected map[string]bool, all []ScopedDevice) bool {
	if selected[dev.ConnectionID+"::"+dev.StorageID] {
		return true
	}
	if !selected[dev.StorageID] {
		return false
	}
	n := 0
	for _, other := range all {
		if other.StorageID == dev.StorageID {
			n++
		}
	}
	return n == 1
}

func containsAccount(accounts []UnifiedDirectoryAccountRef, acc UnifiedDirectoryAccountRef) bool {
	for _, a := range accounts {
		if a.ConnectionID == acc.ConnectionID && a.DeviceID == acc.DeviceID {
			return true
		}
	}
	return false
}

func isFallbackName(name, jid string) bool {
	n := strings.TrimSpace(strings.ToLower(name))
	return n == "" || n == strings.TrimSpace(strings.ToLower(jid))
}

// --- unread / read ---

// GroupsUnread returns the caller's total unread group messages (Lite
// getGroupsUnread → getGroupUnreadSummaryForUser.totalUnread): the
// seq-based counts over the tenant's cached group chats, scoped to
// the caller's allowed pairs when restricted. No live WhatsApp call.
func (s *GroupService) GroupsUnread(ctx context.Context, user *store.SessionUser) (int, error) {
	tenantID, _, err := TenantFromSession(ctx)
	if err != nil {
		return 0, err
	}
	// Grant parity PR-D: nil actor fails closed to zero (a count
	// surface, like the directory), never the tenant total.
	if user == nil || user.User == nil {
		return 0, nil
	}
	refs, err := s.st.ListCachedGroupChatRefs(ctx, tenantID, userDevicePairs(user))
	if err != nil {
		return 0, err
	}
	if len(refs) == 0 {
		return 0, nil
	}
	counts, err := s.st.GetUnreadCounts(ctx, tenantID, user.User.ID, refs)
	if err != nil {
		return 0, err
	}
	total := 0
	for _, n := range counts {
		total += n
	}
	return total, nil
}

// MarkGroupRead marks one group chat read for the caller (Lite
// markGroupRead → markChatReadForUser) and returns the read seq (the
// global max cached seq, same proxy the inbox's MarkChatRead uses).
// The JID must be a group JID; the device must be the caller's
// (cross-tenant → 404). No group-existence check, like Lite.
func (s *GroupService) MarkGroupRead(ctx context.Context, user *store.SessionUser, deviceID, groupJID, connectionID string) (int64, error) {
	tenantID, _, err := TenantFromSession(ctx)
	if err != nil {
		return 0, err
	}
	// Grant parity PR-D: tenancy first (404), then the grant (403
	// DEVICE_FORBIDDEN, nil actor fails closed), then validation —
	// a refused call writes no read state.
	target, err := s.resolve(ctx, user, deviceID, connectionID)
	if err != nil {
		return 0, err
	}
	if user.User == nil {
		return 0, ErrDeviceForbidden
	}
	groupJID = strings.TrimSpace(groupJID)
	if groupJID == "" || !isGroupJID(groupJID) {
		return 0, &ValidationError{Msg: "invalid group id"}
	}
	seq, err := s.st.MaxCachedSeq(ctx)
	if err != nil {
		return 0, err
	}
	now := time.Now().UTC()
	if err := s.st.MarkChatRead(ctx, tenantID, user.User.ID, target.ConnectionID, target.StorageID, groupJID, seq, now); err != nil {
		return 0, err
	}
	return seq, nil
}
