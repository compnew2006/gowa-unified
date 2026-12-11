package store_test

import (
	"context"
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// PR12: migration 010 creates the 7 lifecycle tables, all tenant_id
// NOT NULL with ON DELETE CASCADE. The store methods below exercise
// one row each, proving the tables (and their FK/indexes) apply.
func TestMigration010CreatesLifecycleTables(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()

	version, err := st.SchemaVersion(ctx)
	require.NoError(t, err)
	require.Equal(t, 11, version)

	// The tenant + a real user are needed for the tenant_id and
	// created_by_id / rated_user_id FKs.
	_, admin, err := st.CreateTenantWithAdmin(ctx,
		&store.Tenant{ID: "tnt_life", Name: "Life"},
		&store.User{Username: "life-admin", DisplayName: "Life Admin", Role: "admin", IsActive: true})
	require.NoError(t, err)
	tenantID := "tnt_life"
	uid := admin.ID

	// Assignment + event round-trip.
	saved, event, err := st.SaveAssignmentEvent(ctx, tenantID,
		&store.ChatAssignment{
			ConnectionID: "", DeviceID: "111@s.whatsapp.net",
			ChatJID: "222@s.whatsapp.net", Status: "open",
			CachedTitle: "Alice",
		},
		&store.LifecycleEvent{EventType: "claimed", ActorName: "A"},
	)
	require.NoError(t, err)
	require.NotNil(t, saved)
	require.NotNil(t, event)
	require.Positive(t, event.ID)

	// Note round-trip.
	note, err := st.CreateConversationNote(ctx, tenantID, &store.ConversationNote{
		ConnectionID: "", DeviceID: "111@s.whatsapp.net",
		ChatJID: "222@s.whatsapp.net", CreatedByID: uid, CreatedByName: "Admin",
		Content: "hello",
	})
	require.NoError(t, err)
	require.Positive(t, note.ID)

	// Device state + tombstone round-trip.
	_, err = st.SetChatArchiveOverride(ctx, tenantID, "", "111@s.whatsapp.net",
		"222@s.whatsapp.net", true, 1_700_000_000_000)
	require.NoError(t, err)
	_, err = st.DeleteChatData(ctx, tenantID, "", "111@s.whatsapp.net",
		"222@s.whatsapp.net", intPtr(uid), "Admin", 1_700_000_000_000)
	require.NoError(t, err)
	deleted, err := st.GetDeletedChat(ctx, tenantID, "", "111@s.whatsapp.net", "222@s.whatsapp.net")
	require.NoError(t, err)
	require.NotNil(t, deleted)

	// Close-rating queue round-trip.
	require.NoError(t, st.QueueCloseRating(ctx, tenantID, &store.CloseRating{
		ClosedEventID: event.ID, ConnectionID: "", DeviceID: "111@s.whatsapp.net",
		ChatJID: "222@s.whatsapp.net", RatedUserID: intPtr(uid),
		ClosedByUserID: intPtr(uid), Status: "queued",
		ExpiresAtMs: 1_700_000_000_000 + 48*60*60*1000,
	}))
	// The delete purged the queued rating's chat rows but the new
	// queue above is a fresh row for the same close event.
	rows, err := st.ListUsersRatingSummaries(ctx, tenantID)
	require.NoError(t, err)
	require.Empty(t, rows)
}

func intPtr(i int64) *int64 { return &i }
