package handler

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"strings"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/gofiber/fiber/v3"
)

// Webhook routes (PR6): the GOWA → Lite webhook receiver (Lite
// server/routes/gowa-webhook.ts). PUBLIC — no RequireAuth: the
// HMAC-SHA256 signature over the raw body IS the authentication, and
// it is verified BEFORE the body is parsed. The GOWA_WEBHOOK_SECRET
// env var is never a fallback; only the connection's stored secret
// verifies.
func RegisterWebhookRoutes(r fiber.Router, ingest *service.EventIngest, gateways *service.GatewayService) {
	r = gated(r) // F-14: every route must declare its gate
	r.Post("/webhooks/gowa", func(c fiber.Ctx) error {
		return handleGowaWebhook(c, ingest, gateways, "")
	})
	r.Post("/webhooks/gowa/:connectionId", func(c fiber.Ctx) error {
		return handleGowaWebhook(c, ingest, gateways, c.Params("connectionId"))
	})
}

// webhookEventCodes are the GOWA envelope codes this receiver maps
// (docs/webhook-payload.md). Anything else is acknowledged with 204,
// like Lite.
var webhookEventCodes = map[string]bool{
	"message": true, "message.edited": true, "message.deleted": true,
	"message.revoked": true, "message.reaction": true,
	"device.logged_out": true, "device.temporary_ban": true,
	"device.reachout_timelock": true,
}

func handleGowaWebhook(c fiber.Ctx, ingest *service.EventIngest, gateways *service.GatewayService, connectionID string) error {
	// Resolve the verifying secret first: per-connection for the
	// scoped route, first enabled connection for the legacy route.
	var secret string
	var err error
	if connectionID != "" {
		secret, err = gateways.WebhookSecretForConnection(c.Context(), connectionID)
		if errors.Is(err, store.ErrNotFound) {
			return c.Status(fiber.StatusNotFound).JSON(fiber.Map{
				"code": "CONNECTION_NOT_FOUND", "message": "connection not found",
			})
		}
		if err != nil {
			return writeError(c, err)
		}
	} else {
		// M4: the legacy route resolves to THE first enabled
		// connection — its id is stamped on ingest and its stored
		// secret verifies (empty secret → 401 WEBHOOK_DISABLED
		// below, never a later connection's secret).
		connectionID, secret, err = gateways.FirstEnabledConnection(c.Context())
		if err != nil {
			return writeError(c, err)
		}
	}
	if strings.TrimSpace(secret) == "" {
		// No stored secret: the webhook is disabled, never a
		// misleading 404 (Lite gowa-webhook.ts).
		return c.Status(fiber.StatusUnauthorized).JSON(fiber.Map{
			"code": "WEBHOOK_DISABLED", "message": "webhook is disabled for this connection",
		})
	}
	// Verify the signature over the RAW body, before parsing.
	if !verifyWebhookSignature(secret, c.Body(), c.Get("X-Hub-Signature-256")) {
		return c.Status(fiber.StatusUnauthorized).JSON(fiber.Map{
			"code": "INVALID_SIGNATURE", "message": "invalid webhook signature",
		})
	}
	var env service.GowaWebhookEnvelope
	if err := json.Unmarshal(c.Body(), &env); err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{
			"code": "INVALID_WEBHOOK_PAYLOAD", "message": "invalid webhook payload",
		})
	}
	// Strip payload.raw immediately after decoding, before any
	// storage, logging or WS broadcast: upstream's opt-in raw
	// payload carries media keys/messageSecret for all devices with
	// no tenant isolation, and must never reach Lite even if an
	// operator enables WHATSAPP_WEBHOOK_INCLUDE_RAW by mistake.
	env.StripRawPayload()
	if strings.TrimSpace(env.Event) == "" ||
		env.CanonicalDeviceID() == "" {
		return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{
			"code": "INVALID_WEBHOOK_PAYLOAD", "message": "webhook payload requires an event and a device_id",
		})
	}
	if !webhookEventCodes[strings.ToLower(strings.TrimSpace(env.Event))] {
		return c.SendStatus(fiber.StatusNoContent)
	}
	if err := ingest.IngestWebhook(c.Context(), connectionID, env); err != nil {
		if errors.Is(err, service.ErrWebhookMalformed) {
			return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{
				"code": "INVALID_WEBHOOK_PAYLOAD", "message": "invalid webhook payload",
			})
		}
		// Transient persist/store failure (L-29): answer 503 so the
		// gateway redelivers — it retries only non-2xx, so a 200
		// here would lose the event. Permanent drops (unknown or
		// cross-tenant device, duplicate, tombstone) return nil
		// from IngestWebhook and are acknowledged below; redelivery
		// is safe via the L-03 claim rollback + fingerprint dedup.
		log.Printf("lite webhook: ingest failed for event %s: %v", env.Event, err)
		return c.Status(fiber.StatusServiceUnavailable).JSON(fiber.Map{
			"code": "INGEST_UNAVAILABLE", "message": "ingest temporarily unavailable, retry delivery",
		})
	}
	return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok"})
}

// verifyWebhookSignature checks X-Hub-Signature-256 ("sha256=<hex>")
// against the HMAC-SHA256 of the raw body, in constant time.
func verifyWebhookSignature(secret string, body []byte, sig string) bool {
	if !strings.HasPrefix(sig, "sha256=") {
		return false
	}
	want, err := hex.DecodeString(strings.TrimPrefix(sig, "sha256="))
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return hmac.Equal(mac.Sum(nil), want)
}
