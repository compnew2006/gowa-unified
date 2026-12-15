package service_test

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	domainChatStorage "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/chatstorage"
	domainDevice "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/device"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/infrastructure/chatstorage"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	pkgError "github.com/aldinokemal/go-whatsapp-web-multidevice/pkg/error"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/pkg/sqlite"
	"github.com/stretchr/testify/require"
)

// PR5 (inbox read) service tests: seeded temp chat-storage DB, device A
// sees only device A's chats; cross-tenant chat read → 404; thumbnail
// returns a valid image for a seeded media row; R8 gate + I2 cache.

const (
	inboxDevA   = "1111111111@s.whatsapp.net"
	inboxDevB   = "2222222222@s.whatsapp.net"
	inboxChatA1 = "3333333333@s.whatsapp.net"
	inboxChatA2 = "4444444444@s.whatsapp.net"
	inboxChatB1 = "5555555555@s.whatsapp.net"
)

type inboxEnv struct {
	st       *store.Store
	repo     domainChatStorage.IChatStorageRepository
	fake     *fakeDeviceUsecase
	svc      *service.InboxService
	devices  *service.DeviceService
	gateways *service.GatewayService
	ctxA     context.Context
	ctxB     context.Context
	tenantA  *store.Tenant
	tenantB  *store.Tenant
	userA    *store.User
	userB    *store.User
	// mediaPNGPath is a real PNG file on disk for the seeded image
	// message m3, standing in for the file the message usecase download
	// writes (the service reads the file the fetcher points at).
	mediaPNGPath string
	mediaPNGSize int64
}

func newInboxEnv(t *testing.T) *inboxEnv {
	t.Helper()
	st := openTestStore(t)
	ctx := context.Background()

	db, err := sql.Open(sqlite.DriverName, ":memory:")
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	repo := chatstorage.NewStorageRepository(db)
	require.NoError(t, repo.InitializeSchema())

	tenants := service.NewTenantService(st)
	gateways := service.NewGatewayService(st)
	fake := newFakeDeviceUsecase()
	devices := service.NewDeviceService(st, tenants, fake, gateways)

	plan := mustPlan(t, st, 0, 0, 0)
	tenantA, userA, err := tenants.CreateTenantWithAdmin(ctx, "Acme", plan.ID, nil, "inbox-admin-a", "pw123456", "Acme Admin")
	require.NoError(t, err)
	tenantB, userB, err := tenants.CreateTenantWithAdmin(ctx, "Beta", plan.ID, nil, "inbox-admin-b", "pw123456", "Beta Admin")
	require.NoError(t, err)

	// Two embedded devices, one per tenant (logged in → storage ids).
	devA, err := fake.AddDevice(ctx, domainDevice.AddRequest{DeviceID: "main-a"})
	require.NoError(t, err)
	fake.setLoggedIn(devA.ID, inboxDevA, "1111111111")
	devB, err := fake.AddDevice(ctx, domainDevice.AddRequest{DeviceID: "main-b"})
	require.NoError(t, err)
	fake.setLoggedIn(devB.ID, inboxDevB, "2222222222")
	require.NoError(t, st.MapDevice(ctx, inboxDevA, tenantA.ID, "Line A"))
	require.NoError(t, st.MapDevice(ctx, inboxDevB, tenantB.ID, "Line B"))

	env := &inboxEnv{
		st: st, repo: repo, fake: fake, devices: devices, gateways: gateways,
		ctxA:    service.WithTenant(ctx, tenantA.ID, false),
		ctxB:    service.WithTenant(ctx, tenantB.ID, false),
		tenantA: tenantA, tenantB: tenantB, userA: userA, userB: userB,
	}
	env.seedChats(t)
	env.mediaPNGPath, env.mediaPNGSize = writeTestPNG(t, 800, 600)
	env.svc = service.NewInboxService(st, tenants, devices, gateways, repo,
		func(_ context.Context, deviceID, chatJID, messageID string) (string, string, int64, error) {
			return env.fakeMedia(deviceID, chatJID, messageID)
		},
		func(_ context.Context, deviceID, jid string) (string, []byte, error) {
			return env.fakeAvatar(deviceID, jid)
		},
	)
	return env
}

// sessionA/sessionB are the tenant admins' session users (role
// admin → supervisor view, so snippets stay visible for them).
func (e *inboxEnv) sessionA() *store.SessionUser {
	return &store.SessionUser{User: e.userA, TenantID: &e.tenantA.ID}
}

func (e *inboxEnv) sessionB() *store.SessionUser {
	return &store.SessionUser{User: e.userB, TenantID: &e.tenantB.ID}
}

// writeTestPNG writes a solid-gradient PNG to a temp file and returns
// its path + size.
func writeTestPNG(t *testing.T, w, h int) (string, int64) {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: uint8(x % 256), G: uint8(y % 256), B: 128, A: 255})
		}
	}
	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, img))
	f, err := os.CreateTemp("", "inbox-media-*.png")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.Remove(f.Name()) })
	_, err = f.Write(buf.Bytes())
	require.NoError(t, err)
	require.NoError(t, f.Close())
	return f.Name(), int64(buf.Len())
}

func (e *inboxEnv) seedChats(t *testing.T) {
	t.Helper()
	now := time.Now().UTC()
	seedChat := func(deviceID, jid, name string, lastMsg time.Time) {
		t.Helper()
		require.NoError(t, e.repo.StoreChat(&domainChatStorage.Chat{
			DeviceID: deviceID, JID: jid, Name: name,
			LastMessageTime: lastMsg, CreatedAt: lastMsg, UpdatedAt: lastMsg,
		}))
	}
	seedMsg := func(deviceID, chatJID, id, sender, content, mediaType string, ts time.Time, fromMe bool) {
		t.Helper()
		require.NoError(t, e.repo.StoreMessage(&domainChatStorage.Message{
			ID: id, ChatJID: chatJID, DeviceID: deviceID, Sender: sender,
			Content: content, Timestamp: ts, IsFromMe: fromMe,
			MediaType: mediaType, Filename: "photo.jpg", URL: "https://example.invalid/photo.jpg",
			FileLength: 1234, CreatedAt: ts, UpdatedAt: ts,
		}))
	}
	seedChat(inboxDevA, inboxChatA1, "Alice", now.Add(-time.Hour))
	seedChat(inboxDevA, inboxChatA2, "Bob", now.Add(-2*time.Hour))
	seedChat(inboxDevB, inboxChatB1, "Carol", now.Add(-30*time.Minute))
	seedMsg(inboxDevA, inboxChatA1, "m1", inboxChatA1, "hello world", "", now.Add(-3*time.Hour), false)
	seedMsg(inboxDevA, inboxChatA1, "m2", inboxDevA, "hello back", "", now.Add(-2*time.Hour), true)
	seedMsg(inboxDevA, inboxChatA1, "m3", inboxChatA1, "a photo for you", "image", now.Add(-time.Hour), false)
	seedMsg(inboxDevA, inboxChatA1, "m6", inboxChatA1, "a video for you", "video", now.Add(-30*time.Minute), false)
	seedMsg(inboxDevA, inboxChatA2, "m4", inboxChatA2, "goodbye", "", now.Add(-2*time.Hour), false)
	seedMsg(inboxDevB, inboxChatB1, "m5", inboxChatB1, "tenant B secret", "", now.Add(-30*time.Minute), false)
}

// fakeMedia points at the generated PNG for the seeded image message
// m3; any other message has no downloadable media.
func (e *inboxEnv) fakeMedia(deviceID, chatJID, messageID string) (string, string, int64, error) {
	if deviceID == inboxDevA && ((chatJID == inboxChatA1 && (messageID == "m3" || messageID == "m-revoked")) ||
		(chatJID == "120363000000000000@g.us" && messageID == "m-group") ||
		(chatJID == "status@broadcast" && messageID == "m-status")) {
		return "image/png", e.mediaPNGPath, e.mediaPNGSize, nil
	}
	return "", "", 0, fmt.Errorf("no media for message %s", messageID)
}

func (e *inboxEnv) fakeAvatar(deviceID, jid string) (string, []byte, error) {
	if jid == "1999999999@s.whatsapp.net" {
		// The real embedded fetcher reaches GOWA's MustLogin, which
		// panics ErrNotConnected for a disconnected device (PR26).
		panic(pkgError.ErrNotConnected)
	}
	if jid == "status@broadcast" {
		return "", nil, fmt.Errorf("no avatar for status")
	}
	if deviceID == inboxDevA && jid == inboxChatA1 {
		return "image/jpeg", []byte{0xff, 0xd8, 0xff, 0xe0}, nil
	}
	return "", nil, fmt.Errorf("avatar not set")
}

func TestInboxCrossDeviceLeak(t *testing.T) {
	env := newInboxEnv(t)

	// Tenant A lists chats: only device A's chats, never B's.
	res, err := env.svc.ListChats(env.ctxA, env.sessionA(), service.ChatListQuery{Limit: 100})
	require.NoError(t, err)
	require.Len(t, res.Data, 2)
	for _, c := range res.Data {
		require.Equal(t, inboxDevA, c.DeviceID)
		require.NotEqual(t, inboxChatB1, c.JID)
	}
	require.Equal(t, 2, res.Total)

	// Tenant A reading device B's chat → 404 (device belongs to B).
	_, err = env.svc.ListMessages(env.ctxA, env.userA.ID, inboxDevB, inboxChatB1, "", 50, 0, "", false)
	require.ErrorIs(t, err, store.ErrNotFound)

	// Tenant A reading a chat that lives on B's storage under A's device
	// id → 404 (device-scoped lookup, never a global one).
	_, err = env.svc.ListMessages(env.ctxA, env.userA.ID, inboxDevA, inboxChatB1, "", 50, 0, "", false)
	require.ErrorIs(t, err, store.ErrNotFound)
}

func TestInboxCrossTenantLeak(t *testing.T) {
	env := newInboxEnv(t)

	// Tenant B lists chats: only its own device's chats.
	res, err := env.svc.ListChats(env.ctxB, env.sessionB(), service.ChatListQuery{Limit: 100})
	require.NoError(t, err)
	require.Len(t, res.Data, 1)
	require.Equal(t, inboxChatB1, res.Data[0].JID)
	require.Equal(t, inboxDevB, res.Data[0].DeviceID)

	// Tenant B reading tenant A's chat on A's device → 404.
	_, err = env.svc.ListMessages(env.ctxB, env.userB.ID, inboxDevA, inboxChatA1, "", 50, 0, "", false)
	require.ErrorIs(t, err, store.ErrNotFound)

	// Tenant B's list/search must not surface A's chats either.
	res, err = env.svc.ListChats(env.ctxB, env.sessionB(), service.ChatListQuery{Limit: 100, Search: "Alice"})
	require.NoError(t, err)
	require.Empty(t, res.Data)
}

func TestInboxMessagePagination(t *testing.T) {
	env := newInboxEnv(t)

	page1, err := env.svc.ListMessages(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", 2, 0, "", false)
	require.NoError(t, err)
	require.Equal(t, 4, page1.Pagination.Total)
	require.Len(t, page1.Data, 2)

	page2, err := env.svc.ListMessages(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", 2, 2, "", false)
	require.NoError(t, err)
	require.Len(t, page2.Data, 2)
	require.Equal(t, "m6", page1.Data[0].ID, "newest first")
	require.Equal(t, "m3", page1.Data[1].ID)
	require.Equal(t, "m2", page2.Data[0].ID)
	require.Equal(t, "m1", page2.Data[1].ID)

	// Media-only filter keeps just the image + video messages.
	media, err := env.svc.ListMessages(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", 50, 0, "", true)
	require.NoError(t, err)
	require.Len(t, media.Data, 2)
	require.Equal(t, "m6", media.Data[0].ID)
	require.Equal(t, "m3", media.Data[1].ID)
}

func TestInboxMessageSearch(t *testing.T) {
	env := newInboxEnv(t)

	res, err := env.svc.ListMessages(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", 50, 0, "hello", false)
	require.NoError(t, err)
	require.Len(t, res.Data, 2)
	for _, m := range res.Data {
		require.Contains(t, strings.ToLower(m.Content), "hello")
	}

	res, err = env.svc.ListMessages(env.ctxA, env.userA.ID, inboxDevA, inboxChatA1, "", 50, 0, "photo", false)
	require.NoError(t, err)
	require.Len(t, res.Data, 1)
	require.Equal(t, "m3", res.Data[0].ID)
}

func TestInboxChatLists(t *testing.T) {
	env := newInboxEnv(t)

	created, err := env.svc.CreateChatList(env.ctxA, env.userA.ID, "Family")
	require.NoError(t, err)
	require.Equal(t, "Family", created.Name)

	lists, err := env.svc.ListChatLists(env.ctxA, env.sessionA())
	require.NoError(t, err)
	require.Len(t, lists, 1)

	// Membership round-trip on a chat the tenant owns.
	saved, err := env.svc.SetChatListMembership(env.ctxA, env.sessionA(), inboxDevA, inboxChatA1, "", []int64{created.ID})
	require.NoError(t, err)
	require.Equal(t, []int64{created.ID}, saved)

	res, err := env.svc.ListChats(env.ctxA, env.sessionA(), service.ChatListQuery{Limit: 100})
	require.NoError(t, err)
	for _, c := range res.Data {
		if c.JID == inboxChatA1 {
			require.Equal(t, []int64{created.ID}, c.ListIDs)
		}
	}

	// Tenant B cannot see or delete tenant A's list.
	lists, err = env.svc.ListChatLists(env.ctxB, env.sessionB())
	require.NoError(t, err)
	require.Empty(t, lists)
	deleted, err := env.svc.DeleteChatList(env.ctxB, env.userB.ID, created.ID)
	require.NoError(t, err)
	require.False(t, deleted)

	// Membership on a chat the tenant does not own → 404.
	_, err = env.svc.SetChatListMembership(env.ctxA, env.sessionA(), inboxDevB, inboxChatB1, "", []int64{created.ID})
	require.ErrorIs(t, err, store.ErrNotFound)

	deleted, err = env.svc.DeleteChatList(env.ctxA, env.userA.ID, created.ID)
	require.NoError(t, err)
	require.True(t, deleted)
}

func TestInboxReadFavouriteMute(t *testing.T) {
	env := newInboxEnv(t)

	// Mark read returns a seq; the chat then shows as read (unread 0).
	seq, err := env.svc.MarkChatRead(env.ctxA, &store.SessionUser{User: env.userA}, inboxDevA, inboxChatA1, "")
	require.NoError(t, err)
	require.GreaterOrEqual(t, seq, int64(0))

	// Mark unread on a chat of another tenant's device → 404.
	err = env.svc.MarkChatUnread(env.ctxA, &store.SessionUser{User: env.userA}, inboxDevB, inboxChatB1, "")
	require.ErrorIs(t, err, store.ErrNotFound)

	// Favourite + mute enrich the chat list row.
	require.NoError(t, env.svc.SetChatFavourite(env.ctxA, &store.SessionUser{User: env.userA}, inboxDevA, inboxChatA1, "", true))
	mutedUntil, err := env.svc.SetChatMute(env.ctxA, &store.SessionUser{User: env.userA}, inboxDevA, inboxChatA1, "", "8h")
	require.NoError(t, err)
	require.Greater(t, mutedUntil, time.Now().UnixMilli())

	res, err := env.svc.ListChats(env.ctxA, env.sessionA(), service.ChatListQuery{Limit: 100})
	require.NoError(t, err)
	for _, c := range res.Data {
		if c.JID == inboxChatA1 {
			require.True(t, c.IsFavourite)
			require.Equal(t, mutedUntil, c.MutedUntilMs)
			require.Contains(t, res.MutedKeys, "::"+inboxDevA+"::"+inboxChatA1)
		}
	}

	// Unmute clears it.
	mutedUntil, err = env.svc.SetChatMute(env.ctxA, &store.SessionUser{User: env.userA}, inboxDevA, inboxChatA1, "", "unmute")
	require.NoError(t, err)
	require.Equal(t, int64(0), mutedUntil)

	// Bad duration → validation error.
	_, err = env.svc.SetChatMute(env.ctxA, &store.SessionUser{User: env.userA}, inboxDevA, inboxChatA1, "", "forever")
	require.Error(t, err)
}

func TestInboxThumbnail(t *testing.T) {
	env := newInboxEnv(t)

	// Seeded image message → valid JPEG thumbnail, max 320px.
	thumb, err := env.svc.MediaThumbnail(env.ctxA, env.sessionA(), inboxDevA, inboxChatA1, "m3", "")
	require.NoError(t, err)
	require.Equal(t, "image/jpeg", thumb.ContentType)
	require.LessOrEqual(t, thumb.Width, 320)
	require.LessOrEqual(t, thumb.Height, 320)
	require.Equal(t, 320, thumb.Width, "800x600 scales to 320 wide")
	img, format, err := image.Decode(bytes.NewReader(thumb.Data))
	require.NoError(t, err)
	require.Equal(t, "jpeg", format)
	require.Equal(t, 320, img.Bounds().Dx())
	require.Equal(t, 240, img.Bounds().Dy())

	// A text message has no media at all → 404.
	_, err = env.svc.MediaThumbnail(env.ctxA, env.sessionA(), inboxDevA, inboxChatA1, "m1", "")
	require.ErrorIs(t, err, store.ErrNotFound)

	// A video message has media but no image thumbnail → 415.
	_, err = env.svc.MediaThumbnail(env.ctxA, env.sessionA(), inboxDevA, inboxChatA1, "m6", "")
	require.Error(t, err)
	var gwErr *service.GatewayError
	require.ErrorAs(t, err, &gwErr)
	require.Equal(t, "THUMBNAIL_UNSUPPORTED", gwErr.Code)
	require.Equal(t, 415, gwErr.Status)

	// Unknown message → 404.
	_, err = env.svc.MediaThumbnail(env.ctxA, env.sessionA(), inboxDevA, inboxChatA1, "nope", "")
	require.ErrorIs(t, err, store.ErrNotFound)
}

func TestInboxMediaDownload(t *testing.T) {
	env := newInboxEnv(t)

	dl, err := env.svc.DownloadMedia(env.ctxA, env.sessionA(), inboxDevA, inboxChatA1, "m3", "")
	require.NoError(t, err)
	require.Equal(t, "m3", dl.MessageID)
	require.Equal(t, "image", dl.MediaType)
	require.Contains(t, dl.ProxyURL, "/api/unified/media/file")
	require.Contains(t, dl.ProxyURL, "m3")

	// Text message → no media available (404).
	_, err = env.svc.DownloadMedia(env.ctxA, env.sessionA(), inboxDevA, inboxChatA1, "m1", "")
	require.ErrorIs(t, err, store.ErrNotFound)

	// Cross-tenant media → 404.
	_, err = env.svc.DownloadMedia(env.ctxA, env.sessionA(), inboxDevB, inboxChatB1, "m5", "")
	require.ErrorIs(t, err, store.ErrNotFound)
}

func TestInboxAvatar(t *testing.T) {
	env := newInboxEnv(t)

	ct, data, found, err := env.svc.Avatar(env.ctxA, &store.SessionUser{}, inboxDevA, inboxChatA1, "", false)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, "image/jpeg", ct)
	require.NotEmpty(t, data)

	// status@broadcast never has an avatar.
	_, _, found, err = env.svc.Avatar(env.ctxA, &store.SessionUser{}, inboxDevA, "status@broadcast", "", false)
	require.NoError(t, err)
	require.False(t, found)

	// No avatar set for this JID → not found (the route answers 204).
	_, _, found, err = env.svc.Avatar(env.ctxA, &store.SessionUser{}, inboxDevA, inboxChatA2, "", false)
	require.NoError(t, err)
	require.False(t, found)

	// Cross-tenant avatar → no avatar (PR26: never an error to the
	// caller — a 401/404 here must not read as session expiry; the
	// 204 leaks nothing about the other tenant's device).
	_, _, found, err = env.svc.Avatar(env.ctxA, &store.SessionUser{}, inboxDevB, inboxChatB1, "", false)
	require.NoError(t, err)
	require.False(t, found)
}

// --- R8 gate: CONNECTION_HAS_DEVICES on gateway-connection delete ---

func TestConnectionDeleteBlockedWithCachedDevices(t *testing.T) {
	env := newInboxEnv(t)
	ctx := env.ctxA

	mock := newMockGowaServer(t)
	conn, err := env.gateways.CreateConnection(ctx, service.GatewayConnectionInput{
		Name: "Remote", URL: mock.srv.URL, Username: "gowa-user", Password: "secret", Enabled: false,
	})
	require.NoError(t, err)

	// No cached devices yet → delete succeeds.
	require.NoError(t, env.gateways.DeleteConnection(ctx, conn.ID))

	conn, err = env.gateways.CreateConnection(ctx, service.GatewayConnectionInput{
		Name: "Remote", URL: mock.srv.URL, Username: "gowa-user", Password: "secret", Enabled: false,
	})
	require.NoError(t, err)

	// One cached device row → delete is blocked with CONNECTION_HAS_DEVICES.
	require.NoError(t, env.st.UpsertConnectionDevices(ctx, env.tenantA.ID, conn.ID, []store.ConnectionDevice{
		{TenantID: env.tenantA.ID, ConnectionID: conn.ID, DeviceID: "966500000001@s.whatsapp.net", GatewayDeviceID: "remote-1", LastSeenAt: time.Now().UTC()},
	}))
	err = env.gateways.DeleteConnection(ctx, conn.ID)
	require.Error(t, err)
	var gwErr *service.GatewayError
	require.ErrorAs(t, err, &gwErr)
	require.Equal(t, "CONNECTION_HAS_DEVICES", gwErr.Code)
	require.Equal(t, 400, gwErr.Status)

	// The connection is still there.
	_, err = env.gateways.GetConnection(ctx, conn.ID)
	require.NoError(t, err)

	// After the cache rows are gone the delete succeeds and cleans up.
	require.NoError(t, env.st.DeleteConnectionDevices(ctx, env.tenantA.ID, conn.ID))
	require.NoError(t, env.gateways.DeleteConnection(ctx, conn.ID))
	_, err = env.gateways.GetConnection(ctx, conn.ID)
	require.ErrorIs(t, err, store.ErrNotFound)
}

// --- I2 follow-up: per-connection device cache feeds resolution ---

func TestRemoteResolutionUsesDeviceCache(t *testing.T) {
	env := newInboxEnv(t)
	ctx := env.ctxA

	// A mock gateway that is DOWN (server closed): the live fan-out
	// cannot confirm anything.
	mock := newMockGowaServer(t)
	mock.srv.Close()
	conn, err := env.gateways.CreateConnection(ctx, service.GatewayConnectionInput{
		Name: "Down", URL: mock.srv.URL, Username: "gowa-user", Password: "secret", Enabled: false,
	})
	require.NoError(t, err)
	// Enable without probing (pure flag flip): the gateway is down, so
	// any live call to it must fail unreachable, never "not found".
	_, err = env.gateways.SetConnectionEnabled(ctx, conn.ID, true)
	require.NoError(t, err)

	// The device is mapped to the tenant but has NO cache row: resolution
	// fans out live, finds nothing → 404.
	require.NoError(t, env.st.MapDevice(ctx, "966500000001@s.whatsapp.net", env.tenantA.ID, "Remote 1"))
	_, err = env.devices.Status(ctx, &store.SessionUser{}, "966500000001@s.whatsapp.net", "")
	require.ErrorIs(t, err, store.ErrNotFound)

	// Seed the cache row (as a list call would): resolution now comes
	// from local data, so the call reaches the (down) gateway and fails
	// as unreachable — NOT as "device not found".
	require.NoError(t, env.st.UpsertConnectionDevices(ctx, env.tenantA.ID, conn.ID, []store.ConnectionDevice{
		{TenantID: env.tenantA.ID, ConnectionID: conn.ID, DeviceID: "966500000001@s.whatsapp.net", GatewayDeviceID: "remote-1", LastSeenAt: time.Now().UTC()},
	}))
	_, err = env.devices.Status(ctx, &store.SessionUser{}, "966500000001@s.whatsapp.net", "")
	require.Error(t, err)
	require.NotErrorIs(t, err, store.ErrNotFound)
	var gwErr *service.GatewayError
	require.ErrorAs(t, err, &gwErr)
	require.Equal(t, "GOWA_UNREACHABLE", gwErr.Code)
}

// --- I2 follow-up: a down connection still shows its cached devices
// in the accounts surface (never in the chat list) ---

func TestAssignableAccountsFallBackToCachedDevices(t *testing.T) {
	env := newInboxEnv(t)
	ctx := env.ctxA

	mock := newMockGowaServer(t)
	conn, err := env.gateways.CreateConnection(ctx, service.GatewayConnectionInput{
		Name: "Flaky", URL: mock.srv.URL, Username: "gowa-user", Password: "secret", Enabled: true,
	})
	require.NoError(t, err)
	require.NoError(t, env.st.MapDevice(ctx, "966500000001@s.whatsapp.net", env.tenantA.ID, "Remote 1"))

	// While the gateway is up, the device lists live and populates the cache.
	accounts, err := env.devices.ListUnifiedAccounts(ctx, &store.SessionUser{})
	require.NoError(t, err)
	require.Len(t, accounts, 2, "1 embedded + 1 remote")

	// The gateway goes down: the live list fails, but the cached device
	// still surfaces (source "cached", connection unreachable).
	mock.srv.Close()
	accounts, err = env.devices.ListUnifiedAccounts(ctx, &store.SessionUser{})
	require.NoError(t, err)
	require.Len(t, accounts, 2, "1 embedded live + 1 remote cached")
	var cached *service.AccountSummary
	for i := range accounts {
		if accounts[i].ID == "966500000001@s.whatsapp.net" {
			cached = &accounts[i]
		}
	}
	require.NotNil(t, cached, "cached remote device must surface while the gateway is down")
	require.Equal(t, "cached", cached.Source)
	require.Equal(t, "unreachable", cached.ConnectionStatus)
	require.Equal(t, conn.ID, cached.ConnectionID)

	// The chat list, however, never serves chats from a down gateway.
	res, err := env.svc.ListChats(ctx, env.sessionA(), service.ChatListQuery{Limit: 100})
	require.NoError(t, err)
	require.Len(t, res.Data, 2, "only the embedded chats; no remote chats while down")
	require.NotEmpty(t, res.ConnectionErrors)
}

// --- Remote inbox reads through a mock gateway ---

func TestInboxRemoteChats(t *testing.T) {
	env := newInboxEnv(t)
	ctx := env.ctxA

	mux := http.NewServeMux()
	mux.HandleFunc("/devices", func(w http.ResponseWriter, r *http.Request) {
		writeGowaEnvelope(w, gowaDevicesPage([]map[string]any{
			{"id": "remote-1", "phone_number": "966500000001", "state": "logged_in",
				"jid": "966500000001@s.whatsapp.net", "created_at": "2026-12-11T00:00:00Z"},
		}))
	})
	mux.HandleFunc("/app/info", func(w http.ResponseWriter, r *http.Request) {
		writeGowaEnvelope(w, map[string]any{"version": "1.0.0", "os": "linux", "base_path": ""})
	})
	mux.HandleFunc("/chats", func(w http.ResponseWriter, r *http.Request) {
		// The remote gateway is device-scoped by header.
		require.Equal(t, "remote-1", r.Header.Get("X-Device-Id"))
		writeGowaEnvelope(w, map[string]any{
			"data": []map[string]any{
				{"jid": "7777777777@s.whatsapp.net", "name": "Remote Chat",
					"last_message_time": "2026-12-11T10:00:00Z", "ephemeral_expiration": 0,
					"created_at": "2026-12-11T09:00:00Z", "updated_at": "2026-12-11T10:00:00Z", "archived": false},
			},
			"pagination": map[string]any{"limit": 100, "offset": 0, "total": 1},
		})
	})
	mux.HandleFunc("/chat/7777777777@s.whatsapp.net/messages", func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "remote-1", r.Header.Get("X-Device-Id"))
		writeGowaEnvelope(w, map[string]any{
			"data": []map[string]any{
				{"id": "rm1", "chat_jid": "7777777777@s.whatsapp.net", "sender_jid": "7777777777@s.whatsapp.net",
					"content": "remote hello", "timestamp": "2026-12-11T10:00:00Z", "is_from_me": false,
					"media_type": "", "filename": "", "url": "", "file_length": 0,
					"created_at": "2026-12-11T10:00:00Z", "updated_at": "2026-12-11T10:00:00Z"},
			},
			"pagination": map[string]any{"limit": 50, "offset": 0, "total": 1},
			"chat_info": map[string]any{"jid": "7777777777@s.whatsapp.net", "name": "Remote Chat",
				"last_message_time": "2026-12-11T10:00:00Z", "ephemeral_expiration": 0,
				"created_at": "2026-12-11T09:00:00Z", "updated_at": "2026-12-11T10:00:00Z", "archived": false},
		})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	conn, err := env.gateways.CreateConnection(ctx, service.GatewayConnectionInput{
		Name: "Remote", URL: srv.URL, Username: "", Password: "", Enabled: true,
	})
	require.NoError(t, err)
	require.NoError(t, env.st.MapDevice(ctx, "966500000001@s.whatsapp.net", env.tenantA.ID, "Remote 1"))

	// Listing accounts populates the per-connection device cache (I2).
	accounts, err := env.devices.ListUnifiedAccounts(ctx, &store.SessionUser{})
	require.NoError(t, err)
	require.Len(t, accounts, 2, "1 embedded + 1 remote")
	n, err := env.st.CountConnectionDevices(ctx, env.tenantA.ID, conn.ID)
	require.NoError(t, err)
	require.Equal(t, 1, n, "list populated the device cache")

	// The unified list now includes the remote chat, tagged per connection.
	res, err := env.svc.ListChats(ctx, env.sessionA(), service.ChatListQuery{Limit: 100})
	require.NoError(t, err)
	require.Len(t, res.Data, 3)
	var remote *service.UnifiedChat
	for i := range res.Data {
		if res.Data[i].JID == "7777777777@s.whatsapp.net" {
			remote = &res.Data[i]
		}
	}
	require.NotNil(t, remote, "remote chat must be listed")
	require.Equal(t, conn.ID, remote.ConnectionID)
	require.Equal(t, "966500000001@s.whatsapp.net", remote.DeviceID)

	// Remote messages come from the remote gateway.
	msgs, err := env.svc.ListMessages(ctx, env.userA.ID, "966500000001@s.whatsapp.net", "7777777777@s.whatsapp.net", "", 50, 0, "", false)
	require.NoError(t, err)
	require.Len(t, msgs.Data, 1)
	require.Equal(t, "remote hello", msgs.Data[0].Content)

	// Tenant B must not see the remote chat (it is mapped to A only).
	res, err = env.svc.ListChats(env.ctxB, env.sessionB(), service.ChatListQuery{Limit: 100})
	require.NoError(t, err)
	for _, c := range res.Data {
		require.NotEqual(t, "7777777777@s.whatsapp.net", c.JID)
	}
}

// PR26 (D27): the Lite inbox derives its empty states and the
// multi-number account name from accounts[] + device_display_name /
// device_state on each chat (Lite UnifiedChatsResponse contract).
// The Go response must carry them — also when a search matches
// nothing, so "no results" never reads as "no linked account".
func TestInboxListChatsAccountsAndDeviceName(t *testing.T) {
	env := newInboxEnv(t)

	res, err := env.svc.ListChats(env.ctxA, env.sessionA(), service.ChatListQuery{Limit: 100})
	require.NoError(t, err)
	require.Len(t, res.Accounts, 1, "only tenant A's account")
	require.Equal(t, inboxDevA, res.Accounts[0].ID)
	require.Equal(t, "Line A", res.Accounts[0].DisplayName)
	require.Equal(t, "logged_in", res.Accounts[0].State)
	require.NotNil(t, res.Accounts[0].PhoneNumber)
	require.False(t, res.NoEnabledConnections)
	require.Equal(t, 2, res.Pagination.Total)
	for _, c := range res.Data {
		require.Equal(t, "Line A", c.DeviceDisplayName)
		require.Equal(t, "logged_in", c.DeviceState)
	}

	// Search with no match: data empty, accounts still present.
	res, err = env.svc.ListChats(env.ctxA, env.sessionA(), service.ChatListQuery{Limit: 100, Search: "zzz-no-match"})
	require.NoError(t, err)
	require.Empty(t, res.Data)
	require.Len(t, res.Accounts, 1)
	require.Equal(t, "Line A", res.Accounts[0].DisplayName)
}

// PR26 (D27, proven live): a disconnected/unresolvable device made
// GET /api/unified/avatar answer 401 AUTHENTICATION_ERROR, and the
// Lite http interceptor treated it as session expiry — opening the
// inbox logged the operator out. A missing avatar is never an error
// to the caller: resolve/fetch failures answer "no avatar" (204).
func TestInboxAvatarUnresolvableDeviceIsNoAvatar(t *testing.T) {
	env := newInboxEnv(t)
	_, _, found, err := env.svc.Avatar(env.ctxA, &store.SessionUser{}, "no-such-device", inboxChatA1, "", false)
	require.NoError(t, err)
	require.False(t, found)
}

// PR26 (D27): the MustLogin panic must surface as "no avatar", not a
// 401 that logs the operator out.
func TestInboxAvatarDisconnectedPanicIsNoAvatar(t *testing.T) {
	env := newInboxEnv(t)
	_, _, found, err := env.svc.Avatar(env.ctxA, &store.SessionUser{}, inboxDevA, "1999999999@s.whatsapp.net", "", false)
	require.NoError(t, err)
	require.False(t, found)
}

// Snippet privacy (owner decision 2026-12-12 «اخفي المقتطف عن غير
// المسندة ليه»): the chat list serves last_message_text only when
// the messages endpoint would serve content to that caller —
// supervisor/view-all, or open + assigned to the caller. Groups
// never enter the list at all (isExcludedFromUnifiedChats).
// Unassigned, assigned-to-other and closed chats keep
// name/JID/time/type/unread with an empty snippet.
func TestListChatsSnippetRedaction(t *testing.T) {
	env := newInboxEnv(t)
	ctx := context.Background()
	now := time.Now().UTC()

	const (
		chatClosed     = "6666666666@s.whatsapp.net" // closed, was agent1's
		chatUnassigned = "7777777777@s.whatsapp.net" // no assignment row
		chatGroup      = "120363000000000000@g.us"   // non-lifecycle
	)
	for jid, name := range map[string]string{
		chatClosed: "Closed", chatUnassigned: "Pending", chatGroup: "Group",
	} {
		require.NoError(t, env.repo.StoreChat(&domainChatStorage.Chat{
			DeviceID: inboxDevA, JID: jid, Name: name,
			LastMessageTime: now, CreatedAt: now, UpdatedAt: now,
		}))
	}

	mkAgent := func(username string) *store.User {
		u, err := env.st.CreateUser(ctx, &store.User{
			TenantID: &env.tenantA.ID, Username: username, DisplayName: username,
			Role: "agent", PasswordHash: "x", IsActive: true,
		})
		require.NoError(t, err)
		return u
	}
	agent1 := mkAgent("snippet-agent-1")
	agent2 := mkAgent("snippet-agent-2")
	viewer := mkAgent("snippet-viewer")
	session := func(u *store.User, perms ...string) *store.SessionUser {
		return &store.SessionUser{User: u, TenantID: &env.tenantA.ID, Permissions: perms}
	}

	assign := func(chatJID, status string, assignee *int64) {
		_, _, err := env.st.SaveAssignmentEventCAS(ctx, env.tenantA.ID, store.AssignmentState{},
			&store.ChatAssignment{
				ConnectionID: "", DeviceID: inboxDevA, ChatJID: chatJID,
				Status: status, AssignedUserID: assignee,
			},
			&store.LifecycleEvent{EventType: "claimed", ActorName: "test"})
		require.NoError(t, err)
	}
	assign(inboxChatA1, "open", &agent1.ID)  // agent1's open chat
	assign(inboxChatA2, "open", &agent2.ID)  // assigned to other
	assign(chatClosed, "closed", &agent1.ID) // closed, even for its agent
	// chatUnassigned + chatGroup: no assignment row (pending / n/a).

	// One cached preview per chat (the snippet source). A2's is a
	// media caption, to pin type-kept/text-redacted.
	previews := []store.CachedMessage{
		{DeviceID: inboxDevA, ChatJID: inboxChatA1, ID: "s1", SenderJID: inboxChatA1, Content: "secret-mine", TimestampMs: now.UnixMilli()},
		{DeviceID: inboxDevA, ChatJID: inboxChatA2, ID: "s2", SenderJID: inboxChatA2, Content: "secret-other", MediaType: "image", TimestampMs: now.UnixMilli()},
		{DeviceID: inboxDevA, ChatJID: chatClosed, ID: "s3", SenderJID: chatClosed, Content: "secret-closed", TimestampMs: now.UnixMilli()},
		{DeviceID: inboxDevA, ChatJID: chatUnassigned, ID: "s4", SenderJID: chatUnassigned, Content: "secret-pending", TimestampMs: now.UnixMilli()},
		{DeviceID: inboxDevA, ChatJID: chatGroup, ID: "s5", SenderJID: inboxChatA1, Content: "group hello", TimestampMs: now.UnixMilli()},
	}
	_, err := env.st.UpsertCachedMessages(ctx, env.tenantA.ID, previews, store.UpsertCachedOptions{MarkUnreadCandidate: true})
	require.NoError(t, err)

	snippets := func(user *store.SessionUser) map[string]service.UnifiedChat {
		res, err := env.svc.ListChats(env.ctxA, user, service.ChatListQuery{Limit: 100})
		require.NoError(t, err)
		out := map[string]service.UnifiedChat{}
		for _, c := range res.Data {
			out[c.JID] = c
		}
		return out
	}

	// Plain agent: only own open chat shows text; the group is not
	// in the inbox list at all.
	got := snippets(session(agent1, "chats:read"))
	require.Equal(t, "secret-mine", got[inboxChatA1].LastMessageText)
	require.Empty(t, got[inboxChatA2].LastMessageText, "assigned to other")
	require.Empty(t, got[chatClosed].LastMessageText, "closed")
	require.Empty(t, got[chatUnassigned].LastMessageText, "unassigned/pending")
	_, groupListed := got[chatGroup]
	require.False(t, groupListed, "group excluded from inbox list")
	// Redaction removes only the text: identity/type/time/unread stay.
	other := got[inboxChatA2]
	require.Equal(t, "Bob", other.Name)
	require.Equal(t, "image", other.LastMessageType)
	require.NotEmpty(t, other.LastMessageTime)
	require.Positive(t, other.UnreadCount)

	// The other agent sees the mirror image.
	got = snippets(session(agent2, "chats:read"))
	require.Empty(t, got[inboxChatA1].LastMessageText)
	require.Equal(t, "secret-other", got[inboxChatA2].LastMessageText)
	require.Empty(t, got[chatClosed].LastMessageText)
	require.Empty(t, got[chatUnassigned].LastMessageText)

	// chats:view_all (no admin role) and the tenant admin
	// (supervisor) see every snippet.
	for name, user := range map[string]*store.SessionUser{
		"view_all": session(viewer, "chats:read", "chats:view_all"),
		"admin":    env.sessionA(),
	} {
		got = snippets(user)
		require.Equal(t, "secret-mine", got[inboxChatA1].LastMessageText, name)
		require.Equal(t, "secret-other", got[inboxChatA2].LastMessageText, name)
		require.Equal(t, "secret-closed", got[chatClosed].LastMessageText, name)
		require.Equal(t, "secret-pending", got[chatUnassigned].LastMessageText, name)
	}

	// Cross-tenant: B's list never carries A's chats or secrets,
	// and B reading A's messages is still 404 (ErrNotFound).
	resB, err := env.svc.ListChats(env.ctxB, env.sessionB(), service.ChatListQuery{Limit: 100})
	require.NoError(t, err)
	for _, c := range resB.Data {
		require.NotContains(t, c.LastMessageText, "secret-")
		require.NotEqual(t, inboxDevA, c.DeviceID)
	}
	_, err = env.svc.ListMessagesForUser(env.ctxB, env.sessionB(), inboxDevA, inboxChatA1, "", 50, 0, "", false)
	require.ErrorIs(t, err, store.ErrNotFound)

	// Messages endpoint behavior unchanged: same caller, same rule.
	msgs, err := env.svc.ListMessagesForUser(env.ctxA, session(agent1, "chats:read"), inboxDevA, inboxChatA2, "", 50, 0, "", false)
	require.NoError(t, err)
	require.True(t, msgs.ContentRedacted)
	require.Equal(t, "assigned_other", msgs.RedactionReason)
	require.Empty(t, msgs.Data)
	msgs, err = env.svc.ListMessagesForUser(env.ctxA, session(agent1, "chats:read"), inboxDevA, inboxChatA1, "", 50, 0, "", false)
	require.NoError(t, err)
	require.False(t, msgs.ContentRedacted)
	require.NotEmpty(t, msgs.Data)
}

// S9: a remote gateway's no-avatar 404 is a miss (found=false, route
// answers 204, cached as "none"), never an error propagated to the UI.
func TestInboxAvatarRemoteNoAvatarIs204(t *testing.T) {
	env := newInboxEnv(t)
	ctx := env.ctxA
	avatarCalls := 0
	mux := http.NewServeMux()
	mux.HandleFunc("/devices", func(w http.ResponseWriter, r *http.Request) {
		writeGowaEnvelope(w, gowaDevicesPage([]map[string]any{
			{"id": "remote-1", "phone_number": "966500000001", "state": "logged_in",
				"jid": "966500000001@s.whatsapp.net", "created_at": "2026-12-11T00:00:00Z"},
		}))
	})
	mux.HandleFunc("/app/info", func(w http.ResponseWriter, r *http.Request) {
		writeGowaEnvelope(w, map[string]any{"version": "1.0.0", "os": "linux", "base_path": ""})
	})
	mux.HandleFunc("/user/avatar", func(w http.ResponseWriter, r *http.Request) {
		avatarCalls++
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"code":"NOT_FOUND","message":"avatar not found"}`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	conn, err := env.gateways.CreateConnection(ctx, service.GatewayConnectionInput{
		Name: "Remote", URL: srv.URL, Enabled: true,
	})
	require.NoError(t, err)
	require.NoError(t, env.st.MapDevice(ctx, "966500000001@s.whatsapp.net", env.tenantA.ID, "Remote 1"))

	_, _, found, err := env.svc.Avatar(ctx, &store.SessionUser{}, "966500000001@s.whatsapp.net", inboxChatA1, conn.ID, false)
	require.NoError(t, err)
	require.False(t, found)
	require.Equal(t, 1, avatarCalls)

	// The miss is cached (1h): a second call does not re-hit the gateway.
	_, _, found, err = env.svc.Avatar(ctx, &store.SessionUser{}, "966500000001@s.whatsapp.net", inboxChatA1, conn.ID, false)
	require.NoError(t, err)
	require.False(t, found)
	require.Equal(t, 1, avatarCalls)
}
