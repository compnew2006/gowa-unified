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
// (hasSupervisorView over the full session user, computed once at
// connect; L-11 bounds its staleness — see ws.WsUser).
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
		}, nil
	}
}

// NewWsContentFilter builds the hub's L-31 ContentFilter: per
// broadcast of a content-bearing frame it loads the chat's one
// assignment row and evaluates the shared contentAccessDecision
// predicate per recipient in memory — the same rule as the chat
// list snippet and the messages endpoint, so a plain agent never
// receives message text, media URLs, reaction emoji, or lifecycle
// notes for a chat that is unassigned, assigned to someone else, or
// closed. Denied recipients get the redacted frame (metadata kept
// for list/unread refresh), never a dropped one.
//
// The frame's device_id is the storage identity every broadcast
// site already uses (ingest sink/webhook, lifecycle assignment,
// away-reply pending row), which is the key assignments are stored
// under. A lookup error fails closed: the chat reads as pending, so
// agents redact while supervisors — who need no assignment row —
// still get the full frame (mirrors the inbox snippet load).
func NewWsContentFilter(st *store.Store) ws.ContentFilter {
	return func(tenantID string, event ws.WsEvent, recipients []*ws.WsUser) map[int64]ws.WsEvent {
		chatJID := wsEventChatJID(event)
		if chatJID == "" {
			if event.Result == nil {
				return nil // payload-less frame: nothing to leak
			}
			// A content payload with no chat identity cannot be
			// authorized for anyone: redact for all (fail closed).
			replacements := make(map[int64]ws.WsEvent, len(recipients))
			for _, user := range recipients {
				if user != nil {
					replacements[user.ID] = ws.RedactContentEvent(event, "pending")
				}
			}
			return replacements
		}
		if !isLifecycleChat(chatJID) {
			// Group/channel/status: the predicate always allows.
			return nil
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
			if user == nil {
				continue
			}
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
		return replacements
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
