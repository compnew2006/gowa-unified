package service_test

import (
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// Instinct batches 1-4 item 8: groups/statuses device selector
// answered 403 for a device outside the caller's grant even when it
// belonged to another tenant (existence leak vs the tenancy
// contract). Cross-tenant/unknown selector = 404; in-tenant
// ungranted stays 403 DEVICE_FORBIDDEN.
func TestDeviceSelectorTenancyContract(t *testing.T) {
	env := grantEnv(t)
	ctx := env.ctxA
	restricted := grantUser(env, "::"+inboxDevA)
	groups := grantGroupService(t, env)
	misc, _, _, _ := newMiscService(env)

	// inboxDevB belongs to tenant B.
	_, err := groups.ListUnifiedGroups(ctx, restricted, []string{inboxDevB})
	require.ErrorIs(t, err, store.ErrNotFound, "groups cross-tenant selector")
	_, err = misc.ListStatuses(ctx, restricted, []string{inboxDevB})
	require.ErrorIs(t, err, store.ErrNotFound, "statuses cross-tenant selector")

	// Unknown device is indistinguishable from cross-tenant.
	_, err = groups.ListUnifiedGroups(ctx, grantUser(env), []string{"no-such-device"})
	require.ErrorIs(t, err, store.ErrNotFound)
	_, err = misc.ListStatuses(ctx, grantUser(env), []string{"no-such-device"})
	require.ErrorIs(t, err, store.ErrNotFound)

	// In-tenant but ungranted stays 403.
	_, err = groups.ListUnifiedGroups(ctx, restricted, []string{grantAcctB})
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	_, err = misc.ListStatuses(ctx, restricted, []string{grantAcctB})
	require.ErrorIs(t, err, service.ErrDeviceForbidden)

	// Mixed selector (cross-tenant + in-tenant ungranted):
	// deterministic precedence, 404 wins regardless of order
	// (Instinct #207 caveat).
	for i := 0; i < 20; i++ {
		_, err = groups.ListUnifiedGroups(ctx, restricted, []string{grantAcctB, inboxDevB})
		require.ErrorIs(t, err, store.ErrNotFound, "groups mixed selector")
		_, err = misc.ListStatuses(ctx, restricted, []string{inboxDevB, grantAcctB})
		require.ErrorIs(t, err, store.ErrNotFound, "statuses mixed selector")
	}
}
