package service_test

import (
	"testing"
	"time"

	domainChatStorage "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/chatstorage"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// Instinct batches 1-4 item 5: media endpoints checked the device
// grant but not the chat-content policy, so an agent whose message
// list is redacted (pending chat, no supervisor view) could still
// fetch media bytes/thumbnail/download descriptor by message id.
func TestMediaContentPolicy(t *testing.T) {
	env := newInboxEnv(t)
	ctx := env.ctxA

	// Plain agent: granted device (empty grant = unrestricted), no
	// view_all, chat pending (no assignment) → content redacted.
	agent := &store.SessionUser{
		User:        &store.User{ID: env.userB.ID, DisplayName: "Agent"},
		TenantID:    &env.tenantA.ID,
		Permissions: []string{"chats:read"},
	}
	_, err := env.svc.DownloadMedia(ctx, agent, inboxDevA, inboxChatA1, "m3", "")
	require.ErrorIs(t, err, service.ErrContentRedacted)
	_, _, _, err = env.svc.MediaFile(ctx, agent, inboxDevA, inboxChatA1, "m3", "")
	require.ErrorIs(t, err, service.ErrContentRedacted)
	_, err = env.svc.MediaThumbnail(ctx, agent, inboxDevA, inboxChatA1, "m3", "")
	require.ErrorIs(t, err, service.ErrContentRedacted)

	// Supervisor (tenant admin) still gets the media.
	dl, err := env.svc.DownloadMedia(ctx, env.sessionA(), inboxDevA, inboxChatA1, "m3", "")
	require.NoError(t, err)
	require.Equal(t, "m3", dl.MessageID)

	// Open + assigned to the agent → allowed.
	_, _, err = env.st.SaveAssignmentEventCAS(ctx, env.tenantA.ID, store.AssignmentState{},
		&store.ChatAssignment{ConnectionID: "", DeviceID: inboxDevA, ChatJID: inboxChatA1,
			Status: "open", AssignedUserID: &agent.User.ID},
		&store.LifecycleEvent{EventType: "claimed", ActorName: "test"})
	require.NoError(t, err)
	_, err = env.svc.DownloadMedia(ctx, agent, inboxDevA, inboxChatA1, "m3", "")
	require.NoError(t, err)

	// Cross-tenant stays 404, before content policy.
	_, err = env.svc.DownloadMedia(ctx, agent, inboxDevB, inboxChatB1, "m5", "")
	require.ErrorIs(t, err, store.ErrNotFound)
}

// #204 caveats + item 10: closed-chat media denied for plain agent,
// group/status media allowed, revoked (deleted-for-everyone) media
// follows retention for authorized viewers only.
func TestMediaClosedGroupStatusRevoked(t *testing.T) {
	env := newInboxEnv(t)
	ctx := env.ctxA
	agent := &store.SessionUser{
		User:        &store.User{ID: env.userB.ID, DisplayName: "Agent"},
		TenantID:    &env.tenantA.ID,
		Permissions: []string{"chats:read"},
	}

	// Closed chat: assign open to agent, then close.
	saved, _, err := env.st.SaveAssignmentEventCAS(ctx, env.tenantA.ID, store.AssignmentState{},
		&store.ChatAssignment{ConnectionID: "", DeviceID: inboxDevA, ChatJID: inboxChatA1,
			Status: "open", AssignedUserID: &agent.User.ID},
		&store.LifecycleEvent{EventType: "claimed", ActorName: "test"})
	require.NoError(t, err)
	_, _, err = env.st.SaveAssignmentEventCAS(ctx, env.tenantA.ID, store.StateOf(saved, true),
		&store.ChatAssignment{ConnectionID: "", DeviceID: inboxDevA, ChatJID: inboxChatA1,
			Status: "closed", AssignedUserID: &agent.User.ID},
		&store.LifecycleEvent{EventType: "closed", ActorName: "test"})
	require.NoError(t, err)
	_, err = env.svc.DownloadMedia(ctx, agent, inboxDevA, inboxChatA1, "m3", "")
	require.ErrorIs(t, err, service.ErrContentRedacted, "closed chat media")
	_, err = env.svc.DownloadMedia(ctx, env.sessionA(), inboxDevA, inboxChatA1, "m3", "")
	require.NoError(t, err, "supervisor closed chat media")

	// Group + status media: non-lifecycle allowance for plain agent.
	seed := func(chatJID, id string) {
		now := time.Now().UTC()
		require.NoError(t, env.repo.StoreChat(&domainChatStorage.Chat{
			DeviceID: inboxDevA, JID: chatJID, Name: "x",
			LastMessageTime: now, CreatedAt: now, UpdatedAt: now}))
		require.NoError(t, env.repo.StoreMessage(&domainChatStorage.Message{
			ID: id, ChatJID: chatJID, DeviceID: inboxDevA, Sender: chatJID,
			Content: "pic", Timestamp: now, MediaType: "image", Filename: "photo.jpg",
			CreatedAt: now, UpdatedAt: now}))
	}
	seed("120363000000000000@g.us", "m-group")
	seed("status@broadcast", "m-status")
	_, err = env.svc.DownloadMedia(ctx, agent, inboxDevA, "120363000000000000@g.us", "m-group", "")
	require.NoError(t, err, "group media allowance")
	_, err = env.svc.DownloadMedia(ctx, agent, inboxDevA, "status@broadcast", "m-status", "")
	require.NoError(t, err, "status media allowance")

	// Revoked media: retained in Lite cache, GOWA row gone.
	// Supervisor (authorized prior viewer) can still fetch;
	// plain agent on closed chat cannot.
	_, err = env.st.UpsertCachedMessages(ctx, env.tenantA.ID, []store.CachedMessage{{
		ConnectionID: "", DeviceID: inboxDevA, ChatJID: inboxChatA1, ID: "m-revoked",
		Content: "deleted pic", MediaType: "image", Filename: "photo.jpg",
		IsRevoked: true, Timestamp: "2026-12-15T00:00:00Z",
	}}, store.UpsertCachedOptions{})
	require.NoError(t, err)
	_, err = env.svc.DownloadMedia(ctx, agent, inboxDevA, inboxChatA1, "m-revoked", "")
	require.ErrorIs(t, err, service.ErrContentRedacted, "revoked media redacted agent")
	dl, err := env.svc.DownloadMedia(ctx, env.sessionA(), inboxDevA, inboxChatA1, "m-revoked", "")
	require.NoError(t, err, "revoked media retained for supervisor")
	require.Equal(t, "image", dl.MediaType)
	_, _, data, err := env.svc.MediaFile(ctx, env.sessionA(), inboxDevA, inboxChatA1, "m-revoked", "")
	require.NoError(t, err)
	require.NotEmpty(t, data)
	thumb, err := env.svc.MediaThumbnail(ctx, env.sessionA(), inboxDevA, inboxChatA1, "m-revoked", "")
	require.NoError(t, err)
	require.NotEmpty(t, thumb.Data)
	// Cross-tenant revoked media: 404, no content (Instinct #213).
	_, err = env.svc.DownloadMedia(env.ctxB, env.sessionB(), inboxDevA, inboxChatA1, "m-revoked", "")
	require.ErrorIs(t, err, store.ErrNotFound, "cross-tenant revoked media")
	_, _, data, err = env.svc.MediaFile(env.ctxB, env.sessionB(), inboxDevA, inboxChatA1, "m-revoked", "")
	require.ErrorIs(t, err, store.ErrNotFound)
	require.Empty(t, data)

	// Unknown revoked id stays 404.
	_, err = env.svc.DownloadMedia(ctx, env.sessionA(), inboxDevA, inboxChatA1, "m-nope", "")
	require.ErrorIs(t, err, store.ErrNotFound)
}
