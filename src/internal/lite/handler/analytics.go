package handler

import (
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/gofiber/fiber/v3"
)

// Analytics routes (PR10): the Lite dashboard surface
// (server/routes/analytics.ts). Both behind RequireAuth (the shared
// authed group) + RequirePermission("analytics", "read") (PR9).
//
// Envelopes mirror Lite: {code: "SUCCESS", message, results}. The
// wire shapes are Lite's src/api/contracts/analytics.ts — camelCase,
// exactly as the vendored dashboard reads them (v.openChats,
// v.messagesReceivedToday, e.displayName, ...). An empty tenant
// answers 200 with zeros / an empty array, not an error.

// RegisterAnalyticsRoutes mounts the 2 analytics routes on the Lite
// /api group (r): GET /analytics/overview and GET /analytics/agents.
func RegisterAnalyticsRoutes(r fiber.Router, svc *service.AnalyticsService) {
	r = gated(r) // F-14: every route must declare its gate
	r.Get("/analytics/overview", service.RequirePermission("analytics", "read"), func(c fiber.Ctx) error {
		ov, err := svc.Overview(c.Context(), service.SessionUserFromLocals(c), time.Now())
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": toAnalyticsOverview(ov)})
	})

	r.Get("/analytics/agents", service.RequirePermission("analytics", "read"), func(c fiber.Ctx) error {
		rows, err := svc.Agents(c.Context(), service.SessionUserFromLocals(c), time.Now())
		if err != nil {
			return writeError(c, err)
		}
		return c.JSON(fiber.Map{"code": "SUCCESS", "message": "ok", "results": toAgentAnalyticsRows(rows)})
	})
}

// analyticsOverview is the wire shape (Lite AnalyticsOverview).
type analyticsOverview struct {
	Day                   string `json:"day"`
	OpenChats             int    `json:"openChats"`
	WaitingChats          int    `json:"waitingChats"`
	ClosedToday           int    `json:"closedToday"`
	MessagesReceivedToday int    `json:"messagesReceivedToday"`
	MessagesSentToday     int    `json:"messagesSentToday"`
}

func toAnalyticsOverview(ov *service.AnalyticsOverview) analyticsOverview {
	if ov == nil {
		return analyticsOverview{}
	}
	return analyticsOverview{
		Day: ov.Day, OpenChats: ov.OpenChats, WaitingChats: ov.WaitingChats,
		ClosedToday:           ov.ClosedToday,
		MessagesReceivedToday: ov.MessagesReceivedToday,
		MessagesSentToday:     ov.MessagesSentToday,
	}
}

// agentAnalyticsRow is the wire shape (Lite AgentAnalyticsRow).
type agentAnalyticsRow struct {
	UserID      int64  `json:"userId"`
	Username    string `json:"username"`
	DisplayName string `json:"displayName"`
	AssignedNow int    `json:"assignedNow"`
	ClosedToday int    `json:"closedToday"`
}

func toAgentAnalyticsRows(rows []service.AgentAnalyticsRow) []agentAnalyticsRow {
	out := make([]agentAnalyticsRow, 0, len(rows))
	for _, r := range rows {
		out = append(out, agentAnalyticsRow{
			UserID: r.UserID, Username: r.Username, DisplayName: r.DisplayName,
			AssignedNow: r.AssignedNow, ClosedToday: r.ClosedToday,
		})
	}
	return out
}
