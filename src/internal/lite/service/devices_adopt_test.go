package service_test

import (
	"context"
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// Adopting a pre-existing device on an external gateway (owner-approved
// 2026-12-13): a tenant migrating an already-paired GOWA gateway must be
// able to discover its unadopted devices and adopt one, instead of
// seeing zero accounts. The mock gateway already holds remote-1
// (logged in as 966500000001@s.whatsapp.net) before any Lite mapping.

const adoptJID = "966500000001@s.whatsapp.net"

func TestAdoptDiscoverAndAdoptHappyPath(t *testing.T) {
	mock := newMockGowaServer(t)
	st := openTestStore(t)
	ctx, tenant := testTenantCtx(t, st, 0)
	svc := testDeviceService(t, st, newFakeDeviceUsecase())
	connID := mustRemoteConnection(t, st, ctx, mock, "Remote")

	// Before adoption the pre-existing device is invisible everywhere
	// except discovery.
	list, _, err := svc.ListDevices(ctx, &store.SessionUser{})
	require.NoError(t, err)
	require.Empty(t, list)
	catalog, err := svc.ListAssignableAccounts(ctx, &store.SessionUser{})
	require.NoError(t, err)
	require.Empty(t, catalog.Accounts)

	unadopted, connErrs, err := svc.ListUnadoptedDevices(ctx, &store.SessionUser{}, "")
	require.NoError(t, err)
	require.Empty(t, connErrs)
	require.Len(t, unadopted, 1)
	require.Equal(t, adoptJID, unadopted[0].ID)
	require.Equal(t, "remote-1", unadopted[0].GatewayDeviceID)
	require.Equal(t, connID, unadopted[0].ConnectionID)
	require.Equal(t, "Remote", unadopted[0].ConnectionName)
	require.Equal(t, "966500000001", unadopted[0].PhoneNumber)

	// Adopt by the gateway id the discovery surfaced.
	adopted, already, err := svc.AdoptDevice(ctx, &store.SessionUser{}, connID, "remote-1", "Sales line")
	require.NoError(t, err)
	require.False(t, already)
	require.Equal(t, adoptJID, adopted.ID)
	require.Equal(t, "remote-1", adopted.GatewayDeviceID)
	require.Equal(t, "Sales line", adopted.Alias)
	require.Equal(t, connID, adopted.ConnectionID)
	require.Equal(t, "Remote", adopted.ConnectionName)

	// Now it appears in the normal surfaces, and discovery is empty.
	list, _, err = svc.ListDevices(ctx, &store.SessionUser{})
	require.NoError(t, err)
	require.Len(t, list, 1)
	require.Equal(t, adoptJID, list[0].ID)
	require.Equal(t, "Sales line", list[0].Alias)
	catalog, err = svc.ListAssignableAccounts(ctx, &store.SessionUser{})
	require.NoError(t, err)
	require.Len(t, catalog.Accounts, 1)
	require.Equal(t, adoptJID, catalog.Accounts[0].ID)
	unadopted, _, err = svc.ListUnadoptedDevices(ctx, &store.SessionUser{}, connID)
	require.NoError(t, err)
	require.Empty(t, unadopted)

	// Mapping + connection cache row exist; quota counts it once.
	owner, err := st.GetDeviceTenant(context.Background(), adoptJID)
	require.NoError(t, err)
	require.Equal(t, tenant.ID, owner)
	cached, err := st.ListConnectionDevices(context.Background(), tenant.ID, connID)
	require.NoError(t, err)
	require.Len(t, cached, 1)
	require.Equal(t, adoptJID, cached[0].DeviceID)
	require.Equal(t, "remote-1", cached[0].GatewayDeviceID)
	n, err := st.CountDevicesByTenant(context.Background(), tenant.ID)
	require.NoError(t, err)
	require.Equal(t, 1, n)
}

func TestAdoptQuotaFullIs409(t *testing.T) {
	mock := newMockGowaServer(t)
	st := openTestStore(t)
	ctx, tenant := testTenantCtx(t, st, 1)
	svc := testDeviceService(t, st, newFakeDeviceUsecase())
	connID := mustRemoteConnection(t, st, ctx, mock, "Remote")
	require.NoError(t, st.MapDevice(context.Background(), "existing-slot", tenant.ID, ""))

	_, _, err := svc.AdoptDevice(ctx, &store.SessionUser{}, connID, "remote-1", "")
	require.Error(t, err)
	var qErr *service.QuotaError
	require.ErrorAs(t, err, &qErr)
	_, err = st.GetDeviceTenant(context.Background(), adoptJID)
	require.ErrorIs(t, err, store.ErrNotFound, "a refused adoption must not map the device")
}

func TestAdoptNonexistentAndInvalidInput(t *testing.T) {
	mock := newMockGowaServer(t)
	st := openTestStore(t)
	ctx, _ := testTenantCtx(t, st, 0)
	svc := testDeviceService(t, st, newFakeDeviceUsecase())
	connID := mustRemoteConnection(t, st, ctx, mock, "Remote")

	// A device the gateway does not list cannot be adopted.
	_, _, err := svc.AdoptDevice(ctx, &store.SessionUser{}, connID, "no-such-device", "")
	require.ErrorIs(t, err, store.ErrNotFound)

	// connection_id and device_id are required (embedded adoption is
	// not a thing: only external-gateway devices can be adopted).
	_, _, err = svc.AdoptDevice(ctx, &store.SessionUser{}, "", "remote-1", "")
	var valErr *service.ValidationError
	require.ErrorAs(t, err, &valErr)
	_, _, err = svc.AdoptDevice(ctx, &store.SessionUser{}, connID, "  ", "")
	require.ErrorAs(t, err, &valErr)

	// The local alias obeys the English-only name rule (D21); the
	// gateway device id itself is pre-existing and never validated.
	_, _, err = svc.AdoptDevice(ctx, &store.SessionUser{}, connID, "remote-1", "حساب المبيعات")
	require.ErrorAs(t, err, &valErr)
	require.Contains(t, err.Error(), "English")
}

func TestAdoptCrossTenantConnectionIs404(t *testing.T) {
	mock := newMockGowaServer(t)
	st := openTestStore(t)
	ctxA, _ := testTenantCtx(t, st, 0)
	ctxB, _ := testTenantCtx(t, st, 0)
	svc := testDeviceService(t, st, newFakeDeviceUsecase())
	connA := mustRemoteConnection(t, st, ctxA, mock, "Remote")

	// Tenant B cannot adopt through A's connection…
	_, _, err := svc.AdoptDevice(ctxB, &store.SessionUser{}, connA, "remote-1", "")
	require.ErrorIs(t, err, store.ErrNotFound)
	// …cannot discover through it…
	_, _, err = svc.ListUnadoptedDevices(ctxB, &store.SessionUser{}, connA)
	require.ErrorIs(t, err, store.ErrNotFound)
	// …and B's own discovery sees nothing of A's gateway.
	unadopted, _, err := svc.ListUnadoptedDevices(ctxB, &store.SessionUser{}, "")
	require.NoError(t, err)
	require.Empty(t, unadopted)
}

func TestAdoptDeviceMappedToOtherTenantNoLeak(t *testing.T) {
	// Cross-tenant leak test (mandatory): once A adopts the device, B —
	// even with its own connection to the same gateway — must not see
	// it in discovery, and adopting it is the generic DEVICE_ID_TAKEN
	// refusal that names no owner.
	mock := newMockGowaServer(t)
	st := openTestStore(t)
	ctxA, tenantA := testTenantCtx(t, st, 0)
	ctxB, _ := testTenantCtx(t, st, 0)
	svc := testDeviceService(t, st, newFakeDeviceUsecase())
	connA := mustRemoteConnection(t, st, ctxA, mock, "Remote A")
	_, _, err := svc.AdoptDevice(ctxA, &store.SessionUser{}, connA, "remote-1", "Sales line")
	require.NoError(t, err)

	connB := mustRemoteConnection(t, st, ctxB, mock, "Remote B")
	unadopted, _, err := svc.ListUnadoptedDevices(ctxB, &store.SessionUser{}, "")
	require.NoError(t, err)
	require.Empty(t, unadopted, "another tenant's device must not surface in discovery")

	_, _, err = svc.AdoptDevice(ctxB, &store.SessionUser{}, connB, "remote-1", "")
	require.ErrorIs(t, err, store.ErrDeviceIDTaken)
	require.NotContains(t, err.Error(), tenantA.ID)
	require.NotContains(t, err.Error(), "Sales line")

	// The mapping is untouched and B still sees no device.
	owner, err := st.GetDeviceTenant(context.Background(), adoptJID)
	require.NoError(t, err)
	require.Equal(t, tenantA.ID, owner)
	listB, _, err := svc.ListDevices(ctxB, &store.SessionUser{})
	require.NoError(t, err)
	require.Empty(t, listB)
}

func TestAdoptOwnDeviceAgainIsIdempotent(t *testing.T) {
	mock := newMockGowaServer(t)
	st := openTestStore(t)
	// max_devices=1: re-adopting must succeed even with the quota full,
	// because the device is already counted.
	ctx, tenant := testTenantCtx(t, st, 1)
	svc := testDeviceService(t, st, newFakeDeviceUsecase())
	connID := mustRemoteConnection(t, st, ctx, mock, "Remote")

	_, already, err := svc.AdoptDevice(ctx, &store.SessionUser{}, connID, "remote-1", "Sales line")
	require.NoError(t, err)
	require.False(t, already)

	// Re-adopt by the canonical JID, no alias supplied: existing
	// device returned, alias preserved, no duplicate mapping.
	again, already, err := svc.AdoptDevice(ctx, &store.SessionUser{}, connID, adoptJID, "")
	require.NoError(t, err)
	require.True(t, already)
	require.Equal(t, adoptJID, again.ID)
	require.Equal(t, "Sales line", again.Alias)
	n, err := st.CountDevicesByTenant(context.Background(), tenant.ID)
	require.NoError(t, err)
	require.Equal(t, 1, n)
}

func TestAdoptSuperAdminRejected(t *testing.T) {
	mock := newMockGowaServer(t)
	st := openTestStore(t)
	ctx, _ := testTenantCtx(t, st, 0)
	svc := testDeviceService(t, st, newFakeDeviceUsecase())
	connID := mustRemoteConnection(t, st, ctx, mock, "Remote")

	superCtx := service.WithTenant(context.Background(), "", true)
	_, _, err := svc.AdoptDevice(superCtx, &store.SessionUser{}, connID, "remote-1", "")
	var valErr *service.ValidationError
	require.ErrorAs(t, err, &valErr)
	_, _, err = svc.ListUnadoptedDevices(superCtx, &store.SessionUser{}, "")
	require.ErrorAs(t, err, &valErr)
}

// logoutMockDevice flips the fake gateway to the post-logout listing:
// the same slot, but GOWA reports no JID for an unpaired slot
// (device_instance.go Identity), so canonical falls back to the slot id.
func logoutMockDevice(mock *mockGowaServer) {
	mock.devices = []map[string]any{
		{"id": "remote-1", "state": "logged_out", "created_at": "2026-12-11T00:00:00Z"},
	}
}

func TestAdoptMissingJIDAfterLogoutOtherTenantBlocked(t *testing.T) {
	// Cross-tenant leak test (mandatory): A adopts the device while
	// paired (mapped under its JID); after logout the gateway lists
	// the slot with JID="". B, with its own connection to the same
	// gateway, must neither discover it nor adopt it under the slot
	// id — the cache-resolved JID mapping still claims it.
	mock := newMockGowaServer(t)
	st := openTestStore(t)
	ctxA, tenantA := testTenantCtx(t, st, 0)
	ctxB, tenantB := testTenantCtx(t, st, 0)
	svc := testDeviceService(t, st, newFakeDeviceUsecase())
	connA := mustRemoteConnection(t, st, ctxA, mock, "Remote A")
	_, _, err := svc.AdoptDevice(ctxA, &store.SessionUser{}, connA, "remote-1", "Sales line")
	require.NoError(t, err)

	logoutMockDevice(mock)
	// Owner's routine device list after logout must not erase the
	// gateway-id→JID cache link the claim depends on.
	listA, _, err := svc.ListDevices(ctxA, &store.SessionUser{})
	require.NoError(t, err)
	require.Len(t, listA, 1)
	connB := mustRemoteConnection(t, st, ctxB, mock, "Remote B")

	unadopted, _, err := svc.ListUnadoptedDevices(ctxB, &store.SessionUser{}, "")
	require.NoError(t, err)
	require.Empty(t, unadopted, "a JID-mapped device listed without its JID must not surface in another tenant's discovery")

	_, _, err = svc.AdoptDevice(ctxB, &store.SessionUser{}, connB, "remote-1", "")
	require.ErrorIs(t, err, store.ErrDeviceIDTaken)
	require.NotContains(t, err.Error(), tenantA.ID)
	require.NotContains(t, err.Error(), "Sales line")
	require.NotContains(t, err.Error(), adoptJID)

	// Mapping untouched: still A's under the JID, no slot mapping,
	// and B holds nothing.
	owner, err := st.GetDeviceTenant(context.Background(), adoptJID)
	require.NoError(t, err)
	require.Equal(t, tenantA.ID, owner)
	_, err = st.GetDeviceTenant(context.Background(), "remote-1")
	require.ErrorIs(t, err, store.ErrNotFound, "no competing slot mapping may be created")
	n, err := st.CountDevicesByTenant(context.Background(), tenantB.ID)
	require.NoError(t, err)
	require.Equal(t, 0, n)
	listB, _, err := svc.ListDevices(ctxB, &store.SessionUser{})
	require.NoError(t, err)
	require.Empty(t, listB)
}

func TestAdoptMissingJIDOwnerReAdoptIsIdempotent(t *testing.T) {
	// Owner re-adopt in the JID-absent state returns the existing
	// JID-mapped device: already=true, one mapping, quota unchanged
	// (max_devices=1 proves no second charge), alias preserved.
	mock := newMockGowaServer(t)
	st := openTestStore(t)
	ctx, tenant := testTenantCtx(t, st, 1)
	svc := testDeviceService(t, st, newFakeDeviceUsecase())
	connID := mustRemoteConnection(t, st, ctx, mock, "Remote")

	_, already, err := svc.AdoptDevice(ctx, &store.SessionUser{}, connID, "remote-1", "Sales line")
	require.NoError(t, err)
	require.False(t, already)

	logoutMockDevice(mock)

	// Own discovery hides it too (already adopted).
	unadopted, _, err := svc.ListUnadoptedDevices(ctx, &store.SessionUser{}, connID)
	require.NoError(t, err)
	require.Empty(t, unadopted)

	again, already, err := svc.AdoptDevice(ctx, &store.SessionUser{}, connID, "remote-1", "")
	require.NoError(t, err)
	require.True(t, already)
	require.Equal(t, adoptJID, again.ID, "existing JID mapping is returned, not a new slot device")
	require.Equal(t, adoptJID, again.JID)
	require.Equal(t, "remote-1", again.GatewayDeviceID)
	require.Equal(t, "Sales line", again.Alias)

	n, err := st.CountDevicesByTenant(context.Background(), tenant.ID)
	require.NoError(t, err)
	require.Equal(t, 1, n, "exactly one mapping")
	_, err = st.GetDeviceTenant(context.Background(), "remote-1")
	require.ErrorIs(t, err, store.ErrNotFound, "no second mapping under the slot id")
	cached, err := st.ListConnectionDevices(context.Background(), tenant.ID, connID)
	require.NoError(t, err)
	require.Len(t, cached, 1)
	require.Equal(t, adoptJID, cached[0].DeviceID)
	require.Equal(t, adoptJID, cached[0].JID, "cache JID link preserved")
	require.Equal(t, "remote-1", cached[0].GatewayDeviceID)
}
