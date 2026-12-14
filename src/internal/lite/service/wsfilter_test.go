package service_test

import (
	"context"
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/ws"
	"github.com/stretchr/testify/require"
)

// L-31: content-bearing WS frames are redacted per recipient with
// the same contentAccessDecision rule as the snippet/messages
// surfaces. On the pre-fix hub every tenant client received the
// full frame; these tests pin the filter the hub now consults.

func wsUserFor(t *testing.T, env *lifeEnv, su *store.SessionUser) *ws.WsUser {
	t.Helper()
	resolve := service.NewWsUserResolver(env.st)
	user, err := resolve(context.Background(), su.User.ID)
	require.NoError(t, err)
	return user
}

func messageFrame(code, chatJID string) ws.WsEvent {
	return ws.WsEvent{
		Code: code, DeviceID: lifeDevA,
		Result: map[string]any{
			"id": "m1", "chat_jid": chatJID, "sender_jid": chatJID,
			"sender_display_name": "Customer", "content": "secret text",
			"timestamp": "2026-12-12T00:00:00Z", "is_from_me": false,
			"media_type": "image", "filename": "secret.jpg",
			"url": "https://example.invalid/secret.jpg", "file_length": 123,
			"context_metadata": `{"quoted":"secret"}`,
		},
	}
}

func requireRedacted(t *testing.T, frame ws.WsEvent, reason string) {
	t.Helper()
	result, ok := frame.Result.(map[string]any)
	require.True(t, ok)
	require.Equal(t, true, result["content_redacted"])
	require.Equal(t, reason, result["redaction_reason"])
	require.Equal(t, "", result["content"])
	require.Equal(t, "", result["filename"])
	require.Equal(t, "", result["url"])
	require.Equal(t, 0, result["file_length"])
	_, hasContext := result["context_metadata"]
	require.False(t, hasContext)
	// Metadata the UI needs for list/unread refresh survives.
	require.Equal(t, "m1", result["id"])
	require.Equal(t, lifeChat1, result["chat_jid"])
	require.Equal(t, "2026-12-12T00:00:00Z", result["timestamp"])
}

func TestWsContentFilterRedactsByAssignment(t *testing.T) {
	env := newLifeEnv(t)
	filter := service.NewWsContentFilter(env.st)
	agent1 := wsUserFor(t, env, env.agentA1)
	agent2 := wsUserFor(t, env, env.agentA2)
	admin := wsUserFor(t, env, env.adminA)
	require.False(t, agent1.SupervisorView)
	require.True(t, admin.SupervisorView, "tenant admin resolves as supervisor at connect")
	recipients := []*ws.WsUser{agent1, agent2, admin}

	// Unassigned (pending): both agents redacted, supervisor full.
	frame := messageFrame("MESSAGE_RECEIVED", lifeChat1)
	got, _ := filter(env.tenantA.ID, frame, recipients)
	requireRedacted(t, got[agent1.ID], "pending")
	requireRedacted(t, got[agent2.ID], "pending")
	_, adminFiltered := got[admin.ID]
	require.False(t, adminFiltered, "supervisor receives the full frame")
	// The original frame is untouched for full recipients.
	require.Equal(t, "secret text", frame.Result.(map[string]any)["content"])

	// Agent 1 claims: owner full, other agent redacted as
	// assigned_other, supervisor full. MESSAGE_EDITED same rule.
	_, err := env.svc.ClaimChat(env.ctxA, env.agentA1, lifeDevA, lifeChat1, "", service.LifecycleActionOptions{})
	require.NoError(t, err)
	for _, code := range []string{"MESSAGE_RECEIVED", "MESSAGE_EDITED", "MESSAGE"} {
		got, _ = filter(env.tenantA.ID, messageFrame(code, lifeChat1), recipients)
		_, ownerFiltered := got[agent1.ID]
		require.False(t, ownerFiltered, "%s: assignee receives the full frame", code)
		requireRedacted(t, got[agent2.ID], "assigned_other")
		_, adminFiltered = got[admin.ID]
		require.False(t, adminFiltered, "%s: supervisor receives the full frame", code)
	}

	// Closed: even the former assignee is redacted; supervisor full.
	_, err = env.svc.CloseChat(env.ctxA, env.adminA, lifeDevA, lifeChat1, "", service.LifecycleActionOptions{})
	require.NoError(t, err)
	got, _ = filter(env.tenantA.ID, messageFrame("MESSAGE_RECEIVED", lifeChat1), recipients)
	requireRedacted(t, got[agent1.ID], "closed")
	requireRedacted(t, got[agent2.ID], "closed")
	_, adminFiltered = got[admin.ID]
	require.False(t, adminFiltered)

	// Group chats are outside the lifecycle predicate: full for all.
	got, _ = filter(env.tenantA.ID, messageFrame("MESSAGE_RECEIVED", "120207000000000000@g.us"), recipients)
	require.Empty(t, got)
}

func TestWsContentFilterReactionAndLifecycleNote(t *testing.T) {
	env := newLifeEnv(t)
	filter := service.NewWsContentFilter(env.st)
	agent := wsUserFor(t, env, env.agentA1)
	admin := wsUserFor(t, env, env.adminA)
	recipients := []*ws.WsUser{agent, admin}

	// Unassigned chat: reaction emoji is content, ids are metadata.
	reaction := ws.WsEvent{Code: "MESSAGE_REACTION", DeviceID: lifeDevA, Result: map[string]any{
		"chat_jid": lifeChat1, "message_id": "m1", "emoji": "❤️",
		"sender_jid": lifeChat1, "sender_display_name": "Customer",
		"is_from_me": false, "timestamp": "2026-12-12T00:00:00Z",
	}}
	got, _ := filter(env.tenantA.ID, reaction, recipients)
	redacted := got[agent.ID].Result.(map[string]any)
	require.Equal(t, "", redacted["emoji"])
	require.Equal(t, "", redacted["sender_display_name"])
	require.Equal(t, "m1", redacted["message_id"])
	require.Equal(t, true, redacted["content_redacted"])
	_, adminFiltered := got[admin.ID]
	require.False(t, adminFiltered)
	require.Equal(t, "❤️", reaction.Result.(map[string]any)["emoji"], "original untouched")

	// Lifecycle frame: assignment summary stays, the event note is
	// blanked for the agent and kept for the supervisor. The
	// broadcast payload is the store struct, as broadcastLifecycle
	// sends it.
	note := "customer asked for a refund"
	lifecycle := ws.WsEvent{Code: "CHAT_LIFECYCLE_UPDATED", Message: "pending", DeviceID: lifeDevA,
		Result: map[string]any{
			"device_id": lifeDevA, "chat_jid": lifeChat1,
			"assignment": &store.ChatAssignment{DeviceID: lifeDevA, ChatJID: lifeChat1, Status: "pending"},
			"event":      &store.LifecycleEvent{ChatJID: lifeChat1, EventType: "note", Note: note},
		}}
	got, _ = filter(env.tenantA.ID, lifecycle, recipients)
	redacted = got[agent.ID].Result.(map[string]any)
	ev, ok := redacted["event"].(*store.LifecycleEvent)
	require.True(t, ok)
	require.Equal(t, "", ev.Note)
	require.NotNil(t, redacted["assignment"])
	_, adminFiltered = got[admin.ID]
	require.False(t, adminFiltered)
	require.Equal(t, note, lifecycle.Result.(map[string]any)["event"].(*store.LifecycleEvent).Note,
		"original event struct untouched")
}

func TestWsContentFilterFailsClosed(t *testing.T) {
	env := newLifeEnv(t)
	agent := wsUserFor(t, env, env.agentA1)
	admin := wsUserFor(t, env, env.adminA)
	recipients := []*ws.WsUser{agent, admin}

	// A content payload with no chat identity cannot be authorized:
	// redacted for everyone, supervisor included.
	noChat := ws.WsEvent{Code: "MESSAGE_RECEIVED", DeviceID: lifeDevA,
		Result: map[string]any{"id": "m1", "content": "secret text"}}
	got, _ := service.NewWsContentFilter(env.st)(env.tenantA.ID, noChat, recipients)
	require.Equal(t, "", got[agent.ID].Result.(map[string]any)["content"])
	require.Equal(t, "", got[admin.ID].Result.(map[string]any)["content"])

	// Assignment lookup error (closed store): agents redact as
	// pending, the supervisor still gets the full frame.
	st := openTestStore(t)
	require.NoError(t, st.Close())
	got, _ = service.NewWsContentFilter(st)(env.tenantA.ID, messageFrame("MESSAGE_RECEIVED", lifeChat1), recipients)
	requireRedacted(t, got[agent.ID], "pending")
	_, adminFiltered := got[admin.ID]
	require.False(t, adminFiltered, "lookup error must not blind the supervisor")
}
