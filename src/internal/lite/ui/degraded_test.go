package ui

import (
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/stretchr/testify/require"
)

// F-17: a Lite init failure serves an explicit 503 degraded page
// for SPA paths instead of the app shell; reserved prefixes still
// fall through, and recovery restores the shell.
func TestLiteUIDegradedWhenUnavailable(t *testing.T) {
	MarkLiteUnavailable("lite store: integrity check failed")
	t.Cleanup(MarkLiteAvailable)
	app := newLiteTestApp(t, "")

	status, _, body := mustGet(t, app, "/")
	require.Equal(t, fiber.StatusServiceUnavailable, status)
	require.Contains(t, body, "Wasla is unavailable")
	require.NotContains(t, body, `<div id="root"></div>`)

	status, _, _ = mustGet(t, app, "/chats")
	require.Equal(t, fiber.StatusServiceUnavailable, status)

	MarkLiteAvailable()
	status, _, body = mustGet(t, app, "/")
	require.Equal(t, fiber.StatusOK, status)
	require.Contains(t, body, `<div id="root"></div>`)
}

// HealthResponse: only enabled-but-degraded Lite changes /health;
// healthy Lite and GOWA-only keep the historical pair byte-identical.
func TestHealthResponse(t *testing.T) {
	MarkLiteAvailable()
	status, body := HealthResponse(true)
	require.Equal(t, fiber.StatusOK, status)
	require.Equal(t, "OK", body)
	status, body = HealthResponse(false)
	require.Equal(t, fiber.StatusServiceUnavailable, status)
	require.Equal(t, "Service Unavailable", body)

	MarkLiteUnavailable("boom")
	t.Cleanup(MarkLiteAvailable)
	status, body = HealthResponse(true)
	require.Equal(t, fiber.StatusServiceUnavailable, status)
	require.Equal(t, "Service Unavailable (lite degraded)", body)
	status, body = HealthResponse(false)
	require.Equal(t, fiber.StatusServiceUnavailable, status)
	require.Equal(t, "Service Unavailable (lite degraded)", body)
}
