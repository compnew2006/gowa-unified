package service

import (
	"context"
	"strings"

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
		if target.Embedded {
			return inbox.VerifyEmbeddedChat(tctx, target.StorageID, chatJID) == nil
		}
		return inbox.VerifyRemoteChat(tctx, target, chatJID) == nil
	}
}
