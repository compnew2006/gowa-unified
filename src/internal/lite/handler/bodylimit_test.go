package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/stretchr/testify/require"
)

// F-16: per-route body caps answer 413 past the cap and pass
// legitimate payloads (media class allows multi-MiB).
func TestBodyLimitFor(t *testing.T) {
	app := fiber.New(fiber.Config{BodyLimit: 100 << 20})
	ok := func(c fiber.Ctx) error { return c.SendString("ok") }
	app.Post("/json", bodyLimitFor("/api/auth/login"), ok)
	app.Post("/media", bodyLimitFor("/api/unified/chats/:deviceId/:jid/send-media"), ok)
	app.Post("/webhook", bodyLimitFor("/api/webhooks/gowa"), ok)

	post := func(path string, size int) int {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(strings.Repeat("x", size)))
		resp, err := app.Test(req)
		require.NoError(t, err)
		return resp.StatusCode
	}
	require.Equal(t, http.StatusOK, post("/json", 1024))
	require.Equal(t, http.StatusRequestEntityTooLarge, post("/json", bodyLimitDefault+1))
	require.Equal(t, http.StatusOK, post("/media", 2<<20))
	require.Equal(t, http.StatusRequestEntityTooLarge, post("/media", bodyLimitMedia+1))
	require.Equal(t, http.StatusOK, post("/webhook", 2<<20))
	require.Equal(t, http.StatusRequestEntityTooLarge, post("/webhook", bodyLimitWebhook+1))
}
