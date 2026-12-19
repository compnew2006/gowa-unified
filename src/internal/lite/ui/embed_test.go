// Package ui serves the vendored Gowa-Lite frontend (built dist/) at /,
// with an SPA fallback for client-side routes.
package ui

import (
	"io"
	"net/http/httptest"
	"regexp"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/stretchr/testify/require"
)

func newLiteTestApp(t *testing.T, prefix string) *fiber.App {
	t.Helper()
	app := fiber.New()
	app.Use(Handler(prefix))
	return app
}

func mustGet(t *testing.T, app *fiber.App, path string) (int, string, string) {
	t.Helper()
	resp, err := app.Test(httptest.NewRequest(fiber.MethodGet, path, nil))
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, resp.Header.Get(fiber.HeaderContentType), string(body)
}

// TestLiteUIServesIndex is the PR1 acceptance test: GET / returns the Lite
// index.html (200 + text/html + the Lite root div marker).
func TestLiteUIServesIndex(t *testing.T) {
	app := newLiteTestApp(t, "")

	status, contentType, body := mustGet(t, app, "/")
	require.Equal(t, fiber.StatusOK, status)
	require.Contains(t, contentType, "text/html")
	require.Contains(t, body, `<div id="root"></div>`)
}

// TestLiteUIServesSPAFallback: an unknown client-side route serves
// index.html so the React router can take over.
func TestLiteUIServesSPAFallback(t *testing.T) {
	app := newLiteTestApp(t, "")

	for _, path := range []string{"/inbox", "/inbox/chats", "/settings/users"} {
		status, contentType, body := mustGet(t, app, path)
		require.Equal(t, fiber.StatusOK, status, path)
		require.Contains(t, contentType, "text/html", path)
		require.Contains(t, body, `<div id="root"></div>`, path)
	}
}

// TestLiteUIServesStaticAsset: a real file from dist/ is served with its
// own content type. The asset URL is read out of the served index.html so
// the test does not hardcode a hashed filename.
func TestLiteUIServesStaticAsset(t *testing.T) {
	app := newLiteTestApp(t, "")

	_, _, indexBody := mustGet(t, app, "/")
	assetRe := regexp.MustCompile(`/assets/[A-Za-z0-9_.\-]+\.css`)
	asset := assetRe.FindString(indexBody)
	require.NotEmpty(t, asset, "index.html must reference a /assets/*.css file")

	status, contentType, body := mustGet(t, app, asset)
	require.Equal(t, fiber.StatusOK, status, asset)
	require.Contains(t, contentType, "text/css", asset)
	require.NotEmpty(t, body, asset)
}

// TestLiteUIDoesNotCaptureReservedPaths: the handler must never swallow
// paths owned by other mounts — it calls Next() and the isolated app
// answers 404 (in the real server the owning route answers instead).
// The list covers the brief's mounts plus every GOWA REST first segment
// (the device-scoped group is registered after the Lite mount).
func TestLiteUIDoesNotCaptureReservedPaths(t *testing.T) {
	app := newLiteTestApp(t, "")

	for _, path := range []string{
		"/api/__lite_missing__",
		"/api/auth/status",
		"/api",
		"/health",
		"/gowa",
		"/gowa/",
		"/statics/media/pic.png",
		"/mcp",
		"/mcp/sse",
		"/app/login",
		"/app/devices",
		"/app/status",
		"/call",
		"/chat",
		"/group",
		"/labels",
		"/labels/123",
		"/message",
		"/newsletter",
		"/send/schedules",
		"/user",
		"/ws",
		"/chatwoot/sync",
		"/devices",
		"/devices/123/status",
	} {
		status, _, _ := mustGet(t, app, path)
		require.Equal(t, fiber.StatusNotFound, status, path)
	}
}

// TestLiteUIChatsCollision: exact GET /chats is shared with GOWA's
// ListChats API. A browser navigation (Accept: text/html) gets the SPA;
// an API client falls through to the API.
func TestLiteUIChatsCollision(t *testing.T) {
	app := newLiteTestApp(t, "")

	browser := httptest.NewRequest(fiber.MethodGet, "/chats", nil)
	browser.Header.Set(fiber.HeaderAccept, "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
	resp, err := app.Test(browser)
	require.NoError(t, err)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	_ = resp.Body.Close()
	require.Equal(t, fiber.StatusOK, resp.StatusCode)
	require.Contains(t, string(body), `<div id="root"></div>`)

	for _, accept := range []string{"application/json", "*/*", ""} {
		apiReq := httptest.NewRequest(fiber.MethodGet, "/chats", nil)
		if accept != "" {
			apiReq.Header.Set(fiber.HeaderAccept, accept)
		}
		apiResp, err := app.Test(apiReq)
		require.NoError(t, err)
		_ = apiResp.Body.Close()
		require.Equal(t, fiber.StatusNotFound, apiResp.StatusCode, "Accept: %q", accept)
	}
}

// TestLiteUIOnlyServesGetAndHead: non-GET/HEAD requests fall through so
// API mutations are never answered with the SPA.
func TestLiteUIOnlyServesGetAndHead(t *testing.T) {
	app := newLiteTestApp(t, "")

	resp, err := app.Test(httptest.NewRequest(fiber.MethodPost, "/inbox", nil))
	require.NoError(t, err)
	_ = resp.Body.Close()
	require.Equal(t, fiber.StatusNotFound, resp.StatusCode)
}

// TestLiteUIWithPrefix: under an AppBasePath the handler serves below the
// prefix and still passes reserved paths through.
func TestLiteUIWithPrefix(t *testing.T) {
	app := newLiteTestApp(t, "/base")

	status, contentType, body := mustGet(t, app, "/base/")
	require.Equal(t, fiber.StatusOK, status)
	require.Contains(t, contentType, "text/html")
	require.Contains(t, body, `<div id="root"></div>`)

	status, _, _ = mustGet(t, app, "/base/api/auth/status")
	require.Equal(t, fiber.StatusNotFound, status)

	// Outside the prefix the handler does nothing.
	status, _, _ = mustGet(t, app, "/other")
	require.Equal(t, fiber.StatusNotFound, status)
}
