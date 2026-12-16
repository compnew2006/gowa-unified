package service_test

import (
	"strings"
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// Send-link with custom preview (upstream v10.5): fields forwarded,
// idempotent replay, validation before dispatch, cross-tenant 404.
func TestSendLinkPreview(t *testing.T) {
	env := newSendEnv(t)
	caller := env.ienv.sessionA()

	res, err := env.svc.SendLink(env.ctxA, caller, inboxDevA, inboxChatA1, "",
		"https://example.com/page", "شوف ده",
		service.LinkPreview{Title: "عنوان", Description: "وصف", ThumbnailURL: "https://example.com/t.png"},
		"link-key-1")
	require.NoError(t, err)
	require.Equal(t, "sent", res.Status)
	require.Equal(t, 1, env.sender.linkCalls)
	require.Equal(t, "عنوان", env.sender.lastLink.PreviewTitle)
	require.Equal(t, "وصف", env.sender.lastLink.PreviewDescription)
	require.Equal(t, "https://example.com/t.png", env.sender.lastLink.PreviewThumbnailURL)
	require.Equal(t, "https://example.com/page", env.sender.lastLink.Link)

	res2, err := env.svc.SendLink(env.ctxA, caller, inboxDevA, inboxChatA1, "",
		"https://example.com/page", "شوف ده",
		service.LinkPreview{Title: "عنوان", Description: "وصف", ThumbnailURL: "https://example.com/t.png"},
		"link-key-1")
	require.NoError(t, err)
	require.Equal(t, res.MessageID, res2.MessageID)
	require.Equal(t, 1, env.sender.linkCalls)

	// Same key, different content: conflict, no dispatch/cache refill.
	_, err = env.svc.SendLink(env.ctxA, caller, inboxDevA, inboxChatA1, "",
		"https://example.com/other", "غيره", service.LinkPreview{}, "link-key-1")
	require.ErrorIs(t, err, service.ErrIdempotencyConflict)
	require.Equal(t, 1, env.sender.linkCalls)

	for _, tc := range []struct {
		name    string
		link    string
		caption string
		preview service.LinkPreview
	}{
		{"bad link", "example.com", "c", service.LinkPreview{}},
		{"ftp link", "ftp://example.com/x", "c", service.LinkPreview{}},
		{"no caption", "https://example.com", " ", service.LinkPreview{}},
		{"title too long", "https://example.com", "c", service.LinkPreview{Title: strings.Repeat("a", 513)}},
		{"desc too long", "https://example.com", "c", service.LinkPreview{Description: strings.Repeat("a", 2049)}},
		{"bad thumb", "https://example.com", "c", service.LinkPreview{ThumbnailURL: "javascript:alert(1)"}},
	} {
		_, err := env.svc.SendLink(env.ctxA, caller, inboxDevA, inboxChatA1, "", tc.link, tc.caption, tc.preview, "")
		require.Error(t, err, tc.name)
		require.IsType(t, &service.ValidationError{}, err, tc.name)
	}
	require.Equal(t, 1, env.sender.linkCalls)

	_, err = env.svc.SendLink(env.ctxB, env.ienv.sessionB(), inboxDevA, inboxChatA1, "",
		"https://example.com", "c", service.LinkPreview{}, "")
	require.ErrorIs(t, err, store.ErrNotFound)
	_, err = env.svc.SendLink(env.ctxA, nil, inboxDevA, inboxChatA1, "",
		"https://example.com", "c", service.LinkPreview{}, "")
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	require.Equal(t, 1, env.sender.linkCalls)
}
