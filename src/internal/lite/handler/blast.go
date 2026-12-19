package handler

import (
	"strconv"
	"strings"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/gofiber/fiber/v3"
)

// Restricted-Blast routes (migration 021), mounted from
// RegisterSendRoutes so cmd/rest.go (GOWA-owned, D30) is untouched.
// Every route is auth + blast permission gated (gate table), tenant
// comes from the session, cross-tenant ids answer 404, and device
// use carries the same grant parity as the send routes.

// blastCampaignResponse is the ONE public campaign contract
// (shared with the Lite UI): counts = {total, pending, sent,
// failed, skipped} — sending folds into pending, every skipped_*
// folds into skipped, total is the CSV row total. No
// total_count/excluded_count duplicates in the public surface.
func blastCampaignResponse(c *store.BlastCampaign) fiber.Map {
	skipped := c.Counts["skipped_optout"] + c.Counts["skipped_blocked"] +
		c.Counts["skipped_cap"] + c.Counts["skipped_cancelled"]
	counts := fiber.Map{
		"total":   c.TotalCount,
		"pending": c.Counts["pending"] + c.Counts["sending"],
		"sent":    c.Counts["sent"],
		"failed":  c.Counts["failed"],
		"skipped": skipped,
	}
	return fiber.Map{
		"id": c.ID, "name": c.Name, "device_id": c.DeviceID,
		"connection_id": c.ConnectionID, "message_template": c.Template,
		"status": c.Status, "interval_seconds": c.IntervalSeconds,
		"scheduled_at": formatTimePtr(c.ScheduledAt),
		"next_send_at": formatTimePtr(c.NextSendAt),
		"created_by":   c.CreatedBy,
		"counts":       counts,
		"created_at":   formatTime(c.CreatedAt), "updated_at": formatTime(c.UpdatedAt),
	}
}

func blastRecipientResponse(r *store.BlastRecipient) fiber.Map {
	return fiber.Map{
		"id": r.ID, "phone": r.Phone, "jid": r.JID, "status": r.Status,
		"opt_in_source": r.OptInSource, "opt_in_at": formatTime(r.OptInAt),
		"message_id": r.MessageID, "error": r.Error, "attempts": r.Attempts,
		"sent_at": formatTimePtr(r.SentAt),
	}
}

func blastPageParams(c fiber.Ctx) (limit, offset int) {
	limit, _ = strconv.Atoi(c.Query("limit"))
	offset, _ = strconv.Atoi(c.Query("offset"))
	return limit, offset
}

// blastListResponse is the ONE paged-list contract shared with the
// Lite UI (campaigns / opt-outs / opt-ins): the page and its
// pagination live inside results — {code, message,
// results:{data,total,limit,offset}} — never as siblings of results.
func blastListResponse(c fiber.Ctx, data []fiber.Map, total, limit, offset int) error {
	return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": fiber.Map{
		"data": data, "total": total, "limit": limit, "offset": offset,
	}})
}

// RegisterBlastRoutes mounts /api/blast/* on the authed group.
func RegisterBlastRoutes(r fiber.Router, svc *service.BlastService) {
	r = gated(r) // F-14: every route must declare its gate
	blast := r.Group("/blast")

	blast.Get("/status", service.RequirePermission("blast", "read"), func(c fiber.Ctx) error {
		status, err := svc.Status(c.Context(), service.SessionUserFromLocals(c))
		if err != nil {
			return writeError(c, err)
		}
		perDevice := make([]fiber.Map, 0, len(status.UsagePerDevice))
		for _, row := range status.UsagePerDevice {
			perDevice = append(perDevice, fiber.Map{
				"device_id": row.DeviceID, "used": row.ReservedCount,
			})
		}
		// ONE public status contract (shared with the Lite UI):
		// caps = {daily_per_device, daily_tenant,
		// max_recipients_per_campaign}, usage_today.tenant +
		// usage_today.per_device[].used, enabled + gate_locked.
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": fiber.Map{
			"enabled":     status.Enabled,
			"gate_locked": status.GateLocked,
			"caps": fiber.Map{
				"daily_per_device":            status.DailyCapPerDevice,
				"daily_tenant":                status.DailyCapTenant,
				"max_recipients_per_campaign": status.MaxRecipients,
			},
			"usage_today": fiber.Map{
				"date": status.UsageDate, "tenant": status.UsageTenant,
				"per_device": perDevice,
			},
			"min_interval_seconds": status.MinIntervalSeconds,
			"max_interval_seconds": status.MaxIntervalSeconds,
		}})
	})

	blast.Post("/preview", service.RequirePermission("blast", "write"), func(c fiber.Ctx) error {
		var body struct {
			DeviceID        string `json:"device_id"`
			ConnectionID    string `json:"connection_id"`
			MessageTemplate string `json:"message_template"`
			CSVText         string `json:"csv_text"`
		}
		if err := decodeJSON(c, &body); err != nil {
			return writeError(c, err)
		}
		preview, err := svc.Preview(c.Context(), service.SessionUserFromLocals(c),
			body.DeviceID, body.ConnectionID, body.MessageTemplate, body.CSVText)
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": fiber.Map{
			"blast_enabled":  preview.Enabled,
			"total_rows":     preview.TotalRows,
			"valid_count":    preview.ValidCount,
			"excluded_count": preview.ExcludedCount,
			"excluded":       preview.Excluded,
			"sample":         preview.Sample,
		}})
	})

	blast.Post("/campaigns", service.RequirePermission("blast", "write"), func(c fiber.Ctx) error {
		var body struct {
			Name            string `json:"name"`
			DeviceID        string `json:"device_id"`
			ConnectionID    string `json:"connection_id"`
			MessageTemplate string `json:"message_template"`
			CSVText         string `json:"csv_text"`
			ScheduledAt     string `json:"scheduled_at"`
			IntervalSeconds *int   `json:"interval_seconds"`
			IdempotencyKey  string `json:"idempotency_key"`
		}
		if err := decodeJSON(c, &body); err != nil {
			return writeError(c, err)
		}
		var scheduledAt *time.Time
		if strings.TrimSpace(body.ScheduledAt) != "" {
			t, err := time.Parse(time.RFC3339, strings.TrimSpace(body.ScheduledAt))
			if err != nil {
				return writeError(c, &service.ValidationError{Msg: "scheduled_at must be an RFC3339 timestamp"})
			}
			scheduledAt = &t
		}
		campaign, created, err := svc.CreateCampaign(c.Context(), service.SessionUserFromLocals(c),
			service.BlastCampaignInput{
				Name: body.Name, DeviceID: body.DeviceID, ConnectionID: body.ConnectionID,
				Template: body.MessageTemplate, CSVText: body.CSVText,
				ScheduledAt: scheduledAt, IntervalSeconds: body.IntervalSeconds,
				IdempotencyKey: body.IdempotencyKey,
			})
		if err != nil {
			return writeError(c, err)
		}
		status := fiber.StatusOK // idempotent replay
		if created {
			status = fiber.StatusCreated
		}
		return c.Status(status).JSON(fiber.Map{
			"code": "SUCCESS", "message": "ok", "results": blastCampaignResponse(campaign),
		})
	})

	blast.Get("/campaigns", service.RequirePermission("blast", "read"), func(c fiber.Ctx) error {
		limit, offset := blastPageParams(c)
		campaigns, total, err := svc.ListCampaigns(c.Context(), service.SessionUserFromLocals(c), limit, offset)
		if err != nil {
			return writeError(c, err)
		}
		out := make([]fiber.Map, 0, len(campaigns))
		for _, campaign := range campaigns {
			out = append(out, blastCampaignResponse(campaign))
		}
		return blastListResponse(c, out, total, limit, offset)
	})

	blast.Get("/campaigns/:id", service.RequirePermission("blast", "read"), func(c fiber.Ctx) error {
		limit, offset := blastPageParams(c)
		campaign, recipients, total, err := svc.GetCampaign(c.Context(), service.SessionUserFromLocals(c), c.Params("id"), limit, offset)
		if err != nil {
			return writeError(c, err)
		}
		out := make([]fiber.Map, 0, len(recipients))
		for _, recipient := range recipients {
			out = append(out, blastRecipientResponse(recipient))
		}
		resp := blastCampaignResponse(campaign)
		resp["recipients"] = out
		resp["recipients_total"] = total
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": resp})
	})

	blast.Post("/campaigns/:id/pause", service.RequirePermission("blast", "manage"), func(c fiber.Ctx) error {
		campaign, err := svc.PauseCampaign(c.Context(), service.SessionUserFromLocals(c), c.Params("id"))
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": blastCampaignResponse(campaign)})
	})
	blast.Post("/campaigns/:id/resume", service.RequirePermission("blast", "manage"), func(c fiber.Ctx) error {
		campaign, err := svc.ResumeCampaign(c.Context(), service.SessionUserFromLocals(c), c.Params("id"))
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": blastCampaignResponse(campaign)})
	})
	blast.Post("/campaigns/:id/cancel", service.RequirePermission("blast", "manage"), func(c fiber.Ctx) error {
		campaign, err := svc.CancelCampaign(c.Context(), service.SessionUserFromLocals(c), c.Params("id"))
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": blastCampaignResponse(campaign)})
	})

	blast.Get("/opt-outs", service.RequirePermission("blast", "read"), func(c fiber.Ctx) error {
		limit, offset := blastPageParams(c)
		rows, total, err := svc.ListOptOuts(c.Context(), service.SessionUserFromLocals(c), limit, offset)
		if err != nil {
			return writeError(c, err)
		}
		out := make([]fiber.Map, 0, len(rows))
		for _, row := range rows {
			out = append(out, fiber.Map{
				"phone": row.Phone, "source": row.Source, "keyword": row.Keyword,
				"reason": row.Reason, "created_at": formatTime(row.CreatedAt),
			})
		}
		return blastListResponse(c, out, total, limit, offset)
	})

	blast.Post("/opt-outs", service.RequirePermission("blast", "manage"), func(c fiber.Ctx) error {
		var body struct {
			Phone  string `json:"phone"`
			Reason string `json:"reason"`
		}
		if err := decodeJSON(c, &body); err != nil {
			return writeError(c, err)
		}
		row, created, err := svc.AddOptOut(c.Context(), service.SessionUserFromLocals(c), body.Phone, body.Reason)
		if err != nil {
			return writeError(c, err)
		}
		status := fiber.StatusOK
		if created {
			status = fiber.StatusCreated
		}
		return c.Status(status).JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": fiber.Map{
			"phone": row.Phone, "source": row.Source, "keyword": row.Keyword,
			"reason": row.Reason, "created_at": formatTime(row.CreatedAt),
		}})
	})

	blast.Delete("/opt-outs/:phone", service.RequirePermission("blast", "manage"), func(c fiber.Ctx) error {
		if err := svc.RemoveOptOut(c.Context(), service.SessionUserFromLocals(c), decodedParam(c, "phone")); err != nil {
			return writeError(c, err)
		}
		return c.SendStatus(fiber.StatusNoContent)
	})

	blast.Get("/opt-ins", service.RequirePermission("blast", "read"), func(c fiber.Ctx) error {
		limit, offset := blastPageParams(c)
		rows, total, err := svc.ListOptIns(c.Context(), service.SessionUserFromLocals(c), limit, offset)
		if err != nil {
			return writeError(c, err)
		}
		out := make([]fiber.Map, 0, len(rows))
		for _, row := range rows {
			out = append(out, fiber.Map{
				"phone": row.Phone, "source": row.Source,
				"opted_in_at": formatTime(row.OptedInAt), "recorded_by": row.RecordedBy,
			})
		}
		return blastListResponse(c, out, total, limit, offset)
	})
}
