// PR13: migration 011 creates the 6 business-hours tables, all
// tenant_id NOT NULL with ON DELETE CASCADE. The store methods below
// exercise the settings + pending rows, proving the tables (and their
// indexes) apply.
package store_test

import (
	"context"
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

func TestMigration011CreatesBusinessHoursTables(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()

	version, err := st.SchemaVersion(ctx)
	require.NoError(t, err)
	require.Equal(t, 11, version)

	// One settings round-trip + one pending claim through the store:
	// both fail if the migration-011 tables (or their columns) did
	// not apply.
	tenantA, err := st.CreateTenant(ctx, &store.Tenant{Name: "Tenant A"})
	require.NoError(t, err)
	saved, err := st.UpsertBusinessHoursSettings(ctx, tenantA.ID, "", "1111111111@s.whatsapp.net",
		store.BusinessHoursSettingsInput{
			Enabled: true, UTCOffsetMin: 180,
			AwayMessages: []string{"Away {open_time}"},
			MinDelayMin:  2, MaxDelayMin: 5,
			Windows: []store.BusinessHourWindow{
				{Days: []int{1}, StartTime: "08:00", EndTime: "15:00"},
			},
		})
	require.NoError(t, err)
	require.True(t, saved.Enabled)
	require.Len(t, saved.Windows, 1)

	pending, err := st.ClaimPendingAwayReply(ctx, tenantA.ID, "", "1111111111@s.whatsapp.net",
		"3333333333@s.whatsapp.net", 1_000_000, 900_000)
	require.NoError(t, err)
	require.NotNil(t, pending)
	// The cooldown is reserved at claim time: a second claim is refused.
	again, err := st.ClaimPendingAwayReply(ctx, tenantA.ID, "", "1111111111@s.whatsapp.net",
		"3333333333@s.whatsapp.net", 1_000_000, 900_001)
	require.NoError(t, err)
	require.Nil(t, again)

	// Tenant-scoped delete: another tenant cannot delete the row.
	deleted, err := st.DeletePendingAwayReply(ctx, "tenant-other", pending.ID)
	require.NoError(t, err)
	require.False(t, deleted)
	deleted, err = st.DeletePendingAwayReply(ctx, tenantA.ID, pending.ID)
	require.NoError(t, err)
	require.True(t, deleted)
}
