package ui

import (
	"log"
	"sync/atomic"

	"github.com/gofiber/fiber/v3"
)

// Lite availability state (F-17). When the Lite store fails to open
// at boot (corrupt DB, missing settings key), cmd/rest.go logs a
// warning and keeps the GOWA device surface up without the Lite
// /api group (spec D11) — but the vendored UI was still served and
// /health stayed green, so a total Lite outage looked like a
// network/UI glitch. The store now marks this state on open
// failure/success and the UI handler answers SPA paths with an
// explicit 503 degraded page instead of the app shell. /health
// reflects this state too via HealthResponse below — the minimal
// seam in GOWA-owned rest.go is an owner-approved D30 exception
// (2026-12-14).
var liteUnavailable atomic.Pointer[string]

// MarkLiteUnavailable records a Lite init failure; the UI handler
// serves the degraded page until MarkLiteAvailable.
func MarkLiteUnavailable(reason string) {
	liteUnavailable.Store(&reason)
	log.Printf("lite: UNAVAILABLE — %s (Lite UI serves a degraded page; /api is not mounted; GOWA device surface unaffected)", reason)
}

// MarkLiteAvailable clears the degraded state (successful store open).
func MarkLiteAvailable() {
	liteUnavailable.Store(nil)
}

// LiteUnavailableReason returns the recorded init failure, or ""
// when Lite is available.
func LiteUnavailableReason() string {
	if p := liteUnavailable.Load(); p != nil {
		return *p
	}
	return ""
}

func serveDegraded(c fiber.Ctx) error {
	c.Set(fiber.HeaderContentType, "text/html; charset=utf-8")
	c.Set(fiber.HeaderCacheControl, "no-store")
	return c.Status(fiber.StatusServiceUnavailable).SendString(`<!DOCTYPE html>
<html lang="en"><head><meta charset="utf-8"><title>Wasla unavailable</title></head>
<body style="font-family:system-ui,sans-serif;margin:4rem auto;max-width:34rem;padding:0 1rem">
<h1>Wasla is unavailable</h1>
<p>The Lite service failed to start (database or settings-key problem).
The WhatsApp device surface may still be running, but the inbox,
users and tenants are offline. Check the server log for
<code>lite: UNAVAILABLE</code>, fix the cause, and restart.</p>
<p dir="rtl" lang="ar">خدمة Wasla متوقفة: فشل تشغيل قاعدة بيانات Lite أو مفتاح الإعدادات.
راجع سجل الخادم وابحث عن <code>lite: UNAVAILABLE</code> ثم أصلح السبب وأعد التشغيل.</p>
</body></html>`)
}

// HealthResponse is the Lite half of GET /health (owner-approved
// D30 exception, 2026-12-14): the GOWA-owned handler in cmd/rest.go
// passes its own device-manager verdict and sends what this returns.
// Backward-compatible shape: healthy Lite (or Lite never enabled —
// the degraded state is only set when init was attempted and failed)
// keeps the exact historical 200 "OK" / 503 "Service Unavailable"
// pair, so GOWA-only deployments and existing probes see no change.
// Only enabled-but-degraded Lite changes the answer: 503 with a body
// naming Lite, so a probe or operator can tell a Lite outage from a
// device-surface outage. The failure reason stays in the log
// (lite: UNAVAILABLE), not in this public response.
func HealthResponse(gowaHealthy bool) (status int, body string) {
	if LiteUnavailableReason() != "" {
		return fiber.StatusServiceUnavailable, "Service Unavailable (lite degraded)"
	}
	if gowaHealthy {
		return fiber.StatusOK, "OK"
	}
	return fiber.StatusServiceUnavailable, "Service Unavailable"
}
