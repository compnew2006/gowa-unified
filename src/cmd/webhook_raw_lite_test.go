package cmd

import (
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/config"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/infrastructure/whatsapp"
	litesurface "github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/surface"
	"github.com/stretchr/testify/require"
	"go.mau.fi/whatsmeow/store/sqlstore"
)

// TestWebhookIncludeRawForcedOffWithLite is the source-side half of
// the raw-payload block (Instinct 71588): with Lite enabled,
// buildApp forces WHATSAPP_WEBHOOK_INCLUDE_RAW off no matter how it
// was set (env/flag), because raw payloads carry media
// keys/messageSecret for all devices with no per-tenant isolation.
// The operator surface opt-in does not lift the block — tenants are
// still present. GOWA-only (Lite off) keeps the operator's value:
// no behavior change outside Wasla.
func TestWebhookIncludeRawForcedOffWithLite(t *testing.T) {
	prev := config.WhatsappWebhookIncludeRaw
	t.Cleanup(func() { config.WhatsappWebhookIncludeRaw = prev })

	config.WhatsappWebhookIncludeRaw = true
	buildLiteAppForSurfaceTest(t, "")
	require.False(t, config.WhatsappWebhookIncludeRaw,
		"Lite enabled must force raw webhook payloads off at the source")
}

func TestWebhookIncludeRawForcedOffWithLiteOperatorSurface(t *testing.T) {
	prev := config.WhatsappWebhookIncludeRaw
	t.Cleanup(func() { config.WhatsappWebhookIncludeRaw = prev })

	config.WhatsappWebhookIncludeRaw = true
	buildLiteAppForSurfaceTest(t, litesurface.OperatorValue)
	require.False(t, config.WhatsappWebhookIncludeRaw,
		"LITE_GOWA_SURFACE=operator must not lift the raw-payload block while Lite is enabled")
}

func TestWebhookIncludeRawKeptWithoutLite(t *testing.T) {
	prev := config.WhatsappWebhookIncludeRaw
	t.Cleanup(func() { config.WhatsappWebhookIncludeRaw = prev })

	config.WhatsappWebhookIncludeRaw = true
	dm := whatsapp.NewDeviceManager(&sqlstore.Container{}, nil, nil)
	app, err := buildApp(t.Context(), services{dm: dm})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, app.Shutdown()) })
	require.True(t, config.WhatsappWebhookIncludeRaw,
		"GOWA-only (Lite off) keeps the operator's raw-payload setting")
}
