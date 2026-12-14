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
