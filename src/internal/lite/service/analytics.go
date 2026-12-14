package service

import (
	"context"
	"sort"
	"strings"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
)

// Analytics (PR10): Lite's dashboard numbers (Gowa-Lite @ 0814ff8,
// server/services/analytics-service.ts +
// server/db/analytics-repo.ts + shared/analytics.ts +
// src/api/contracts/analytics.ts), computed on demand from existing
// data — no cache, no new table, no new data collection.
//
// Sources (one clear source per number, Lite's rule):
// - open / waiting chats + closed today + per-agent assigned/closed:
//   chat_assignments / chat_lifecycle_events — see DG-1 below.
// - messages received/sent today: cached_messages inside the Riyadh
//   day by is_from_me. Revoked messages are excluded; messages
//   without a timestamp are never counted.
// - per-agent "messages sent today" is NOT a Lite figure (Lite never
//   records which user sent a message) — dropped, not invented.
//
// DG-1 — CLOSED by PR12 (lifecycle): chat_assignments and
// chat_lifecycle_events exist (migration 010), so openChats,
// waitingChats, closedToday, assignedNow and per-agent closedToday
// are computed from them (Lite server/db/analytics-repo.ts).
// Counts are tenant-scoped and pair-scoped exactly like the
// message counts below.
//
// Tenancy (spec D13–D20): every count is scoped to the caller's
// tenant; a super-admin owns no tenant, so its overview is zeros and
// its agent list is empty (same fail-closed rule as CannedService —
// over HTTP the super-admin never reaches here anyway: R20 denies it
// at the RequirePermission gate with 403). Device-restricted callers
// (Lite Task 1.6/S8) see only their allowed (connection, device)
// pairs, and on Agents only their own row.

// AnalyticsService serves Lite analytics for one tenant.
type AnalyticsService struct {
	st *store.Store
}

// NewAnalyticsService builds the service.
func NewAnalyticsService(st *store.Store) *AnalyticsService {
	return &AnalyticsService{st: st}
}

// AnalyticsOverview is the dashboard day summary (Lite
// AnalyticsOverview — wire shape is camelCase, see handler).
type AnalyticsOverview struct {
	Day                   string
	OpenChats             int
	WaitingChats          int
	ClosedToday           int
	MessagesReceivedToday int
	MessagesSentToday     int
}

// AgentAnalyticsRow is one row of the per-agent table (Lite
// AgentAnalyticsRow).
type AgentAnalyticsRow struct {
	UserID      int64
	Username    string
	DisplayName string
	AssignedNow int
	ClosedToday int
}

// riyadhLocation is Asia/Riyadh as a fixed UTC+3 zone. Riyadh has no
// daylight saving, so a fixed offset is exact (Lite computes the
// offset through Intl for the same fixed result).
var riyadhLocation = time.FixedZone("Asia/Riyadh", 3*3600)

// RiyadhDayBounds returns the Riyadh calendar date (YYYY-MM-DD) and
// the [startMs, endMs) window of that day in unix milliseconds
// (Lite shared/analytics.ts getRiyadhDayBounds).
func RiyadhDayBounds(now time.Time) (day string, startMs, endMs int64) {
	local := now.In(riyadhLocation)
	y, m, d := local.Date()
	start := time.Date(y, m, d, 0, 0, 0, 0, riyadhLocation)
	startMs = start.UnixMilli()
	return start.Format("2006-01-02"), startMs, startMs + 24*60*60*1000
}

// analyticsPairs resolves the caller's device-pair filter (Lite
// pairsForUser): nil = unrestricted (empty grant), otherwise the
// parsed, deduped (connection, device) pairs — a bare pair counts
// the device on any connection, a scoped pair exactly its own
// (devicePairClause, grant parity PR-D). A nil actor never reaches
// here as unrestricted: Overview/Agents fail it closed first.
func analyticsPairs(user *store.SessionUser) []store.DeviceAccessPair {
	if user == nil || len(user.AllowedDevicePairs) == 0 {
		return nil
	}
	return store.NormalizeDeviceAccessEntries(user.AllowedDevicePairs)
}

// Overview returns the caller's tenant's dashboard numbers for the
// Riyadh day containing now. A super-admin's overview is zeros (it
// owns no tenant).
func (s *AnalyticsService) Overview(ctx context.Context, user *store.SessionUser, now time.Time) (*AnalyticsOverview, error) {
	tenantID, isSuper, err := TenantFromSession(ctx)
	if err != nil {
		return nil, err
	}
	day, startMs, endMs := RiyadhDayBounds(now)
	ov := &AnalyticsOverview{Day: day}
	// Grant parity PR-D: nil actor fails closed to zeros, never the
	// tenant's numbers (empty grant stays unrestricted).
	if isSuper || user == nil {
		return ov, nil
	}
	pairs := analyticsPairs(user)
	received, err := s.st.CountCachedMessagesByDay(ctx, tenantID, pairs, false, startMs, endMs)
	if err != nil {
		return nil, err
	}
	sent, err := s.st.CountCachedMessagesByDay(ctx, tenantID, pairs, true, startMs, endMs)
	if err != nil {
		return nil, err
	}
	ov.MessagesReceivedToday = received
	ov.MessagesSentToday = sent
	// DG-1 (PR12): open/waiting/closed from the lifecycle tables.
	open, err := s.st.CountOpenChats(ctx, tenantID, pairs)
	if err != nil {
		return nil, err
	}
	waiting, err := s.st.CountWaitingChats(ctx, tenantID, pairs)
	if err != nil {
		return nil, err
	}
	closed, err := s.st.CountClosedChatsToday(ctx, tenantID, pairs, startMs, endMs)
	if err != nil {
		return nil, err
	}
	ov.OpenChats = open
	ov.WaitingChats = waiting
	ov.ClosedToday = closed
	return ov, nil
}

// Agents returns one row per active non-admin user of the caller's
// tenant, sorted by display name then username (Lite sorts with an
// Arabic locale; Go sorts by byte order — the same order for plain
// Arabic names, noted as a deviation for locale edge cases). A
// device-restricted caller sees only their own row. A super-admin's
// list is empty (it owns no tenant). The now parameter is the Riyadh
// day for per-agent closedToday (DG-1, wired by PR12).
func (s *AnalyticsService) Agents(ctx context.Context, user *store.SessionUser, now time.Time) ([]AgentAnalyticsRow, error) {
	tenantID, isSuper, err := TenantFromSession(ctx)
	if err != nil {
		return nil, err
	}
	if isSuper || user == nil {
		return []AgentAnalyticsRow{}, nil
	}
	users, err := s.st.ListUsersByTenant(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	pairs := analyticsPairs(user)
	restricted := len(pairs) > 0
	_, startMs, endMs := RiyadhDayBounds(now)
	// DG-1 (PR12): per-agent assigned-now and closed-today from the
	// lifecycle tables (Lite listAssignedChatCountsByUser /
	// listClosedChatCountsByActor).
	assignedRows, err := s.st.ListAssignedChatCountsByUser(ctx, tenantID, pairs)
	if err != nil {
		return nil, err
	}
	closedRows, err := s.st.ListClosedChatCountsByActor(ctx, tenantID, pairs, startMs, endMs)
	if err != nil {
		return nil, err
	}
	assignedByUser := map[int64]int{}
	for _, r := range assignedRows {
		assignedByUser[r.AssignedUserID] = r.N
	}
	closedByUser := map[int64]int{}
	for _, r := range closedRows {
		closedByUser[r.ActorUserID] = r.N
	}
	rows := make([]AgentAnalyticsRow, 0, len(users))
	for _, u := range users {
		// Lite: admins never appear, inactive users never appear.
		if u.Role == "admin" || !u.IsActive {
			continue
		}
		// Lite S8: a device-restricted caller sees only their own row.
		if restricted && (user == nil || user.User == nil || u.ID != user.User.ID) {
			continue
		}
		rows = append(rows, AgentAnalyticsRow{
			UserID: u.ID, Username: u.Username, DisplayName: u.DisplayName,
			AssignedNow: assignedByUser[u.ID], ClosedToday: closedByUser[u.ID],
		})
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if c := strings.Compare(rows[i].DisplayName, rows[j].DisplayName); c != 0 {
			return c < 0
		}
		return strings.Compare(rows[i].Username, rows[j].Username) < 0
	})
	return rows, nil
}
