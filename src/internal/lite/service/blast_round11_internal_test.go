package service

import (
	"context"
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// Round 11 (Instinct on #273): updating an EXISTING cached row
// so its phone<->LID addressing pair is removed or replaced is
// an identity-link change and must register under the snapshot
// guard — the incoming row carries no pair (removal) or a
// different pair (replacement), so incoming-row registration
// alone missed it and a suppression decision could accept a
// torn snapshot across the commit.
func TestBlastRound11AddressingRemovalReplacementRegisterSnapshot(t *testing.T) {
	ctx := context.Background()
	st, tenantID, _ := round6Store(t)
	phone, lid, other := "966500000001", "123456789", "966500000002"
	deviceID := "1111111111@s.whatsapp.net"
	gen := func() uint64 {
		g, inFlight := blastStopSnapshotState()
		require.Zero(t, inFlight, "no write left in flight")
		return g
	}
	upsert := func(id, chat, sender string) {
		_, err := st.UpsertCachedMessages(ctx, tenantID, []store.CachedMessage{{
			DeviceID: deviceID, ChatJID: chat, ID: id, SenderJID: sender, Content: "hi",
		}}, store.UpsertCachedOptions{})
		require.NoError(t, err)
	}

	// Pair learned.
	upsert("pair-r11", lid+"@lid", phone+"@s.whatsapp.net")

	// Content-only update, same addressing: no churn.
	before := gen()
	upsert("pair-r11", lid+"@lid", phone+"@s.whatsapp.net")
	require.Equal(t, before, gen(), "unchanged addressing does not churn the snapshot")

	// Removal: sender replaced by the LID itself — the incoming
	// row carries NO pair, but the stored pair disappears.
	upsert("pair-r11", lid+"@lid", lid+"@lid")
	require.Greater(t, gen(), before,
		"addressing-pair removal on update registers under the snapshot guard")

	// Re-add, then replacement with a different phone.
	upsert("pair-r11", lid+"@lid", phone+"@s.whatsapp.net")
	before = gen()
	upsert("pair-r11", lid+"@lid", other+"@s.whatsapp.net")
	require.Greater(t, gen(), before,
		"addressing-pair replacement on update registers under the snapshot guard")
}
