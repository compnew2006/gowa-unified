package cmd

import (
	"io"
	"net/http/httptest"
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/config"
	"github.com/gofiber/fiber/v3"
	"github.com/stretchr/testify/require"
)

// TestLiteUIMount pins the PR1 mount contract against the real wiring
// (registerUIRoute): Lite UI at /, gowa-ui at /gowa, /api unshadowed.
func TestLiteUIMount(t *testing.T) {
	prevUI := config.AppUIEnabled
	prevUpdate := config.AppUIAutoUpdate
	prevBase := config.AppBasePath
	prevCache := config.PathUICache
	config.AppUIEnabled = true
	config.AppUIAutoUpdate = false
	config.AppBasePath = ""
	config.PathUICache = t.TempDir()
	t.Cleanup(func() {
		config.AppUIEnabled = prevUI
		config.AppUIAutoUpdate = prevUpdate
		config.AppBasePath = prevBase
		config.PathUICache = prevCache
	})

	app := fiber.New()
	registerStoredStatic(app)
	registerUIRoute(app, t.Context(), true)

	get := func(path string, accept string) (int, string, string) {
		t.Helper()
		req := httptest.NewRequest(fiber.MethodGet, path, nil)
		if accept != "" {
			req.Header.Set(fiber.HeaderAccept, accept)
		}
		resp, err := app.Test(req)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		return resp.StatusCode, resp.Header.Get(fiber.HeaderContentType), string(body)
	}

	// / serves the Lite UI.
	status, contentType, body := get("/", "")
	require.Equal(t, fiber.StatusOK, status)
	require.Contains(t, contentType, "text/html")
	require.Contains(t, body, `<div id="root"></div>`)

	// Unknown SPA path falls back to the Lite index.
	status, _, body = get("/inbox/chats", "")
	require.Equal(t, fiber.StatusOK, status)
	require.Contains(t, body, `<div id="root"></div>`)

	// /gowa serves gowa-ui (no cached download in this test → fallback).
	status, contentType, body = get("/gowa", "")
	require.Equal(t, fiber.StatusOK, status)
	require.Contains(t, contentType, "text/html")
	require.Contains(t, body, "dashboard has not been downloaded yet")
	require.NotContains(t, body, `<div id="root"></div>`)

	// /api is unshadowed: an unknown API path is 404, never the SPA.
	status, _, body = get("/api/__lite_missing__", "")
	require.Equal(t, fiber.StatusNotFound, status)
	require.NotContains(t, body, `<div id="root"></div>`)

	// GOWA REST prefixes pass through (no route in this isolated app,
	// so 404 — in the real server the device group answers instead).
	for _, path := range []string{"/app/login", "/app/devices", "/ws", "/send/schedules"} {
		status, _, body = get(path, "application/json")
		require.Equal(t, fiber.StatusNotFound, status, path)
		require.NotContains(t, body, `<div id="root"></div>`, path)
	}

	// Exact /chats: browser navigation gets the SPA, API clients pass through.
	status, _, body = get("/chats", "text/html,application/xhtml+xml")
	require.Equal(t, fiber.StatusOK, status)
	require.Contains(t, body, `<div id="root"></div>`)
	status, _, body = get("/chats", "application/json")
	require.Equal(t, fiber.StatusNotFound, status)
	require.NotContains(t, body, `<div id="root"></div>`)
}

// TestLiteUIMountDisabled pins the UI-disabled behavior (spec D11): with
// AppUIEnabled=false the Lite UI is not mounted — `/` answers the
// original disabled JSON (not Lite HTML), `/gowa` answers the same JSON,
// and no SPA fallback exists for unknown paths.
func TestLiteUIMountDisabled(t *testing.T) {
	prevUI := config.AppUIEnabled
	prevUpdate := config.AppUIAutoUpdate
	prevBase := config.AppBasePath
	prevCache := config.PathUICache
	config.AppUIEnabled = false
	config.AppUIAutoUpdate = false
	config.AppBasePath = ""
	config.PathUICache = t.TempDir()
	t.Cleanup(func() {
		config.AppUIEnabled = prevUI
		config.AppUIAutoUpdate = prevUpdate
		config.AppBasePath = prevBase
		config.PathUICache = prevCache
	})

	app := fiber.New()
	registerStoredStatic(app)
	registerUIRoute(app, t.Context(), true)

	get := func(path string) (int, string, string) {
		t.Helper()
		resp, err := app.Test(httptest.NewRequest(fiber.MethodGet, path, nil))
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		return resp.StatusCode, resp.Header.Get(fiber.HeaderContentType), string(body)
	}

	for _, path := range []string{"/", "/gowa"} {
		status, contentType, body := get(path)
		require.Equal(t, fiber.StatusOK, status, path)
		require.Contains(t, contentType, "application/json", path)
		require.Contains(t, body, "UI disabled", path)
		require.NotContains(t, body, `<div id="root"></div>`, path)
	}

	// No Lite mount means no SPA fallback for unknown paths.
	status, _, body := get("/inbox")
	require.Equal(t, fiber.StatusNotFound, status)
	require.NotContains(t, body, `<div id="root"></div>`)
}
