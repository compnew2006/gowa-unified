package store_test

import (
	"context"
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// Schedule ownership (PR7, migration 006): Lite's schedule_ownership
// (server/db/schedule-ownership-repo.ts) + NOT NULL tenant_id (spec
// D15/R-T3). The embedded connection has no gowa_connections row, so
// unlike Lite there is deliberately NO FK on connection_id. The
// tenant_id FK IS enforced, so tests create real tenant rows first.
func mustScheduleTenantRow(t *testing.T, st *store.Store, id string) {
	t.Helper()
	_, err := st.CreateTenant(context.Background(), &store.Tenant{ID: id, Name: id})
	require.NoError(t, err)
}

func TestScheduleOwnershipCRUD(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	tenant := "tnt-own-a"
	mustScheduleTenantRow(t, st, tenant)

	// No row yet.
	_, err := st.GetScheduleOwnership(ctx, tenant, "", "sch-1", "dev-a")
	require.ErrorIs(t, err, store.ErrNotFound)
	require.Empty(t, st.GetScheduleChatJID(ctx, tenant, "", "sch-1", "dev-a"))

	// Record + read back.
	require.NoError(t, st.RecordScheduleOwnership(ctx, tenant, "", "sch-1", "dev-a", 42, "Alice", "62812@s.whatsapp.net"))
	owner, err := st.GetScheduleOwnership(ctx, tenant, "", "sch-1", "dev-a")
	require.NoError(t, err)
	require.Equal(t, int64(42), owner.CreatedByUserID)
	require.Equal(t, "Alice", owner.CreatedByName)
	require.Equal(t, "62812@s.whatsapp.net", st.GetScheduleChatJID(ctx, tenant, "", "sch-1", "dev-a"))

	// Re-record (INSERT OR REPLACE) updates the creator, same key.
	require.NoError(t, st.RecordScheduleOwnership(ctx, tenant, "", "sch-1", "dev-a", 43, "Bob", "62812@s.whatsapp.net"))
	owner, err = st.GetScheduleOwnership(ctx, tenant, "", "sch-1", "dev-a")
	require.NoError(t, err)
	require.Equal(t, int64(43), owner.CreatedByUserID)

	// List by device.
	owners, err := st.ListScheduleOwnersByDevice(ctx, tenant, "", "dev-a")
	require.NoError(t, err)
	require.Equal(t, map[string]int64{"sch-1": 43}, owners)

	// Transfer moves the row (old id gone, new id carries the owner).
	require.NoError(t, st.TransferScheduleOwnership(ctx, tenant, "dev-a", "sch-1", "sch-2", ""))
	_, err = st.GetScheduleOwnership(ctx, tenant, "", "sch-1", "dev-a")
	require.ErrorIs(t, err, store.ErrNotFound)
	owner, err = st.GetScheduleOwnership(ctx, tenant, "", "sch-2", "dev-a")
	require.NoError(t, err)
	require.Equal(t, int64(43), owner.CreatedByUserID)
	require.Equal(t, "62812@s.whatsapp.net", st.GetScheduleChatJID(ctx, tenant, "", "sch-2", "dev-a"))

	// Delete (embedded connection row) + delete-all across connections.
	require.NoError(t, st.DeleteScheduleOwnership(ctx, tenant, "sch-2", ""))
	_, err = st.GetScheduleOwnership(ctx, tenant, "", "sch-2", "dev-a")
	require.ErrorIs(t, err, store.ErrNotFound)
	require.NoError(t, st.RecordScheduleOwnership(ctx, tenant, "", "sch-3", "dev-a", 44, "Dan", ""))
	require.NoError(t, st.RecordScheduleOwnership(ctx, tenant, "conn-9", "sch-3", "dev-a", 45, "Eve", ""))
	require.NoError(t, st.DeleteScheduleOwnershipAll(ctx, tenant, "sch-3"))
	_, err = st.GetScheduleOwnership(ctx, tenant, "", "sch-3", "dev-a")
	require.ErrorIs(t, err, store.ErrNotFound)
	_, err = st.GetScheduleOwnership(ctx, tenant, "conn-9", "sch-3", "dev-a")
	require.ErrorIs(t, err, store.ErrNotFound)
}

func TestScheduleOwnershipIsTenantScoped(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()
	mustScheduleTenantRow(t, st, "tnt-a")
	mustScheduleTenantRow(t, st, "tnt-b")

	require.NoError(t, st.RecordScheduleOwnership(ctx, "tnt-a", "", "sch-1", "dev-a", 42, "Alice", "62812@s.whatsapp.net"))

	// Tenant B sees nothing of tenant A's row: not the owner, not the
	// chat, not the device list (spec R-T4 — cross-tenant → 404).
	_, err := st.GetScheduleOwnership(ctx, "tnt-b", "", "sch-1", "dev-a")
	require.ErrorIs(t, err, store.ErrNotFound)
	require.Empty(t, st.GetScheduleChatJID(ctx, "tnt-b", "", "sch-1", "dev-a"))
	owners, err := st.ListScheduleOwnersByDevice(ctx, "tnt-b", "", "dev-a")
	require.NoError(t, err)
	require.Empty(t, owners)

	// A delete scoped to tenant B must not remove tenant A's row.
	require.NoError(t, st.DeleteScheduleOwnership(ctx, "tnt-b", "sch-1", ""))
	owner, err := st.GetScheduleOwnership(ctx, "tnt-a", "", "sch-1", "dev-a")
	require.NoError(t, err)
	require.Equal(t, int64(42), owner.CreatedByUserID)

	// Ownership is per connection: the same schedule id on another
	// connection is a different row (Lite Task 0.3/X1).
	require.NoError(t, st.RecordScheduleOwnership(ctx, "tnt-a", "conn-2", "sch-1", "dev-a", 77, "Carol", ""))
	owner, err = st.GetScheduleOwnership(ctx, "tnt-a", "conn-2", "sch-1", "dev-a")
	require.NoError(t, err)
	require.Equal(t, int64(77), owner.CreatedByUserID)
	owner, err = st.GetScheduleOwnership(ctx, "tnt-a", "", "sch-1", "dev-a")
	require.NoError(t, err)
	require.Equal(t, int64(42), owner.CreatedByUserID)
}
