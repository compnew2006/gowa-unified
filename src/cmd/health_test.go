package cmd

import (
	"io"
	"net/http/httptest"
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/infrastructure/whatsapp"
	liteui "github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/ui"
	"github.com/stretchr/testify/require"
	"go.mau.fi/whatsmeow/store/sqlstore"
)

// /health reflects Lite state (owner-approved D30 exception,
// 2026-12-14): healthy/absent Lite keeps the historical response
// byte-identical; enabled-but-degraded Lite answers 503 naming Lite
// even when the device surface is healthy.
func TestHealthReflectsLiteDegraded(t *testing.T) {
	dm := whatsapp.NewDeviceManager(&sqlstore.Container{}, nil, nil)
	require.True(t, dm.IsHealthy())
	app, err := buildApp(t.Context(), services{dm: dm})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, app.Shutdown()) })

	get := func() (int, string) {
		resp, err := app.Test(httptest.NewRequest("GET", "/health", nil))
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		return resp.StatusCode, string(body)
	}

	// No Lite init attempted (buildApp without withLite): unchanged.
	liteui.MarkLiteAvailable()
	status, body := get()
	require.Equal(t, 200, status)
	require.Equal(t, "OK", body)

	// Lite enabled but degraded: 503 naming Lite.
	liteui.MarkLiteUnavailable("lite store: integrity check failed")
	t.Cleanup(liteui.MarkLiteAvailable)
	status, body = get()
	require.Equal(t, 503, status)
	require.Equal(t, "Service Unavailable (lite degraded)", body)
	require.NotContains(t, body, "integrity", "failure reason stays in the log, not the public response")

	// Recovery restores the historical answer.
	liteui.MarkLiteAvailable()
	status, body = get()
	require.Equal(t, 200, status)
	require.Equal(t, "OK", body)
}
