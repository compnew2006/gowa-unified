package service_test

import (
	"context"
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/stretchr/testify/require"
)

// Inbound opt-out keyword: a short 1:1 stop message records a
// blast opt-out for the sender's tenant; long texts, group
// messages, and from-me messages never do (false-positive guard).

func TestIngestInboundOptOutKeyword(t *testing.T) {
	env := newIngestEnv(t)
	ctx := context.Background()
	sender := "966500000001@s.whatsapp.net"

	ingest := func(id, chatJID, content string, fromMe bool) {
		t.Helper()
		msg := inboundMsg(inboxDevA, chatJID, id, content, fromMe)
		msg.SenderJID = chatJID
		require.NoError(t, env.ingest.Ingest(ctx, service.IngestEvent{
			DeviceID: inboxDevA, Code: "MESSAGE_RECEIVED", ChatJID: chatJID, Message: msg,
		}))
	}
	optedOut := func(phone string) bool {
		t.Helper()
		ok, err := env.st.IsBlastOptedOut(ctx, env.tenantA.ID, phone)
		require.NoError(t, err)
		return ok
	}

	// Long text containing a keyword: conversation, not opt-out.
	ingest("o1", sender, "please stop sending me offers every day", false)
	require.False(t, optedOut("966500000001"))
	// Keyword not at the start: no match.
	ingest("o2", sender, "please stop", false)
	require.False(t, optedOut("966500000001"))
	// From-me stop: never.
	ingest("o3", sender, "stop", true)
	require.False(t, optedOut("966500000001"))
	// Group stop: no trustworthy 1:1 phone, never.
	ingest("o4", "120363000000000000@g.us", "إيقاف", false)
	require.False(t, optedOut("966500000001"))

	// Exact Arabic keyword: opt-out recorded with source/keyword.
	ingest("o5", sender, "إيقاف", false)
	require.True(t, optedOut("966500000001"))
	row, err := env.st.GetBlastOptOut(ctx, env.tenantA.ID, "966500000001")
	require.NoError(t, err)
	require.Equal(t, "inbound_keyword", row.Source)
	require.Equal(t, "إيقاف", row.Keyword)

	// Short English form with trailing words + punctuation.
	other := "966500000002@s.whatsapp.net"
	ingest("o6", other, "Stop please.", false)
	require.True(t, optedOut("966500000002"))

	// Tenant B has no opt-outs from tenant A's device traffic.
	ok, err := env.st.IsBlastOptedOut(ctx, env.tenantB.ID, "966500000001")
	require.NoError(t, err)
	require.False(t, ok)
}
