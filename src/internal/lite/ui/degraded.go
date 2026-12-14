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
// itself is GOWA-owned (rest.go) and cannot reflect Lite state
// without a D30 exception — recorded in the ledger.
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
