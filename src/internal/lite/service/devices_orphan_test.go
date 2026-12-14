package service_test

import (
	"context"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// Restore-orphan recovery: a tenant_devices mapping whose embedded slot
// no longer exists (Lite DB restored without the embedded GOWA store,
// or that store lost/reset) must stay visible and deletable instead of
// consuming quota invisibly forever.
func TestOrphanDeviceMappingVisibleAndDeletable(t *testing.T) {
	st := openTestStore(t)
	ctxA, tenantA := testTenantCtx(t, st, 1) // max_devices = 1
	ctxB, _ := testTenantCtx(t, st, 0)
	fake := newFakeDeviceUsecase() // embedded manager: no slots at all
	svc := testDeviceService(t, st, fake)

	// The restored mapping: quota consumed, no embedded slot behind it.
	require.NoError(t, st.MapDevice(ctxA, "slot-a1", tenantA.ID, "Slot A1"))
	count, err := st.CountDevicesByTenant(ctxA, tenantA.ID)
	require.NoError(t, err)
	require.Equal(t, 1, count)

	// Visible to its owner, marked disconnected/cached on Embedded.
	list, _, err := svc.ListDevices(ctxA, &store.SessionUser{})
	require.NoError(t, err)
	require.Len(t, list, 1)
	require.Equal(t, "slot-a1", list[0].ID)
	require.Equal(t, "disconnected", list[0].State)
	require.Equal(t, "cached", list[0].Source)
	require.Equal(t, service.EmbeddedConnectionID, list[0].ConnectionID)
	require.Equal(t, service.EmbeddedConnectionName, list[0].ConnectionName)
	require.Equal(t, "Slot A1", list[0].ResolvedName)

	// Cross-tenant: invisible in the list, 404 on status and delete,
	// and the mapping survives the attempt.
	listB, _, err := svc.ListDevices(ctxB, &store.SessionUser{})
	require.NoError(t, err)
	require.Empty(t, listB)
	_, err = svc.Status(ctxB, &store.SessionUser{}, "slot-a1", "")
	require.ErrorIs(t, err, store.ErrNotFound)
	require.ErrorIs(t, svc.DeleteDevice(ctxB, &store.SessionUser{}, "slot-a1", ""), store.ErrNotFound)
	count, err = st.CountDevicesByTenant(ctxA, tenantA.ID)
	require.NoError(t, err)
	require.Equal(t, 1, count)

	// While the orphan holds the only quota slot, creating is refused.
	_, err = svc.CreateDevice(ctxA, &store.SessionUser{}, "slot-a1", "", "")
	require.Error(t, err)

	// Delete drops the mapping: quota and the id are both freed, so the
	// same id can be recreated (and re-paired) under the same tenant.
	require.NoError(t, svc.DeleteDevice(ctxA, &store.SessionUser{}, "slot-a1", ""))
	count, err = st.CountDevicesByTenant(ctxA, tenantA.ID)
	require.NoError(t, err)
	require.Equal(t, 0, count)

	created, err := svc.CreateDevice(ctxA, &store.SessionUser{}, "slot-a1", "", "")
	require.NoError(t, err)
	require.Equal(t, "slot-a1", created.ID)
	require.Equal(t, "live", created.Source)
	list, _, err = svc.ListDevices(ctxA, &store.SessionUser{})
	require.NoError(t, err)
	require.Len(t, list, 1)
	require.Equal(t, "live", list[0].Source)
}

// A mapping known to live on a remote connection (connection_devices
// cache row) is NOT an embedded orphan: it must not surface as an
// Embedded cached row, and delete must not silently drop just the
// mapping while the paired device still exists on the gateway.
func TestRemoteKnownMappingIsNotOrphanCleaned(t *testing.T) {
	st := openTestStore(t)
	ctx, tenant := testTenantCtx(t, st, 0)
	fake := newFakeDeviceUsecase()
	svc := testDeviceService(t, st, fake)

	require.NoError(t, st.MapDevice(ctx, "remote-1", tenant.ID, ""))
	require.NoError(t, st.UpsertConnectionDevice(ctx, store.ConnectionDevice{
		TenantID: tenant.ID, ConnectionID: "conn-x",
		DeviceID: "remote-1", GatewayDeviceID: "remote-1",
		State: "disconnected", LastSeenAt: time.Now().UTC(),
	}))

	list, _, err := svc.ListDevices(ctx, &store.SessionUser{})
	require.NoError(t, err)
	require.Empty(t, list)

	err = svc.DeleteDevice(context.Background(), &store.SessionUser{}, "remote-1", "")
	require.Error(t, err) // no session: refused before anything else
	err = svc.DeleteDevice(ctx, &store.SessionUser{}, "remote-1", "")
	require.Error(t, err)
	count, err := st.CountDevicesByTenant(ctx, tenant.ID)
	require.NoError(t, err)
	require.Equal(t, 1, count, "remote mapping must survive a failed delete")
}
