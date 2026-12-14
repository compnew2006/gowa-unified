package service_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	domainChatStorage "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/chatstorage"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// Chats-list audit P0-1 (2026-12-13): UnifiedChat carried no
// lifecycle field, so every row read pending in the UI
// (chat.lifecycle?.status ?? 'pending') even when assigned/closed.
// Pins: assigned-open and closed summaries reach the list with the
// exact ChatAssignmentSummary JSON shape, a chat with no assignment
// row omits lifecycle (UI pending default), and another tenant's
// assignment for the same device/JID never leaks in.
func TestListChatsLifecycleSummary(t *testing.T) {
	env := newInboxEnv(t)
	ctx := context.Background()
	closedAt := time.Now().UTC().Truncate(time.Second)

	assign := func(tenantID string, a *store.ChatAssignment) {
		_, _, err := env.st.SaveAssignmentEventCAS(ctx, tenantID, store.AssignmentState{}, a,
			&store.LifecycleEvent{EventType: "claimed", ActorName: "test"})
		require.NoError(t, err)
	}
	// Tenant A: A1 open assigned to admin A, A2 closed by admin A.
	assign(env.tenantA.ID, &store.ChatAssignment{
		DeviceID: inboxDevA, ChatJID: inboxChatA1, Status: "open",
		AssignedUserID: &env.userA.ID,
	})
	assign(env.tenantA.ID, &store.ChatAssignment{
		DeviceID: inboxDevA, ChatJID: inboxChatA2, Status: "closed",
		AssignedUserID: &env.userA.ID, // stale: masked unless open
		ClosedByID:     &env.userA.ID, ClosedAt: &closedAt, CloseReason: "done",
	})
	// Tenant B rows for the same device/JIDs must never surface in
	// A's list (cross-tenant leak check).
	assign(env.tenantB.ID, &store.ChatAssignment{
		DeviceID: inboxDevA, ChatJID: inboxChatA1, Status: "closed",
		ClosedByID: &env.userB.ID, CloseReason: "tenant B secret",
	})
	// Normalization (PR #92 review P2): open-but-unassigned reads
	// pending like the tab predicates; B's pending row carries
	// stale closed fields that must be masked.
	const chatOpenUnassigned = "8888888888@s.whatsapp.net"
	now := time.Now().UTC()
	require.NoError(t, env.repo.StoreChat(&domainChatStorage.Chat{
		DeviceID: inboxDevA, JID: chatOpenUnassigned, Name: "Unassigned",
		LastMessageTime: now, CreatedAt: now, UpdatedAt: now,
	}))
	assign(env.tenantA.ID, &store.ChatAssignment{
		DeviceID: inboxDevA, ChatJID: chatOpenUnassigned, Status: "open",
		ClosedByID: &env.userA.ID, CloseReason: "stale",
	})
	assign(env.tenantB.ID, &store.ChatAssignment{
		DeviceID: inboxDevB, ChatJID: inboxChatB1, Status: "pending",
		AssignedUserID: &env.userB.ID, ClosedByID: &env.userB.ID, CloseReason: "stale",
	})

	res, err := env.svc.ListChats(env.ctxA, env.sessionA(), service.ChatListQuery{Limit: 100})
	require.NoError(t, err)
	byJID := map[string]service.UnifiedChat{}
	for _, c := range res.Data {
		byJID[c.JID] = c
	}
	require.Len(t, byJID, 3)
	unassigned := byJID[chatOpenUnassigned].Lifecycle
	require.NotNil(t, unassigned)
	require.Equal(t, "pending", unassigned.Status, "open-unassigned normalizes to pending")
	require.Nil(t, unassigned.ClosedByID)
	require.Empty(t, unassigned.CloseReason)

	open := byJID[inboxChatA1].Lifecycle
	require.NotNil(t, open, "assigned-open chat must not read pending")
	require.Equal(t, "open", open.Status)
	require.NotNil(t, open.AssignedUserID)
	require.Equal(t, env.userA.ID, *open.AssignedUserID)
	require.NotNil(t, open.AssignedUserName)
	require.Equal(t, env.userA.DisplayName, *open.AssignedUserName)
	require.Empty(t, open.CloseReason, "tenant B assignment leaked into tenant A list")

	closed := byJID[inboxChatA2].Lifecycle
	require.NotNil(t, closed, "closed chat must not read pending")
	require.Equal(t, "closed", closed.Status)
	require.NotNil(t, closed.ClosedByID)
	require.Equal(t, env.userA.ID, *closed.ClosedByID)
	require.NotNil(t, closed.ClosedByName)
	require.Equal(t, env.userA.DisplayName, *closed.ClosedByName)
	require.NotNil(t, closed.ClosedAt)
	require.True(t, closedAt.Equal(*closed.ClosedAt))
	require.Equal(t, "done", closed.CloseReason)
	require.Nil(t, closed.AssignedUserID, "assignee masked unless open")
	require.Nil(t, closed.AssignedUserName)

	// Exact JSON contract (chats.ts ChatAssignmentSummary keys).
	raw, err := json.Marshal(byJID[inboxChatA1])
	require.NoError(t, err)
	var decoded map[string]any
	require.NoError(t, json.Unmarshal(raw, &decoded))
	lc, ok := decoded["lifecycle"].(map[string]any)
	require.True(t, ok, "lifecycle object in list JSON")
	require.Equal(t, map[string]any{
		"status": "open", "assigned_user_id": float64(env.userA.ID),
		"assigned_user_name": env.userA.DisplayName,
		"closed_by_id":       nil, "closed_by_name": nil,
		"closed_at": nil, "close_reason": "",
	}, lc)

	// B's own pending row: stale assignee/closed fields masked
	// (no-row omission stays pinned by the tabs test).
	resB, err := env.svc.ListChats(env.ctxB, env.sessionB(), service.ChatListQuery{Limit: 100})
	require.NoError(t, err)
	require.Len(t, resB.Data, 1)
	lcB := resB.Data[0].Lifecycle
	require.NotNil(t, lcB)
	require.Equal(t, "pending", lcB.Status)
	require.Nil(t, lcB.AssignedUserID)
	require.Nil(t, lcB.ClosedByID)
	require.Empty(t, lcB.CloseReason)
}
