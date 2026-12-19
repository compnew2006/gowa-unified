package cmd

import (
	"io"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/config"
	litesurface "github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/surface"
	"github.com/gofiber/fiber/v3"
	"github.com/stretchr/testify/require"
)

// TestGowaSurfaceDisabledByDefaultWithLite is the F-1 cross-tenant
// test: with Lite enabled and no operator opt-in, the parallel GOWA
// surface must not answer at all — not even for a caller holding the
// shared APP_BASIC_AUTH credential (the credential every tenant
// would otherwise need, and the bypass this closes) — while the
// Lite /api and UI keep working without that credential.
func TestGowaSurfaceDisabledByDefaultWithLite(t *testing.T) {
	app := buildLiteAppForSurfaceTest(t, "")

	// Lite surface works, with no shared Basic Auth in front of it.
	require.Equal(t, fiber.StatusOK, surfaceStatus(t, app, "/api/auth/status", false))
	require.Equal(t, fiber.StatusOK, surfaceStatus(t, app, "/", false))

	// GOWA surface is absent (404), with and without the shared
	// credential: device REST, app info, MCP, gowa-ui, stored
	// media, host /ws (no Lite ticket), device-scoped send/chat.
	// OAuth discovery is not mounted either: the path falls to the
	// Lite SPA fallback, never an OAuth metadata document.
	req := httptest.NewRequest(fiber.MethodGet, "/.well-known/oauth-authorization-server", nil)
	resp, err := app.Test(req)
	require.NoError(t, err)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.NotContains(t, string(body), "issuer")

	for _, path := range []string{
		"/devices", "/devices/dev-1/status", "/app/info", "/mcp",
		"/gowa", "/statics/media/x.jpg", "/ws",
		"/send/message", "/chat/dev-1", "/user/info", "/labels",
	} {
		require.Equal(t, fiber.StatusNotFound, surfaceStatus(t, app, path, false), path)
		require.Equal(t, fiber.StatusNotFound, surfaceStatus(t, app, path, true), path+" with shared credential")
	}
}

// TestGowaSurfaceOperatorOptIn pins the migration path: the explicit
// opt-in restores the historical surface behind shared Basic Auth.
func TestGowaSurfaceOperatorOptIn(t *testing.T) {
	app := buildLiteAppForSurfaceTest(t, litesurface.OperatorValue)

	// Surface routes exist again and demand the shared credential.
	require.Equal(t, fiber.StatusUnauthorized, surfaceStatus(t, app, "/devices", false))
	require.Equal(t, fiber.StatusUnauthorized, surfaceStatus(t, app, "/labels", false))
	require.Equal(t, fiber.StatusUnauthorized, surfaceStatus(t, app, "/gowa", false))
	require.Equal(t, fiber.StatusOK, surfaceStatus(t, app, "/gowa", true))

	// Lite still works (behind Basic Auth, as historically).
	require.Equal(t, fiber.StatusOK, surfaceStatus(t, app, "/api/auth/status", true))
}

// TestLabelsNotSwallowedBySPA pins the upstream v10.6 labels route
// against the Lite SPA fallback for both GET and HEAD, by status
// AND response type (Instinct 71588): /labels must never answer
// 200 text/html index.html — 404 with the GOWA surface off, 401
// behind Basic Auth with the operator opt-in.
func TestLabelsNotSwallowedBySPA(t *testing.T) {
	for _, tc := range []struct {
		name       string
		surfaceEnv string
		wantStatus int
	}{
		{"surface off", "", fiber.StatusNotFound},
		{"operator opt-in", litesurface.OperatorValue, fiber.StatusUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := buildLiteAppForSurfaceTest(t, tc.surfaceEnv)
			for _, method := range []string{fiber.MethodGet, fiber.MethodHead} {
				req := httptest.NewRequest(method, "/labels", nil)
				req.Header.Set(fiber.HeaderAccept, "application/json")
				resp, err := app.Test(req)
				require.NoError(t, err)
				require.Equal(t, tc.wantStatus, resp.StatusCode, method)
				require.NotContains(t, resp.Header.Get(fiber.HeaderContentType), "text/html", method)
				require.NoError(t, resp.Body.Close())
			}
		})
	}
}

func buildLiteAppForSurfaceTest(t *testing.T, surfaceEnv string) *fiber.App {
	t.Helper()
	t.Setenv(litesurface.EnvVar, surfaceEnv)
	t.Setenv("LITE_DB_PATH", filepath.Join(t.TempDir(), "gowa-lite.db"))

	prevCreds := config.AppBasicAuthCredential
	prevUI := config.AppUIEnabled
	prevUpdate := config.AppUIAutoUpdate
	prevBase := config.AppBasePath
	prevCache := config.PathUICache
	prevMcp := config.McpEnabled
	config.AppBasicAuthCredential = []string{"operator:shared-secret"}
	config.AppUIEnabled = true
	config.AppUIAutoUpdate = false
	config.AppBasePath = ""
	config.PathUICache = t.TempDir()
	config.McpEnabled = true
	t.Cleanup(func() {
		config.AppBasicAuthCredential = prevCreds
		config.AppUIEnabled = prevUI
		config.AppUIAutoUpdate = prevUpdate
		config.AppBasePath = prevBase
		config.PathUICache = prevCache
		config.McpEnabled = prevMcp
	})

	app, err := buildApp(t.Context(), services{}, withLite())
	require.NoError(t, err)
	// The Lite boot backup job writes into the DB's directory on a
	// startup timer; stop it (Stop waits out a running tick) before
	// t.TempDir removal, or RemoveAll races the backup file and the
	// test fails in cleanup. Registered after the TempDir calls
	// above, so LIFO cleanup runs this first. stopLite is not used:
	// it is once-only process state shared with other tests.
	if stop := liteBackupStop; stop != nil {
		t.Cleanup(stop)
	}
	return app
}

func surfaceStatus(t *testing.T, app *fiber.App, path string, withSharedCred bool) int {
	t.Helper()
	req := httptest.NewRequest(fiber.MethodGet, path, nil)
	req.Header.Set(fiber.HeaderAccept, "application/json")
	if withSharedCred {
		req.SetBasicAuth("operator", "shared-secret")
	}
	resp, err := app.Test(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	return resp.StatusCode
}
