package service

import (
	"context"
	"errors"
	"log"
	"strings"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/ws"
)

// NewWsUserResolver resolves a WS ticket's user id to a ws.WsUser,
// including the SupervisorView flag the L-31 content filter needs
// and the device grant the grant-parity filter needs
// (hasSupervisorView / AllowedDevicePairs over the full session
// user, computed once at connect; L-11 bounds their staleness —
// see ws.WsUser).
func NewWsUserResolver(st *store.Store) ws.UserResolver {
	return func(ctx context.Context, userID int64) (*ws.WsUser, error) {
		u, err := st.GetUserByID(ctx, userID)
		if err != nil {
			return nil, err
		}
		su, err := st.SessionUserForUser(ctx, u)
		if err != nil {
			return nil, err
		}
		return &ws.WsUser{
			ID: u.ID, Username: u.Username, DisplayName: u.DisplayName,
			TenantID: u.TenantID, IsSuperAdmin: u.Role == "super_admin",
			IsActive: u.IsActive, SupervisorView: hasSupervisorView(su),
			AllowedDevicePairs: su.AllowedDevicePairs,
		}, nil
	}
}

// NewWsContentFilter builds the hub's per-broadcast filter, in two
// layers:
//
//  1. Grant parity (owner chose full filtering): an event whose
//     (connection, device) is outside a recipient's device grant is
//     dropped for that recipient — every frame code, metadata
//     included, never merely redacted. Empty grant = unrestricted,
//     bare grant = the device on any connection, scoped grant =
//     exact pair, no supervisor bypass over an explicit restriction
//     (deviceGrantAllows, the claim/list/messages rule). An event
//     with no device identity cannot be authorized for a restricted
//     recipient and drops for them too (fail closed); every real
//     broadcast site carries a device, so this only bites malformed
//     frames.
//  2. L-31 content redaction for the survivors of a content-bearing
//     frame: it loads the chat's one assignment row and evaluates
//     the shared contentAccessDecision predicate per recipient in
//     memory — the same rule as the chat list snippet and the
//     messages endpoint, so a plain agent never receives message
//     text, media URLs, reaction emoji, or lifecycle notes for a
//     chat that is unassigned, assigned to someone else, or closed.
//     Denied recipients get the redacted frame (metadata kept for
//     list/unread refresh), never a dropped one.
//
// The frame's device_id is the storage identity every broadcast
// site already uses (ingest sink/webhook, lifecycle assignment,
// away-reply pending row), which is the key assignments are stored
// under. A lookup error fails closed: the chat reads as pending, so
// agents redact while supervisors — who need no assignment row —
// still get the full frame (mirrors the inbox snippet load).
func NewWsContentFilter(st *store.Store) ws.ContentFilter {
	return func(tenantID string, event ws.WsEvent, recipients []*ws.WsUser) (map[int64]ws.WsEvent, map[int64]bool) {
		// Layer 1: grant drops. A nil recipient cannot be
		// authorized for anything.
		var drops map[int64]bool
		survivors := make([]*ws.WsUser, 0, len(recipients))
		for _, user := range recipients {
			if user != nil && len(user.AllowedDevicePairs) == 0 {
				survivors = append(survivors, user)
				continue
			}
			allowed := false
			if user != nil && event.DeviceID != "" {
				su := &store.SessionUser{AllowedDevicePairs: user.AllowedDevicePairs}
				allowed = deviceGrantAllows(su, event.ConnectionID, event.DeviceID)
			}
			if allowed {
				survivors = append(survivors, user)
				continue
			}
			if user != nil {
				if drops == nil {
					drops = make(map[int64]bool)
				}
				drops[user.ID] = true
			}
		}
		recipients = survivors
		if !ws.IsContentEvent(event.Code) || len(recipients) == 0 {
			return nil, drops
		}
		// Layer 2: L-31 content redaction over the survivors.
		chatJID := wsEventChatJID(event)
		if chatJID == "" {
			if event.Result == nil {
				return nil, drops // payload-less frame: nothing to leak
			}
			// A content payload with no chat identity cannot be
			// authorized for anyone: redact for all (fail closed).
			replacements := make(map[int64]ws.WsEvent, len(recipients))
			for _, user := range recipients {
				replacements[user.ID] = ws.RedactContentEvent(event, "pending")
			}
			return replacements, drops
		}
		if !isLifecycleChat(chatJID) {
			// Group/channel/status: tenant recipients are allowed
			// by the predicate; F-14 default-deny still redacts
			// for the platform super-admin (and malformed JIDs
			// redact for everyone).
			var replacements map[int64]ws.WsEvent
			for _, user := range recipients {
				if !user.IsSuperAdmin && isExplicitNonLifecycleJID(chatJID) {
					continue
				}
				if replacements == nil {
					replacements = make(map[int64]ws.WsEvent)
				}
				replacements[user.ID] = ws.RedactContentEvent(event, "pending")
			}
			return replacements, drops
		}
		assignment, err := st.GetChatAssignment(context.Background(),
			tenantID, event.ConnectionID, event.DeviceID, chatJID)
		if errors.Is(err, store.ErrNotFound) {
			assignment = store.DefaultChatAssignment(event.DeviceID, chatJID)
		} else if err != nil {
			log.Printf("lite ws filter: assignment lookup for %s/%s: %v (redacting for agents)",
				event.DeviceID, chatJID, err)
			assignment = store.DefaultChatAssignment(event.DeviceID, chatJID)
		}
		var replacements map[int64]ws.WsEvent
		for _, user := range recipients {
			// Rebuild just enough SessionUser for the predicate:
			// the id for the assignee check and the connect-time
			// supervisor flag as its permission equivalent, so
			// contentAccessDecision stays the single rule.
			su := &store.SessionUser{User: &store.User{ID: user.ID}}
			if user.SupervisorView {
				su.Permissions = []string{"chats:view_all"}
			}
			allowed, reason := contentAccessDecision(su, user.IsSuperAdmin, tenantID, chatJID, assignment)
			if allowed {
				continue
			}
			if replacements == nil {
				replacements = make(map[int64]ws.WsEvent)
			}
			replacements[user.ID] = ws.RedactContentEvent(event, reason)
		}
		return replacements, drops
	}
}

// wsEventChatJID extracts the chat identity every content-bearing
// broadcast carries in its result map.
func wsEventChatJID(event ws.WsEvent) string {
	result, ok := event.Result.(map[string]any)
	if !ok {
		return ""
	}
	chatJID, _ := result["chat_jid"].(string)
	return strings.TrimSpace(chatJID)
}

// NewBridgeStatusProvider builds the BRIDGE_STATUS payload for one
// WS user, filtered by that user's device grant (Instinct batch1:
// the frame previously listed every tenant device + connection
// status to restricted users). A connection with no granted device
// is omitted entirely, so its name/status do not leak either.
// Empty grant = unrestricted; super-admin = idle.
func NewBridgeStatusProvider(devices *DeviceService) ws.StatusProvider {
	return func(ctx context.Context, user *ws.WsUser) (ws.BridgeStatus, error) {
		if user == nil || user.IsSuperAdmin || user.TenantID == nil {
			return ws.BridgeStatus{Message: "idle"}, nil
		}
		tctx := WithTenant(ctx, *user.TenantID, false)
		scoped, _, err := devices.ListScopedDevices(tctx)
		if err != nil {
			return ws.BridgeStatus{}, err
		}
		actor := &store.SessionUser{AllowedDevicePairs: user.AllowedDevicePairs}
		rank := map[string]int{"unknown": 0, "unreachable": 1, "connecting": 2, "connected": 3}
		byConn := map[string]*ws.BridgeConnection{}
		var order []string
		for _, dev := range scoped {
			if assertDeviceGrantAny(actor, dev.ConnectionID, dev.StorageID, dev.GatewayID, dev.JID) != nil {
				continue
			}
			cn, ok := byConn[dev.ConnectionID]
			if !ok {
				cn = &ws.BridgeConnection{
					ConnectionID: dev.ConnectionID, ConnectionName: dev.ConnectionName, Status: "unknown",
				}
				byConn[dev.ConnectionID] = cn
				order = append(order, dev.ConnectionID)
			}
			cn.UpstreamDevices = append(cn.UpstreamDevices, dev.StorageID)
			if s := bridgeDeviceStatus(dev.State); rank[s] > rank[cn.Status] {
				cn.Status = s
			}
		}
		conns := make([]ws.BridgeConnection, 0, len(order))
		for _, key := range order {
			conns = append(conns, *byConn[key])
		}
		msg := "idle"
		if len(conns) > 0 {
			msg = "connected"
		}
		return ws.BridgeStatus{Message: msg, Connections: conns}, nil
	}
}

func bridgeDeviceStatus(state string) string {
	switch strings.ToLower(strings.TrimSpace(state)) {
	case "connected", "logged_in":
		return "connected"
	case "connecting":
		return "connecting"
	case "disconnected":
		return "unreachable"
	default:
		return "unknown"
	}
}
