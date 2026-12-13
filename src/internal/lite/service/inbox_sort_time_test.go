package service_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	domainChatStorage "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/chatstorage"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/stretchr/testify/require"
)

// Chats-list audit P1-5 (2026-12-13): ListChats sorted the merged
// embedded+remote list by comparing last_message_time STRINGS.
// Embedded rows render RFC3339 UTC ("…T08:00:00Z") while a remote
// gateway renders RFC3339 in its own local offset
// ("…T10:00:00+03:00" = 07:00Z), so the older remote chat sorted
// above the newer embedded one — the "10 June above 12 June" pair.
// The sort now compares parsed instants; equal instants keep the
// deterministic (connection, device, JID) tie-break, and an
// unparseable/empty time sorts last instead of wherever its string
// happened to land.
func TestListChatsSortsByParsedTimeNotString(t *testing.T) {
	env := newInboxEnv(t)
	ctx := context.Background()

	// Embedded DM at 2026-12-12T08:00:00Z.
	const embeddedDM = "99900000011@s.whatsapp.net"
	ts := time.Date(2026, 12, 12, 8, 0, 0, 0, time.UTC)
	require.NoError(t, env.repo.StoreChat(&domainChatStorage.Chat{
		DeviceID: inboxDevA, JID: embeddedDM, Name: "Embedded 08Z",
		LastMessageTime: ts, CreatedAt: ts, UpdatedAt: ts,
	}))

	// Remote DMs, deliberately returned newest-string first:
	//   naive 09:30 (no offset)        -> 09:30Z, newest of the set
	//   11:00+03:00                    -> 08:00Z, exactly the embedded instant
	//   10:00+03:00                    -> 07:00Z, string-newer than
	//                                     "08:00Z" but actually older
	//   garbage                        -> unparseable, sorts last
	const (
		remoteNaive   = "88800000013@s.whatsapp.net"
		remoteEqual   = "88800000012@s.whatsapp.net"
		remoteOlder   = "88800000011@s.whatsapp.net"
		remoteGarbage = "88800000014@s.whatsapp.net"
		remoteDev     = "966500000002@s.whatsapp.net"
	)
	rows := []struct{ jid, name, ts string }{
		{remoteOlder, "Remote 10+03", "2026-12-12T10:00:00+03:00"},
		{remoteEqual, "Remote 11+03", "2026-12-12T11:00:00+03:00"},
		{remoteNaive, "Remote naive", "2026-12-12 09:30:00"},
		{remoteGarbage, "Remote garbage", "not-a-time"},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/devices", func(w http.ResponseWriter, r *http.Request) {
		writeGowaEnvelope(w, gowaDevicesPage([]map[string]any{
			{"id": "remote-2", "phone_number": "966500000002", "state": "logged_in",
				"jid": remoteDev, "created_at": "2026-12-11T00:00:00Z"},
		}))
	})
	mux.HandleFunc("/app/info", func(w http.ResponseWriter, r *http.Request) {
		writeGowaEnvelope(w, map[string]any{"version": "1.0.0", "os": "linux", "base_path": ""})
	})
	mux.HandleFunc("/chats", func(w http.ResponseWriter, r *http.Request) {
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
		if limit <= 0 {
			limit = 100
		}
		page := []map[string]any{}
		for i := offset; i < len(rows) && i < offset+limit; i++ {
			page = append(page, map[string]any{
				"jid": rows[i].jid, "name": rows[i].name,
				"last_message_time": rows[i].ts, "archived": false,
			})
		}
		writeGowaEnvelope(w, map[string]any{
			"data":       page,
			"pagination": map[string]any{"limit": limit, "offset": offset, "total": len(rows)},
		})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	_, err := env.gateways.CreateConnection(env.ctxA, service.GatewayConnectionInput{
		Name: "Remote", URL: srv.URL, Enabled: true,
	})
	require.NoError(t, err)
	require.NoError(t, env.st.MapDevice(ctx, remoteDev, env.tenantA.ID, "Remote 2"))

	res, err := env.svc.ListChats(env.ctxA, env.sessionA(), service.ChatListQuery{Limit: 100})
	require.NoError(t, err)
	// Universe: Alice + Bob (seeded, ~now) + the 5 above.
	require.Equal(t, 7, res.Total)
	var got []string
	for _, c := range res.Data {
		switch c.JID {
		case embeddedDM, remoteNaive, remoteEqual, remoteOlder, remoteGarbage:
			got = append(got, c.JID)
		}
	}
	// Parsed order: naive 09:30Z > embedded 08:00Z = remote 08:00Z
	// (tie-break: embedded connection first) > remote 07:00Z >
	// garbage last (also last overall, after the seeded chats).
	require.Equal(t,
		[]string{remoteNaive, embeddedDM, remoteEqual, remoteOlder, remoteGarbage},
		got)
	require.Equal(t, remoteGarbage, res.Data[len(res.Data)-1].JID)

	// Size-1 pagination walks the same deterministic order exactly
	// once — the equal-instant pair must not repeat or skip.
	var walked []string
	for offset := 0; ; offset++ {
		page, err := env.svc.ListChats(env.ctxA, env.sessionA(),
			service.ChatListQuery{Limit: 1, Offset: offset})
		require.NoError(t, err)
		if len(page.Data) == 0 {
			break
		}
		walked = append(walked, page.Data[0].JID)
		require.Less(t, offset, 10, "pagination must terminate")
	}
	var full []string
	for _, c := range res.Data {
		full = append(full, c.JID)
	}
	require.Equal(t, full, walked)

	// Cross-tenant: tenant B still sees only its own chat — the
	// parsed-time sort never pulls tenant A's rows into B's list.
	resB, err := env.svc.ListChats(env.ctxB, env.sessionB(), service.ChatListQuery{Limit: 100})
	require.NoError(t, err)
	require.Equal(t, 1, resB.Total)
	require.Equal(t, inboxChatB1, resB.Data[0].JID)
}
