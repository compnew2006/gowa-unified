package service_test

import (
	"testing"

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
