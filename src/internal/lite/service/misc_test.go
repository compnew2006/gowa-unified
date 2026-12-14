package service_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	domainCall "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/call"
	domainChatStorage "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/chatstorage"
	domainNewsletter "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/newsletter"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/domains/pagination"
	domainUser "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/user"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	pkgError "github.com/aldinokemal/go-whatsapp-web-multidevice/pkg/error"
	"github.com/stretchr/testify/require"
)

// Misc (S8): statuses / newsletters list+directory / call reject /
// calls list, embedded (fake usecases + chat repo) and remote (stub
// gateway). Cross-tenant device → 404; nil capability →
// ErrUnavailable (501), never a misleading 403.

type fakeNewsletterUsecase struct {
	lastDir domainNewsletter.DirectoryRequest
}

func (f *fakeNewsletterUsecase) Directory(_ context.Context, req domainNewsletter.DirectoryRequest) (domainNewsletter.DirectoryResponse, error) {
	f.lastDir = req
	m := domainNewsletter.Metadata{ID: "120363000000000001@newsletter"}
	m.ThreadMeta.Name.Text = "Dir Channel"
	return domainNewsletter.DirectoryResponse{
		Data: []domainNewsletter.Metadata{m}, NextCursor: "cur-2", HasMore: true,
	}, nil
}

type fakeCallUsecase struct {
	rejectCaller, rejectCall string
}

func (f *fakeCallUsecase) RejectCall(_ context.Context, callerJID, callID string) error {
	f.rejectCaller, f.rejectCall = callerJID, callID
	return nil
}

func (f *fakeCallUsecase) ListCallLogs(_ context.Context, req domainCall.ListCallLogsRequest) (domainCall.ListCallLogsResponse, error) {
	return domainCall.ListCallLogsResponse{
		Data: []domainCall.CallLogInfo{{
			ID: "call-1", ChatJID: "3333333333@s.whatsapp.net",
			SenderJID: "3333333333@s.whatsapp.net", Timestamp: "2026-12-13T00:00:00Z",
			CallMetadata: domainCall.CallMetadata{CallID: "CALL1", AutoRejected: true},
		}},
		Pagination: pagination.Metadata{Limit: req.Limit, Offset: req.Offset, Total: 1},
	}, nil
}

type fakeNewsletterLister struct{}

func (fakeNewsletterLister) MyPrivacySetting(_ context.Context) (domainUser.MyPrivacySettingResponse, error) {
	return domainUser.MyPrivacySettingResponse{
		GroupAdd: "contacts", LastSeen: "contacts", Status: "all",
		Profile: "contacts", ReadReceipts: "all",
	}, nil
}

func (fakeNewsletterLister) MyListNewsletter(_ context.Context, _ pagination.Request) (domainUser.MyListNewsletterResponse, error) {
	m := domainNewsletter.Metadata{ID: "120363000000000002@newsletter"}
	m.ThreadMeta.Name.Text = "Followed"
	return domainUser.MyListNewsletterResponse{
		Data: []domainNewsletter.Metadata{m},
	}, nil
}

func newMiscService(env *inboxEnv) (*service.MiscService, *fakeNewsletterUsecase, *fakeCallUsecase) {
	nl := &fakeNewsletterUsecase{}
	calls := &fakeCallUsecase{}
	svc := service.NewMiscService(env.st, env.devices, nl, calls,
		fakeNewsletterLister{}, env.repo, groupTestDeviceCtx)
	return svc, nl, calls
}

func TestMiscEmbeddedNewslettersAndCalls(t *testing.T) {
	env := newInboxEnv(t)
	svc, nl, calls := newMiscService(env)
	ctx := env.ctxA

	list, err := svc.ListNewsletters(ctx, inboxDevA, "")
	require.NoError(t, err)
	require.Len(t, list, 1)
	require.Equal(t, "Followed", list[0].ThreadMeta.Name.Text)

	dir, err := svc.NewsletterDirectory(ctx, inboxDevA, "", service.NewsletterDirectoryQuery{
		View: "TRENDING", CountryCodes: "EG,SA", Limit: 500,
	})
	require.NoError(t, err)
	require.Len(t, dir.Data, 1)
	require.NotNil(t, dir.PageInfo)
	require.True(t, dir.PageInfo.HasNextPage)
	require.Equal(t, "cur-2", dir.PageInfo.EndCursor)
	require.Equal(t, []string{"EG", "SA"}, nl.lastDir.CountryCodes)
	require.Equal(t, 50, nl.lastDir.Limit) // clamped

	require.NoError(t, svc.RejectCall(ctx, inboxDevA, "", "3333333333@s.whatsapp.net", "CALL1"))
	require.Equal(t, "3333333333@s.whatsapp.net", calls.rejectCaller)
	require.Equal(t, "CALL1", calls.rejectCall)

	// Missing ids → validation, gateway/usecase untouched.
	err = svc.RejectCall(ctx, inboxDevA, "", "", "")
	var valErr *service.ValidationError
	require.ErrorAs(t, err, &valErr)

	logs, err := svc.ListCalls(ctx, inboxDevA, "", 10, 0, "")
	require.NoError(t, err)
	require.Len(t, logs.Data, 1)
	require.Equal(t, "CALL1", logs.Data[0].CallMetadata.CallID)
	require.Equal(t, 1, logs.Pagination.Total)

	// Account privacy (embedded, connection_id omitted and explicit "").
	for _, connID := range []string{"", ""} {
		priv, err := svc.AccountPrivacy(ctx, &store.SessionUser{User: env.userA}, inboxDevA, connID)
		require.NoError(t, err)
		require.Equal(t, "contacts", priv.GroupAdd)
		require.Equal(t, "contacts", priv.LastSeen)
		require.Equal(t, "all", priv.Status)
		require.Equal(t, "contacts", priv.Profile)
		require.Equal(t, "all", priv.ReadReceipts)
	}

	// Cross-tenant device → 404 on every misc route.
	_, err = svc.AccountPrivacy(env.ctxB, &store.SessionUser{User: env.userB}, inboxDevA, "")
	require.ErrorIs(t, err, store.ErrNotFound)
	_, err = svc.ListNewsletters(env.ctxB, inboxDevA, "")
	require.ErrorIs(t, err, store.ErrNotFound)
	_, err = svc.ListCalls(env.ctxB, inboxDevA, "", 10, 0, "")
	require.ErrorIs(t, err, store.ErrNotFound)
	require.ErrorIs(t, svc.RejectCall(env.ctxB, inboxDevA, "", "x@s.whatsapp.net", "C"), store.ErrNotFound)
}

// privacyLister is a configurable embedded user usecase for the
// device-not-ready privacy states.
type privacyLister struct {
	err      error
	panicErr error
}

func (l privacyLister) MyPrivacySetting(_ context.Context) (domainUser.MyPrivacySettingResponse, error) {
	if l.panicErr != nil {
		panic(l.panicErr)
	}
	return domainUser.MyPrivacySettingResponse{}, l.err
}

func (privacyLister) MyListNewsletter(_ context.Context, _ pagination.Request) (domainUser.MyListNewsletterResponse, error) {
	return domainUser.MyListNewsletterResponse{}, nil
}

// Unlinked/uninitialized embedded slot → ErrDeviceNotReady (409
// DEVICE_NOT_READY at the handler), never a 500: GOWA returns
// ErrWaCLI when the slot has no client and panics
// ErrNotConnected/ErrNotLoggedIn (utils.MustLogin) when it has one
// that is not logged in. A genuine failure passes through.
func TestMiscAccountPrivacyDeviceNotReady(t *testing.T) {
	env := newInboxEnv(t)
	mk := func(lister service.LiteUserUsecase) *service.MiscService {
		return service.NewMiscService(env.st, env.devices, nil, nil, lister, nil, groupTestDeviceCtx)
	}

	for _, lister := range []privacyLister{
		{err: pkgError.ErrWaCLI},
		{panicErr: pkgError.ErrNotConnected},
		{panicErr: pkgError.ErrNotLoggedIn},
	} {
		_, err := mk(lister).AccountPrivacy(env.ctxA, &store.SessionUser{User: env.userA}, inboxDevA, "")
		require.ErrorIs(t, err, service.ErrDeviceNotReady)
	}

	// Genuine internal failure: unchanged (handler 500 generic).
	boom := errors.New("privacy boom")
	_, err := mk(privacyLister{err: boom}).AccountPrivacy(env.ctxA, &store.SessionUser{User: env.userA}, inboxDevA, "")
	require.ErrorIs(t, err, boom)
	require.NotErrorIs(t, err, service.ErrDeviceNotReady)

	// Cross-tenant stays 404 even when the device is not ready.
	_, err = mk(privacyLister{err: pkgError.ErrWaCLI}).AccountPrivacy(env.ctxB, &store.SessionUser{User: env.userB}, inboxDevA, "")
	require.ErrorIs(t, err, store.ErrNotFound)
}

func TestMiscUnavailableWhenNotWired(t *testing.T) {
	env := newInboxEnv(t)
	svc := service.NewMiscService(env.st, env.devices, nil, nil, nil, nil, groupTestDeviceCtx)
	ctx := env.ctxA
	_, err := svc.ListNewsletters(ctx, inboxDevA, "")
	require.ErrorIs(t, err, service.ErrUnavailable)
	_, err = svc.NewsletterDirectory(ctx, inboxDevA, "", service.NewsletterDirectoryQuery{})
	require.ErrorIs(t, err, service.ErrUnavailable)
	require.ErrorIs(t, svc.RejectCall(ctx, inboxDevA, "", "x@s.whatsapp.net", "C"), service.ErrUnavailable)
	_, err = svc.ListCalls(ctx, inboxDevA, "", 10, 0, "")
	require.ErrorIs(t, err, service.ErrUnavailable)
	_, err = svc.AccountPrivacy(ctx, &store.SessionUser{User: env.userA}, inboxDevA, "")
	require.ErrorIs(t, err, service.ErrUnavailable)
}

func TestMiscStatusesEmbedded(t *testing.T) {
	env := newInboxEnv(t)
	svc, _, _ := newMiscService(env)
	now := time.Now().UTC()
	seed := func(id, sender, content, mediaType string, ts time.Time) {
		require.NoError(t, env.repo.StoreMessage(&domainChatStorage.Message{
			ID: id, ChatJID: "status@broadcast", DeviceID: inboxDevA,
			Sender: sender, Content: content, MediaType: mediaType,
			Timestamp: ts, CreatedAt: ts, UpdatedAt: ts,
		}))
	}
	seed("s1", "5555555555@s.whatsapp.net", "older status", "", now.Add(-2*time.Hour))
	seed("s2", "6666666666@s.whatsapp.net", "newer status", "image", now.Add(-time.Hour))
	seed("s3", "5555555555@s.whatsapp.net", "revoked status", "revoked", now)

	res, err := svc.ListStatuses(env.ctxA, env.sessionA(), nil)
	require.NoError(t, err)
	require.Len(t, res.Data, 2)            // revoked dropped
	require.Equal(t, "s2", res.Data[0].ID) // newest first
	require.Equal(t, "6666666666", res.Data[0].SenderDisplayName)
	require.Equal(t, inboxDevA, res.Data[0].DeviceID)
	require.Equal(t, "status@broadcast", res.Data[0].ChatJID)
	require.Len(t, res.Accounts, 1)
	require.Equal(t, 2, res.Accounts[0].StatusCount)
	require.Empty(t, res.DeviceErrors)

	// Tenant B sees none of A's statuses/accounts.
	resB, err := svc.ListStatuses(env.ctxB, env.sessionB(), nil)
	require.NoError(t, err)
	require.Empty(t, resB.Data)
	for _, a := range resB.Accounts {
		require.NotEqual(t, inboxDevA, a.ID)
	}
}

func TestMiscRemote(t *testing.T) {
	env := newInboxEnv(t)
	svc, _, _ := newMiscService(env)
	ctx := env.ctxA

	var rejectBody map[string]any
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
	mux.HandleFunc("/user/my/newsletters", func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "remote-1", r.Header.Get("X-Device-Id"))
		writeGowaEnvelope(w, map[string]any{
			"data": []map[string]any{{"id": "120363000000000003@newsletter"}},
		})
	})
	privacyNotReady := false
	mux.HandleFunc("/user/my/privacy", func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "remote-1", r.Header.Get("X-Device-Id"))
		if privacyNotReady {
			// A remote GOWA answers an unlinked slot with its own
			// 409 DEVICE_NOT_READY (English message).
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "DEVICE_NOT_READY", "message": "WhatsApp is not logged in",
			})
			return
		}
		writeGowaEnvelope(w, map[string]any{
			"group_add": "all", "last_seen": "none", "status": "contacts",
			"profile": "all", "read_receipts": "none",
		})
	})
	mux.HandleFunc("/newsletter/directory", func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "remote-1", r.Header.Get("X-Device-Id"))
		require.Equal(t, "books", r.URL.Query().Get("search_text"))
		writeGowaEnvelope(w, map[string]any{
			"data":        []map[string]any{{"id": "120363000000000004@newsletter"}},
			"next_cursor": "cur-r", "has_more": true,
		})
	})
	mux.HandleFunc("/call/reject", func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "remote-1", r.Header.Get("X-Device-Id"))
		require.NoError(t, json.NewDecoder(r.Body).Decode(&rejectBody))
		writeGowaEnvelope(w, map[string]any{"status": "ok"})
	})
	mux.HandleFunc("/call/logs", func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "remote-1", r.Header.Get("X-Device-Id"))
		writeGowaEnvelope(w, map[string]any{
			"data": []map[string]any{{
				"id": "call-r", "chat_jid": "3333333333@s.whatsapp.net",
				"sender_jid": "3333333333@s.whatsapp.net",
				"timestamp":  "2026-12-13T00:00:00Z", "is_from_me": false,
				"call_metadata": map[string]any{"call_id": "CALLR"},
			}},
			"pagination": map[string]any{"limit": 10, "offset": 0, "total": 1},
		})
	})
	mux.HandleFunc("/chat/status@broadcast/messages", func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "remote-1", r.Header.Get("X-Device-Id"))
		writeGowaEnvelope(w, map[string]any{
			"data": []map[string]any{{
				"id": "rs1", "chat_jid": "status@broadcast",
				"sender_jid": "7777777777@s.whatsapp.net", "sender_display_name": "Remote Sender",
				"content": "remote status", "timestamp": "2026-12-13T01:00:00Z",
				"is_from_me": false, "media_type": "", "filename": "", "url": "", "file_length": 0,
			}},
			"pagination": map[string]any{"limit": 50, "offset": 0, "total": 1},
		})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	conn, err := env.gateways.CreateConnection(ctx, service.GatewayConnectionInput{
		Name: "Remote", URL: srv.URL, Enabled: true,
	})
	require.NoError(t, err)
	require.NoError(t, env.st.MapDevice(ctx, "966500000001@s.whatsapp.net", env.tenantA.ID, "Remote 1"))
	dev := "966500000001@s.whatsapp.net"

	priv, err := svc.AccountPrivacy(ctx, &store.SessionUser{User: env.userA}, dev, conn.ID)
	require.NoError(t, err)
	require.Equal(t, "all", priv.GroupAdd)
	require.Equal(t, "none", priv.LastSeen)
	require.Equal(t, "contacts", priv.Status)
	require.Equal(t, "all", priv.Profile)
	require.Equal(t, "none", priv.ReadReceipts)

	// Cross-tenant remote device → 404, gateway never answers for B.
	_, err = svc.AccountPrivacy(env.ctxB, &store.SessionUser{User: env.userB}, dev, conn.ID)
	require.ErrorIs(t, err, store.ErrNotFound)

	// Remote unlinked slot: gateway 409 DEVICE_NOT_READY maps to
	// ErrDeviceNotReady (localized at the handler, no raw English).
	privacyNotReady = true
	_, err = svc.AccountPrivacy(ctx, &store.SessionUser{User: env.userA}, dev, conn.ID)
	require.ErrorIs(t, err, service.ErrDeviceNotReady)
	privacyNotReady = false

	list, err := svc.ListNewsletters(ctx, dev, conn.ID)
	require.NoError(t, err)
	require.Len(t, list, 1)
	require.Equal(t, "120363000000000003@newsletter", list[0].ID)

	dir, err := svc.NewsletterDirectory(ctx, dev, conn.ID,
		service.NewsletterDirectoryQuery{SearchText: "books"})
	require.NoError(t, err)
	require.Len(t, dir.Data, 1)
	require.Equal(t, "cur-r", dir.PageInfo.EndCursor)

	require.NoError(t, svc.RejectCall(ctx, dev, conn.ID, "3333333333@s.whatsapp.net", "CALLR"))
	require.Equal(t, "CALLR", rejectBody["call_id"])

	logs, err := svc.ListCalls(ctx, dev, conn.ID, 10, 0, "")
	require.NoError(t, err)
	require.Len(t, logs.Data, 1)
	require.Equal(t, "CALLR", logs.Data[0].CallMetadata.CallID)

	res, err := svc.ListStatuses(ctx, env.sessionA(), []string{conn.ID + "::" + dev})
	require.NoError(t, err)
	require.Len(t, res.Data, 1)
	require.Equal(t, "Remote Sender", res.Data[0].SenderDisplayName)
	require.Equal(t, conn.ID, res.Data[0].ConnectionID)
	require.Len(t, res.Accounts, 1)
	require.Equal(t, 1, res.Accounts[0].StatusCount)
}
