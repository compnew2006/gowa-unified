package service_test

import (
	"context"
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/ws"
	"github.com/stretchr/testify/require"
)

// Instinct batch1: BRIDGE_STATUS must not leak device ids / connection
// status outside the recipient's device grant.
func TestBridgeStatusGrantFilter(t *testing.T) {
	env := grantEnv(t)
	provider := service.NewBridgeStatusProvider(env.devices)
	ctx := context.Background()

	restricted := &ws.WsUser{ID: env.userA.ID, TenantID: &env.tenantA.ID,
		AllowedDevicePairs: []string{"::" + inboxDevA}}
	st, err := provider(ctx, restricted)
	require.NoError(t, err)
	require.Len(t, st.Connections, 1)
	require.Equal(t, []string{inboxDevA}, st.Connections[0].UpstreamDevices,
		"ungranted in-tenant device must not appear")

	// Empty grant = unrestricted: both accounts.
	st, err = provider(ctx, &ws.WsUser{ID: env.userA.ID, TenantID: &env.tenantA.ID})
	require.NoError(t, err)
	var all []string
	for _, c := range st.Connections {
		all = append(all, c.UpstreamDevices...)
	}
	require.ElementsMatch(t, []string{inboxDevA, grantAcctB}, all)

	// Cross-tenant: tenant B user sees none of tenant A's devices.
	st, err = provider(ctx, &ws.WsUser{ID: env.userB.ID, TenantID: &env.tenantB.ID})
	require.NoError(t, err)
	for _, c := range st.Connections {
		require.NotContains(t, c.UpstreamDevices, inboxDevA)
		require.NotContains(t, c.UpstreamDevices, grantAcctB)
	}

	// Super-admin: idle, no devices.
	st, err = provider(ctx, &ws.WsUser{ID: 1, IsSuperAdmin: true})
	require.NoError(t, err)
	require.Empty(t, st.Connections)
}
