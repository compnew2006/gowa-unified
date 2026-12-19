package handler

import (
	"strings"

	"github.com/gofiber/fiber/v3"
)

// Per-route request-body caps (F-16). The app-wide Fiber BodyLimit is
// the GOWA video ceiling (100MB, cmd/rest.go — GOWA-owned, D30), so
// without this every Lite JSON route accepted a 100MB body: memory
// and JSON-parse cost proportional to whatever an authenticated (or,
// on public/webhook routes, unauthenticated) caller chose to send.
// The gated router prepends bodyLimitFor(pattern) to every Lite
// route, so a new route is capped by default.
//
// Caps are sized to the largest legitimate payload per route class,
// not to the media ceiling:
//   - default 1 MiB: every JSON body (bulk lifecycle is capped at
//     100 items in the service; text/canned/schedule bodies are
//     kilobytes).
//   - webhook 4 MiB: GOWA envelopes carry metadata and message text,
//     never media bytes (docs/webhook-payload.md).
//   - group photo / avatar 8 MiB: a 5 MiB image as base64 JSON is
//     ~6.7 MiB, or 5 MiB multipart plus fields.
//   - send-media / chat schedule 22 MiB: the 20 MiB media file cap
//     (service.MaxMediaUploadBytes) plus multipart fields.
//
// The check reads len(c.Body()) — the actual (decompressed) body
// Fiber already holds — so chunked and compressed bodies cannot
// slip past a Content-Length check. It bounds parse/allocation work
// in Lite handlers; the app-wide 100MB transport ceiling itself is
// GOWA-owned (rest.go) and unchanged.
const (
	bodyLimitDefault = 1 << 20
	bodyLimitWebhook = 4 << 20
	bodyLimitImage   = 8 << 20
	bodyLimitMedia   = 22 << 20
	// Blast preview/campaign bodies carry csv_text (capped at
	// 1 MiB in the service) plus JSON overhead.
	bodyLimitBlast = 2 << 20
)

func bodyLimitFor(pattern string) fiber.Handler {
	limit := bodyLimitDefault
	switch {
	case strings.HasPrefix(pattern, "/api/blast/"):
		limit = bodyLimitBlast
	case strings.HasPrefix(pattern, "/api/webhooks/"):
		limit = bodyLimitWebhook
	case strings.HasSuffix(pattern, "/groups/photo"),
		strings.HasSuffix(pattern, "/user/avatar"):
		limit = bodyLimitImage
	case strings.HasSuffix(pattern, "/send-media"),
		strings.Contains(pattern, "/:jid/schedules"):
		limit = bodyLimitMedia
	}
	return func(c fiber.Ctx) error {
		if len(c.Body()) > limit {
			return c.Status(fiber.StatusRequestEntityTooLarge).JSON(fiber.Map{
				"code":    "PAYLOAD_TOO_LARGE",
				"message": "request body too large",
			})
		}
		return c.Next()
	}
}
