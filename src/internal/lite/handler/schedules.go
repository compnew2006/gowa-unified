package handler

import (
	"encoding/json"
	"strconv"
	"strings"

	domainSend "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/send"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/gofiber/fiber/v3"
)

// Schedule routes (PR7): the Lite schedules + inbox-schedules
// surfaces (server/routes/schedules.ts, server/routes/inbox-schedules.ts).
// All behind RequireAuth (the shared authed group); permission checks
// (schedules:read/write/manage, PR9) apply per the inventory — GETs
// are schedules:read, POST creates are schedules:write, PATCH and
// :action are schedules:manage — and the service enforces Lite's
// ownership rule on manage actions.
//
// Envelopes mirror Lite: {code: "SUCCESS", message, results} — list
// results are {data, pagination}; create 201s with the GOWA create
// response; actions answer 200 with no results.

// RegisterScheduleRoutes mounts the 8 schedule routes on the Lite /api
// group (r): 4 device-scoped (schedules.ts) + 4 chat-scoped
// (inbox-schedules.ts).
func RegisterScheduleRoutes(r fiber.Router, svc *service.ScheduleService) {
	r = gated(r) // F-14: every route must declare its gate
	// --- device-scoped (schedules.ts) ---
	r.Get("/devices/:deviceId/schedules", service.RequirePermission("schedules", "read"), func(c fiber.Ctx) error {
		list, err := svc.ListDeviceSchedules(c.Context(), service.SessionUserFromLocals(c),
			decodedParam(c, "deviceId"), requestConnectionID(c), scheduleListFilter(c))
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": scheduleListResults(list)})
	})

	r.Post("/devices/:deviceId/schedules", service.RequirePermission("schedules", "write"), func(c fiber.Ctx) error {
		input, err := decodeScheduleBody(c)
		if err != nil {
			return writeError(c, err)
		}
		resp, err := svc.CreateDeviceSchedule(c.Context(), service.SessionUserFromLocals(c),
			decodedParam(c, "deviceId"), requestConnectionID(c), input, nil)
		if err != nil {
			return writeError(c, err)
		}
		return c.Status(fiber.StatusCreated).JSON(fiber.Map{
			"code": "SUCCESS", "message": "تمت جدولة الرسالة", "results": resp,
		})
	})

	r.Patch("/devices/:deviceId/schedules/:id", service.RequirePermission("schedules", "manage"), func(c fiber.Ctx) error {
		var body struct {
			ScheduledAt string `json:"scheduled_at"`
			Message     string `json:"message"`
		}
		if err := decodeJSON(c, &body); err != nil {
			return writeError(c, err)
		}
		resp, err := svc.RescheduleDeviceSchedule(c.Context(), service.SessionUserFromLocals(c),
			decodedParam(c, "deviceId"), requestConnectionID(c), decodedParam(c, "id"), body.ScheduledAt, body.Message)
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "تم تحديث الجدولة", "results": resp})
	})

	r.Post("/devices/:deviceId/schedules/:id/:action", service.RequirePermission("schedules", "manage"), func(c fiber.Ctx) error {
		if err := svc.ScheduleAction(c.Context(), service.SessionUserFromLocals(c),
			decodedParam(c, "deviceId"), requestConnectionID(c), decodedParam(c, "id"), decodedParam(c, "action")); err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "تم تحديث الجدولة"})
	})

	// --- chat-scoped (inbox-schedules.ts) ---
	r.Get("/unified/chats/:deviceId/:jid/schedules", service.RequirePermission("schedules", "read"), func(c fiber.Ctx) error {
		status := strings.TrimSpace(c.Query("status"))
		scanAll := c.Query("all_devices") == "1" || strings.EqualFold(strings.TrimSpace(c.Query("all_devices")), "true")
		list, err := svc.ListChatSchedules(c.Context(), service.SessionUserFromLocals(c),
			decodedParam(c, "deviceId"), decodedParam(c, "jid"), requestConnectionID(c), status, scanAll)
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": scheduleListResults(list)})
	})

	r.Post("/unified/chats/:deviceId/:jid/schedules", service.RequirePermission("schedules", "write"), func(c fiber.Ctx) error {
		input, media, err := decodeChatScheduleBody(c)
		if err != nil {
			return writeError(c, err)
		}
		resp, err := svc.CreateChatSchedule(c.Context(), service.SessionUserFromLocals(c),
			decodedParam(c, "deviceId"), decodedParam(c, "jid"), requestConnectionID(c), input, media)
		if err != nil {
			return writeError(c, err)
		}
		return c.Status(fiber.StatusCreated).JSON(fiber.Map{
			"code": "SUCCESS", "message": "تمت جدولة الرسالة", "results": resp,
		})
	})

	r.Patch("/unified/chats/:deviceId/:jid/schedules/:id", service.RequirePermission("schedules", "manage"), func(c fiber.Ctx) error {
		var body struct {
			ScheduledAt string `json:"scheduled_at"`
			Message     string `json:"message"`
		}
		if err := decodeJSON(c, &body); err != nil {
			return writeError(c, err)
		}
		resp, err := svc.RescheduleChatSchedule(c.Context(), service.SessionUserFromLocals(c),
			decodedParam(c, "deviceId"), decodedParam(c, "jid"), requestConnectionID(c), decodedParam(c, "id"), body.ScheduledAt, body.Message)
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "تم تحديث موعد الجدولة", "results": resp})
	})

	r.Post("/unified/chats/:deviceId/:jid/schedules/:id/:action", service.RequirePermission("schedules", "manage"), func(c fiber.Ctx) error {
		if err := svc.ChatScheduleAction(c.Context(), service.SessionUserFromLocals(c),
			decodedParam(c, "deviceId"), decodedParam(c, "jid"), requestConnectionID(c), decodedParam(c, "id"), decodedParam(c, "action")); err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "تم تحديث الجدولة"})
	})
}

// scheduleListFilter parses the list query params (Lite: limit default
// 25, clamped 1..100; offset default 0).
func scheduleListFilter(c fiber.Ctx) domainSend.ScheduleFilter {
	limit := 25
	if v := strings.TrimSpace(c.Query("limit")); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			limit = n
		}
	}
	offset := 0
	if v := strings.TrimSpace(c.Query("offset")); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			offset = n
		}
	}
	return domainSend.ScheduleFilter{
		Status:      strings.TrimSpace(c.Query("status")),
		Search:      strings.TrimSpace(c.Query("search")),
		MessageType: strings.TrimSpace(c.Query("message_type")),
		Limit:       limit,
		Offset:      offset,
	}
}

// scheduleBody is the JSON create body (Lite ScheduleInputBody).
type scheduleBody struct {
	Phone           string `json:"phone"`
	Message         string `json:"message"`
	ScheduledAt     string `json:"scheduled_at"`
	Timezone        string `json:"timezone"`
	Recurrence      string `json:"recurrence"`
	Weekdays        []int  `json:"weekdays"`
	DayOfMonth      int    `json:"day_of_month"`
	EndAt           string `json:"end_at"`
	OccurrenceLimit int    `json:"occurrence_limit"`
}

func (b scheduleBody) toInput() service.CreateScheduleInput {
	return service.CreateScheduleInput{
		Phone: b.Phone, Message: b.Message, ScheduledAt: b.ScheduledAt,
		Timezone: b.Timezone, Recurrence: b.Recurrence, Weekdays: b.Weekdays,
		DayOfMonth: b.DayOfMonth, EndAt: b.EndAt, OccurrenceLimit: b.OccurrenceLimit,
	}
}

// decodeScheduleBody parses a JSON schedule create body.
func decodeScheduleBody(c fiber.Ctx) (service.CreateScheduleInput, error) {
	var body scheduleBody
	if err := decodeJSON(c, &body); err != nil {
		return service.CreateScheduleInput{}, err
	}
	return body.toInput(), nil
}

// decodeChatScheduleBody parses a chat-drawer schedule create: JSON,
// or multipart/form-data with the file under `file` and the schedule
// fields as text (Lite inbox-schedules.ts parseScheduleUpload +
// normalizeScheduleBody). Multipart text fields arrive as strings;
// weekdays arrive as the JSON array the client built ("[1,3]").
func decodeChatScheduleBody(c fiber.Ctx) (service.CreateScheduleInput, *service.MediaScheduleUpload, error) {
	contentType := strings.ToLower(c.Get("Content-Type"))
	if !strings.HasPrefix(contentType, "multipart/form-data") {
		input, err := decodeScheduleBody(c)
		return input, nil, err
	}
	fh, err := c.FormFile("file")
	if err != nil || fh == nil {
		// No file: a text schedule posted as multipart.
		return scheduleFormInput(c), nil, nil
	}
	if fh.Size > service.MaxMediaUploadBytes {
		return service.CreateScheduleInput{}, nil, &service.PolicyError{
			Code: "PAYLOAD_TOO_LARGE", Status: fiber.StatusRequestEntityTooLarge,
			Msg: "حجم الملف يتجاوز الحد الأقصى المسموح به (20 ميجابايت)",
		}
	}
	input := scheduleFormInput(c)
	media := &service.MediaScheduleUpload{
		File:     fh,
		Filename: fh.Filename,
		MIMEType: mediaUploadMIME(c, fh),
		Caption:  input.Message,
	}
	return input, media, nil
}

// scheduleFormInput reads schedule fields from a multipart form.
func scheduleFormInput(c fiber.Ctx) service.CreateScheduleInput {
	dayOfMonth, _ := strconv.Atoi(strings.TrimSpace(c.FormValue("day_of_month")))
	occurrenceLimit, _ := strconv.Atoi(strings.TrimSpace(c.FormValue("occurrence_limit")))
	return service.CreateScheduleInput{
		Phone:           strings.TrimSpace(c.FormValue("phone")),
		Message:         strings.TrimSpace(c.FormValue("message")),
		ScheduledAt:     strings.TrimSpace(c.FormValue("scheduled_at")),
		Timezone:        strings.TrimSpace(c.FormValue("timezone")),
		Recurrence:      strings.TrimSpace(c.FormValue("recurrence")),
		Weekdays:        parseScheduleWeekdays(c.FormValue("weekdays")),
		DayOfMonth:      dayOfMonth,
		EndAt:           strings.TrimSpace(c.FormValue("end_at")),
		OccurrenceLimit: occurrenceLimit,
	}
}

// parseScheduleWeekdays parses the weekday list from a multipart text
// field: a JSON array ("[1,3]") or a comma list ("1,3").
func parseScheduleWeekdays(raw string) []int {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	var days []int
	if strings.HasPrefix(raw, "[") {
		var parsed []int
		if err := json.Unmarshal([]byte(raw), &parsed); err == nil {
			return parsed
		}
	}
	for _, part := range strings.Split(raw, ",") {
		if n, err := strconv.Atoi(strings.TrimSpace(part)); err == nil {
			days = append(days, n)
		}
	}
	return days
}

// scheduleListResults is the list envelope for both schedule
// surfaces, including the F-14 unified redaction signal
// (content_redacted + redaction_reason) when items were withheld.
func scheduleListResults(list service.ScheduleList) fiber.Map {
	results := fiber.Map{"data": list.Data, "pagination": list.Pagination}
	if list.ContentRedacted {
		results["content_redacted"] = true
		results["redaction_reason"] = list.RedactionReason
	}
	return results
}
