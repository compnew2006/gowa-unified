package service

import (
	"context"
	"errors"
	"strings"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/ws"
)

// NewPresenceChecker builds the WS hub's PresenceChecker (fix round 1,
// I1): it mirrors Lite's two per-frame presence checks
// (server/ws-bridge/client-hub.ts:240-246) in Go terms —
// hasDeviceAccess becomes the tenant-scoped ResolveDevice (cross-tenant
// → deny, never a leak), and hasChatReadPermission becomes chat
// existence: VerifyEmbeddedChat for embedded devices, the live gateway
// call (VerifyRemoteChat, R15) for remote ones. Every failure denies
// (fail-closed); the platform super-admin owns no tenant's devices and
// is denied outright.
//
// Grant parity: presence on a device outside the user's device
// grant is denied outright (empty grant = unrestricted, bare grant
// = any connection, no supervisor bypass) — a restricted agent
// must not join, or learn the viewers of, an ungranted account's
// chat room. Checked on the resolved pair, after tenancy.
//
// S9: presence is also gated like chat content (contentAccessDecision,
// the L-31 predicate). CHAT_VIEWING both announces the viewer to the
// room and returns the room's viewer names, so an agent must not join
// presence for a lifecycle chat whose content is redacted from them
// (pending, assigned to someone else, or closed). Supervisors
// (SupervisorView, resolved at connect) and non-lifecycle chats
// (groups/channels/status) keep the existence-only rule, exactly like
// content access.
func NewPresenceChecker(devices *DeviceService, inbox *InboxService) ws.PresenceChecker {
	return func(ctx context.Context, user *ws.WsUser, connectionID, deviceID, chatJID string) bool {
		if user == nil || user.IsSuperAdmin || user.TenantID == nil ||
			strings.TrimSpace(*user.TenantID) == "" {
			return false
		}
		deviceID = strings.TrimSpace(deviceID)
		chatJID = strings.TrimSpace(chatJID)
		if deviceID == "" || chatJID == "" {
			return false
		}
		tctx := WithTenant(ctx, *user.TenantID, false)
		target, err := devices.ResolveDevice(tctx, deviceID, strings.TrimSpace(connectionID))
		if err != nil {
			return false
		}
		if len(user.AllowedDevicePairs) > 0 {
			su := &store.SessionUser{AllowedDevicePairs: user.AllowedDevicePairs}
			if !deviceGrantAllows(su, target.ConnectionID, target.StorageID) {
				return false
			}
		}
		if target.Embedded {
			if inbox.VerifyEmbeddedChat(tctx, target.StorageID, chatJID) != nil {
				return false
			}
		} else if inbox.VerifyRemoteChat(tctx, target, chatJID) != nil {
			return false
		}
		if !isLifecycleChat(chatJID) || user.SupervisorView {
			return true
		}
		// Same SessionUser reconstruction as the L-31 content filter:
		// the id for the assignee check; SupervisorView already
		// returned above, so no permission equivalent is needed.
		su := &store.SessionUser{User: &store.User{ID: user.ID}}
		assignment, err := inbox.st.GetChatAssignment(tctx,
			*user.TenantID, target.ConnectionID, target.StorageID, chatJID)
		if errors.Is(err, store.ErrNotFound) {
			assignment = store.DefaultChatAssignment(target.StorageID, chatJID)
		} else if err != nil {
			return false // fail closed, like every presence check
		}
		allowed, _ := contentAccessDecision(su, false, *user.TenantID, chatJID, assignment)
		return allowed
	}
}
