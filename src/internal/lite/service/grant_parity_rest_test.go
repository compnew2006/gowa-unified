package service_test

import (
	"context"
	"testing"
	"time"

	domainChatStorage "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/chatstorage"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// Grant parity PR-C (remaining surfaces): device manage,
// newsletters, statuses/calls, notes/media/lists/business-hours.
// Same semantics as PR-A/B: empty grant = unrestricted, scoped =
// exact (connection, device), bare = device on any connection, nil
// actor fails closed, tenancy first (cross-tenant 404 before
// in-tenant ungranted 403 DEVICE_FORBIDDEN), no supervisor bypass
// (grantUser carries chats:view_all).

func TestGrantParityDeviceManage(t *testing.T) {
	env := grantEnv(t)
	ctx := env.ctxA
	restricted := grantUser(env, "::"+inboxDevA)
	empty := grantUser(env)

	// Lists filter to the grant; empty grant sees both accounts;
	// nil actor sees nothing.
	devices, _, err := env.devices.ListDevices(ctx, restricted)
	require.NoError(t, err)
	require.Len(t, devices, 1)
	require.Equal(t, inboxDevA, devices[0].ID)
	devices, _, err = env.devices.ListDevices(ctx, empty)
	require.NoError(t, err)
	require.Len(t, devices, 2)
	devices, _, err = env.devices.ListDevices(ctx, nil)
	require.NoError(t, err)
	require.Empty(t, devices)

	accounts, err := env.devices.ListUnifiedAccounts(ctx, restricted)
	require.NoError(t, err)
	require.Len(t, accounts, 1)
	require.Equal(t, inboxDevA, accounts[0].ID)
	catalog, err := env.devices.ListAssignableAccounts(ctx, restricted)
	require.NoError(t, err)
	require.Len(t, catalog.Accounts, 1)
	require.Equal(t, inboxDevA, catalog.Accounts[0].ID)
	catalog, err = env.devices.ListAssignableAccounts(ctx, nil)
	require.NoError(t, err)
	require.Empty(t, catalog.Accounts)

	// Single-device manage on the ungranted account: 403 across
	// the family, nothing mutated.
	_, err = env.devices.Status(ctx, restricted, grantAcctB, "")
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	_, _, err = env.devices.SetAlias(ctx, restricted, grantAcctB, "Hacked", "")
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	_, err = env.devices.LoginQR(ctx, restricted, grantAcctB, "")
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	_, _, err = env.devices.QRImage(ctx, restricted, grantAcctB, "")
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	_, err = env.devices.LoginCode(ctx, restricted, grantAcctB, "", "1212121212")
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	require.ErrorIs(t, env.devices.Logout(ctx, restricted, grantAcctB, ""), service.ErrDeviceForbidden)
	require.ErrorIs(t, env.devices.Reconnect(ctx, restricted, grantAcctB, ""), service.ErrDeviceForbidden)
	require.ErrorIs(t, env.devices.DeleteDevice(ctx, restricted, grantAcctB, ""), service.ErrDeviceForbidden)
	devices, _, err = env.devices.ListDevices(ctx, empty)
	require.NoError(t, err)
	require.Len(t, devices, 2, "refused delete removed nothing")

	// Scoped grant naming another connection does not cover the
	// embedded device; the bare grant does.
	wrongConn := grantUser(env, "some-conn::"+inboxDevA)
	_, err = env.devices.Status(ctx, wrongConn, inboxDevA, "")
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	st, err := env.devices.Status(ctx, restricted, inboxDevA, "")
	require.NoError(t, err)
	require.True(t, st.IsLoggedIn)
	_, alias, err := env.devices.SetAlias(ctx, restricted, inboxDevA, "Line A renamed", "")
	require.NoError(t, err)
	require.Equal(t, "Line A renamed", alias)
	qr, err := env.devices.LoginQR(ctx, restricted, inboxDevA, "")
	require.NoError(t, err)
	require.Equal(t, inboxDevA, qr.DeviceID)
	_, err = env.devices.LoginCode(ctx, restricted, inboxDevA, "", "1111111111")
	require.NoError(t, err)
	require.NoError(t, env.devices.Reconnect(ctx, restricted, inboxDevA, ""))

	// Nil actor fails closed on manage; empty grant is
	// unrestricted.
	_, err = env.devices.Status(ctx, nil, inboxDevA, "")
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	_, err = env.devices.Status(ctx, empty, grantAcctB, "")
	require.NoError(t, err)

	// Cross-tenant stays 404, never 403 — even restricted.
	other := &store.SessionUser{
		User: env.userB, TenantID: &env.tenantB.ID,
		AllowedDevicePairs: []string{"::" + grantOtherID},
	}
	_, err = env.devices.Status(env.ctxB, other, grantAcctB, "")
	require.ErrorIs(t, err, store.ErrNotFound)
	require.ErrorIs(t, env.devices.DeleteDevice(env.ctxB, other, grantAcctB, ""), store.ErrNotFound)

	// Create: a restricted caller cannot mint a device outside
	// the grant; nil fails closed; empty grant creates.
	_, err = env.devices.CreateDevice(ctx, restricted, "new-line", "", "")
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	_, err = env.devices.CreateDevice(ctx, nil, "new-line", "", "")
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	created, err := env.devices.CreateDevice(ctx, empty, "new-line", "", "")
	require.NoError(t, err)
	require.Equal(t, "new-line", created.ID)
	// The restricted caller does not see the new device either.
	devices, _, err = env.devices.ListDevices(ctx, restricted)
	require.NoError(t, err)
	require.Len(t, devices, 1)
	// Logout last: it clears the fake's logged-in JID, after
	// which the slot alias is the only handle.
	require.NoError(t, env.devices.Logout(ctx, restricted, inboxDevA, ""))
}

func TestGrantParityAdoptRemote(t *testing.T) {
	mock := newMockGowaServer(t)
	st := openTestStore(t)
	ctx, tenant := testTenantCtx(t, st, 0)
	svc := testDeviceService(t, st, newFakeDeviceUsecase())
	connID := mustRemoteConnection(t, st, ctx, mock, "Remote")
	restricted := &store.SessionUser{AllowedDevicePairs: []string{"::some-other@s.whatsapp.net"}}

	// Discovery + adopt are closed to a restricted caller (a
	// stored grant cannot name an unadopted device — S7).
	unadopted, _, err := svc.ListUnadoptedDevices(ctx, restricted, "")
	require.NoError(t, err)
	require.Empty(t, unadopted)
	_, _, err = svc.AdoptDevice(ctx, restricted, connID, "remote-1", "")
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	_, _, err = svc.AdoptDevice(ctx, nil, connID, "remote-1", "")
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	_, err = st.GetDeviceTenant(context.Background(), adoptJID)
	require.ErrorIs(t, err, store.ErrNotFound, "refused adoption mapped nothing")

	// Cross-tenant connection stays 404 for a restricted caller.
	ctxB, _ := testTenantCtx(t, st, 0)
	_, _, err = svc.AdoptDevice(ctxB, restricted, connID, "remote-1", "")
	require.ErrorIs(t, err, store.ErrNotFound)
	_, _, err = svc.ListUnadoptedDevices(ctxB, restricted, connID)
	require.ErrorIs(t, err, store.ErrNotFound)

	// Unrestricted adopt, then bare/scoped-exact grants pass on
	// the remote device and scoped-wrong does not.
	_, _, err = svc.AdoptDevice(ctx, &store.SessionUser{}, connID, "remote-1", "")
	require.NoError(t, err)
	_ = tenant
	bare := &store.SessionUser{AllowedDevicePairs: []string{"::" + adoptJID}}
	_, err = svc.Status(ctx, bare, adoptJID, connID)
	require.NoError(t, err, "bare grant covers the device on any connection")
	exact := &store.SessionUser{AllowedDevicePairs: []string{connID + "::" + adoptJID}}
	_, err = svc.Status(ctx, exact, adoptJID, connID)
	require.NoError(t, err, "scoped exact grant passes")
	wrong := &store.SessionUser{AllowedDevicePairs: []string{"other-conn::" + adoptJID}}
	_, err = svc.Status(ctx, wrong, adoptJID, connID)
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	devices, _, err := svc.ListDevices(ctx, bare)
	require.NoError(t, err)
	require.Len(t, devices, 1)
	devices, _, err = svc.ListDevices(ctx, wrong)
	require.NoError(t, err)
	require.Empty(t, devices)
	// A grant naming the gateway id form passes too
	// (TenantOwnsDeviceGrant validates that form).
	byGateway := &store.SessionUser{AllowedDevicePairs: []string{"::remote-1"}}
	_, err = svc.Status(ctx, byGateway, adoptJID, connID)
	require.NoError(t, err)
	// Re-adopt/rename outside the grant is refused too.
	_, _, err = svc.AdoptDevice(ctx, restricted, connID, "remote-1", "Renamed")
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
}

func TestGrantParityNewslettersCallsStatuses(t *testing.T) {
	env := grantEnv(t)
	ctx := env.ctxA
	svc, _, calls, _ := newMiscService(env)
	restricted := grantUser(env, "::"+inboxDevA)
	empty := grantUser(env)

	// Newsletters + directory + calls on the ungranted account.
	_, err := svc.ListNewsletters(ctx, restricted, grantAcctB, "")
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	_, err = svc.NewsletterDirectory(ctx, restricted, grantAcctB, "", service.NewsletterDirectoryQuery{})
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	_, err = svc.ListCalls(ctx, restricted, grantAcctB, "", 10, 0, "")
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	require.ErrorIs(t, svc.RejectCall(ctx, restricted, grantAcctB, "", "3333333333@s.whatsapp.net", "CALL1"),
		service.ErrDeviceForbidden)
	require.Empty(t, calls.rejectCall, "refused reject never reached the gateway")

	// Granted + empty-grant pass; nil fails closed.
	list, err := svc.ListNewsletters(ctx, restricted, inboxDevA, "")
	require.NoError(t, err)
	require.Len(t, list, 1)
	_, err = svc.NewsletterDirectory(ctx, restricted, inboxDevA, "", service.NewsletterDirectoryQuery{})
	require.NoError(t, err)
	logs, err := svc.ListCalls(ctx, empty, grantAcctB, "", 10, 0, "")
	require.NoError(t, err)
	require.Len(t, logs.Data, 1)
	require.NoError(t, svc.RejectCall(ctx, restricted, inboxDevA, "", "3333333333@s.whatsapp.net", "CALL1"))
	_, err = svc.ListNewsletters(ctx, nil, inboxDevA, "")
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	require.ErrorIs(t, svc.RejectCall(ctx, nil, inboxDevA, "", "x@s.whatsapp.net", "C"),
		service.ErrDeviceForbidden)

	// Cross-tenant stays 404.
	other := &store.SessionUser{
		User: env.userB, TenantID: &env.tenantB.ID,
		AllowedDevicePairs: []string{"::" + grantOtherID},
	}
	_, err = svc.ListNewsletters(env.ctxB, other, grantAcctB, "")
	require.ErrorIs(t, err, store.ErrNotFound)
	_, err = svc.ListCalls(env.ctxB, other, grantAcctB, "", 10, 0, "")
	require.ErrorIs(t, err, store.ErrNotFound)
	require.ErrorIs(t, svc.RejectCall(env.ctxB, other, grantAcctB, "", "x@s.whatsapp.net", "C"),
		store.ErrNotFound)

	// Statuses: items/accounts filter to the grant, an explicitly
	// selected ungranted device is DEVICE_FORBIDDEN, nil fails
	// closed, bare grant + scoped selection passes.
	now := time.Now().UTC()
	for _, seed := range []struct{ dev, id, content string }{
		{inboxDevA, "gs1", "status A"},
		{grantAcctB, "gs2", "status B secret"},
	} {
		require.NoError(t, env.repo.StoreMessage(&domainChatStorage.Message{
			ID: seed.id, ChatJID: "status@broadcast", DeviceID: seed.dev,
			Sender: "5555555555@s.whatsapp.net", Content: seed.content,
			Timestamp: now, CreatedAt: now, UpdatedAt: now,
		}))
	}
	res, err := svc.ListStatuses(ctx, restricted, nil)
	require.NoError(t, err)
	require.Len(t, res.Data, 1)
	require.Equal(t, "status A", res.Data[0].Content)
	require.Len(t, res.Accounts, 1)
	require.Equal(t, inboxDevA, res.Accounts[0].ID)
	res, err = svc.ListStatuses(ctx, empty, nil)
	require.NoError(t, err)
	require.Len(t, res.Data, 2)
	require.Len(t, res.Accounts, 2)
	_, err = svc.ListStatuses(ctx, restricted, []string{grantAcctB})
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	_, err = svc.ListStatuses(ctx, nil, nil)
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	// Bare grant selected by scoped key (embedded conn "") passes.
	res, err = svc.ListStatuses(ctx, restricted, []string{"::" + inboxDevA})
	require.NoError(t, err)
	require.Len(t, res.Data, 1)
}

func TestGrantParityNotesMediaListsBusinessHours(t *testing.T) {
	env := grantEnv(t)
	ctx := env.ctxA
	restricted := grantUser(env, "::"+inboxDevA)
	empty := grantUser(env)

	life := service.NewLifecycleService(env.st, env.devices, newFakeChatUsecase(),
		func(ctx context.Context, _ string) (context.Context, error) { return ctx, nil }, nil)

	// Notes: every verb on the ungranted account is 403, never
	// the redacted page; nothing is written.
	_, err := life.ListNotes(ctx, restricted, grantAcctB, grantChatB1, "")
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	_, err = life.CreateNote(ctx, restricted, grantAcctB, grantChatB1, "", "secret note", false)
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	note, err := life.CreateNote(ctx, empty, grantAcctB, grantChatB1, "", "admin note", false)
	require.NoError(t, err)
	content := "edited"
	_, err = life.UpdateNote(ctx, restricted, grantAcctB, grantChatB1, "", note.ID, &content, nil)
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	require.ErrorIs(t, life.DeleteNote(ctx, restricted, grantAcctB, grantChatB1, "", note.ID),
		service.ErrDeviceForbidden)
	_, err = life.ListNoteHistory(ctx, restricted, grantAcctB, grantChatB1, "", note.ID)
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	notes, err := life.ListNotes(ctx, empty, grantAcctB, grantChatB1, "")
	require.NoError(t, err)
	require.Len(t, notes.Notes, 1)
	require.Equal(t, "admin note", notes.Notes[0].Content, "refused edit/delete changed nothing")

	// Granted + nil + cross-tenant.
	_, err = life.CreateNote(ctx, restricted, inboxDevA, inboxChatA1, "", "my note", false)
	require.NoError(t, err)
	_, err = life.ListNotes(ctx, nil, inboxDevA, inboxChatA1, "")
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	other := &store.SessionUser{
		User: env.userB, TenantID: &env.tenantB.ID,
		Permissions:        []string{"chats:read", "chats:view_all"},
		AllowedDevicePairs: []string{"::" + grantOtherID},
	}
	_, err = life.ListNotes(env.ctxB, other, grantAcctB, grantChatB1, "")
	require.ErrorIs(t, err, store.ErrNotFound)

	// Media: download/file/thumbnail on the ungranted account.
	// Seed an image message on acct B so only the grant can refuse.
	now := time.Now().UTC()
	require.NoError(t, env.repo.StoreMessage(&domainChatStorage.Message{
		ID: "gbimg", ChatJID: grantChatB1, DeviceID: grantAcctB, Sender: grantChatB1,
		Content: "photo", MediaType: "image", Filename: "p.jpg",
		Timestamp: now, CreatedAt: now, UpdatedAt: now,
	}))
	_, err = env.svc.DownloadMedia(ctx, restricted, grantAcctB, grantChatB1, "gbimg", "")
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	_, _, _, err = env.svc.MediaFile(ctx, restricted, grantAcctB, grantChatB1, "gbimg", "")
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	_, err = env.svc.MediaThumbnail(ctx, restricted, grantAcctB, grantChatB1, "gbimg", "")
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	dl, err := env.svc.DownloadMedia(ctx, restricted, inboxDevA, inboxChatA1, "m3", "")
	require.NoError(t, err)
	require.NotEmpty(t, dl.ProxyURL)
	_, err = env.svc.DownloadMedia(ctx, nil, inboxDevA, inboxChatA1, "m3", "")
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	_, err = env.svc.DownloadMedia(env.ctxB, other, grantAcctB, grantChatB1, "gbimg", "")
	require.ErrorIs(t, err, store.ErrNotFound)

	// Avatar keeps the D27 never-an-error contract: ungranted
	// and nil answer found=false (204), granted serves bytes.
	_, _, found, err := env.svc.Avatar(ctx, restricted, grantAcctB, grantChatB1, "", false)
	require.NoError(t, err)
	require.False(t, found)
	_, _, found, err = env.svc.Avatar(ctx, nil, inboxDevA, inboxChatA1, "", false)
	require.NoError(t, err)
	require.False(t, found)
	_, data, found, err := env.svc.Avatar(ctx, restricted, inboxDevA, inboxChatA1, "", false)
	require.NoError(t, err)
	require.True(t, found)
	require.NotEmpty(t, data)

	// Lists: membership on the ungranted account is 403 and
	// chat_count counts granted memberships only.
	created, err := env.svc.CreateChatList(ctx, env.userA.ID, "Grant list")
	require.NoError(t, err)
	_, err = env.svc.SetChatListMembership(ctx, restricted, grantAcctB, grantChatB1, "", []int64{created.ID})
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	_, err = env.svc.SetChatListMembership(ctx, nil, inboxDevA, inboxChatA1, "", []int64{created.ID})
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	_, err = env.svc.SetChatListMembership(env.ctxB, other, grantAcctB, grantChatB1, "", []int64{created.ID})
	require.ErrorIs(t, err, store.ErrNotFound)
	// Memberships on both accounts (added unrestricted), then the
	// restricted count sees only the granted one.
	_, err = env.svc.SetChatListMembership(ctx, empty, inboxDevA, inboxChatA1, "", []int64{created.ID})
	require.NoError(t, err)
	_, err = env.svc.SetChatListMembership(ctx, empty, grantAcctB, grantChatB1, "", []int64{created.ID})
	require.NoError(t, err)
	lists, err := env.svc.ListChatLists(ctx, restricted)
	require.NoError(t, err)
	require.Len(t, lists, 1)
	require.Equal(t, 1, lists[0].ChatCount, "ungranted membership not counted")
	lists, err = env.svc.ListChatLists(ctx, empty)
	require.NoError(t, err)
	require.Equal(t, 2, lists[0].ChatCount)
	_, err = env.svc.ListChatLists(ctx, nil)
	require.ErrorIs(t, err, service.ErrDeviceForbidden)

	// Business hours: get/update on the ungranted account.
	bh := service.NewBusinessHoursService(env.st, env.devices, &fakeAwaySender{}, nil)
	_, err = bh.GetSettings(ctx, restricted, grantAcctB, "")
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	_, err = bh.UpdateSettings(ctx, restricted, grantAcctB, "", bhInput())
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	saved, err := bh.UpdateSettings(ctx, restricted, inboxDevA, "", bhInput())
	require.NoError(t, err)
	require.True(t, saved.Enabled)
	got, err := bh.GetSettings(ctx, empty, grantAcctB, "")
	require.NoError(t, err)
	require.False(t, got.Enabled, "refused update saved nothing on acct B")
	_, err = bh.GetSettings(ctx, nil, inboxDevA, "")
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	_, err = bh.GetSettings(env.ctxB, other, grantAcctB, "")
	require.ErrorIs(t, err, store.ErrNotFound)
	_, err = bh.UpdateSettings(env.ctxB, other, grantAcctB, "", bhInput())
	require.ErrorIs(t, err, store.ErrNotFound)
}
