package service

import (
	"context"
	"errors"
	"math"
	"strings"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/jobs"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/ws"
)

// Daily reset (Lite server/routes/account.ts daily-reset routes +
// server/services/chat-daily-reset.ts): per-device settings for the
// nightly unassign of open 1:1 chats, plus a manual run-now. These
// routes were never implemented in Go — the table existed
// schema-only since PR13 — so the accounts tab's «إعادة المسندة
// يومياً» panel fell through to the admin group / 404 and rendered
// its localized load error.
//
// Hosted on LifecycleService (it already holds the store, the
// device resolver and the WS hub, and the reset writes lifecycle
// events), registered from RegisterLifecycleRoutes — zero
// GOWA-owned file changes, the PR #117 pattern. The scheduler job
// (jobs.DailyResetJob) starts/stops with StartRatingRetry, the
// existing lite-owned lifecycle the boot wiring already drives.

// DailyResetInput is the PUT body (Lite dailyResetSettingsSchema):
// enabled and reset_hour are required (pointers, so a missing field
// is a validation error, not a silent zero), timezone optional
// defaulting to "" (server-local).
type DailyResetInput struct {
	Enabled   *bool    `json:"enabled"`
	ResetHour *float64 `json:"reset_hour"`
	Timezone  *string  `json:"timezone"`
}

// validateDailyResetInput applies Lite's dailyResetSettingsSchema
// (validation/schemas.ts:224-236) + the repo's IANA check, with
// Lite's Arabic messages.
func validateDailyResetInput(in DailyResetInput) (enabled bool, resetHour int, timezone string, err error) {
	if in.Enabled == nil {
		return false, 0, "", &ValidationError{Msg: "حالة التفعيل مطلوبة"}
	}
	if in.ResetHour == nil {
		return false, 0, "", &ValidationError{Msg: "ساعة إعادة التعيين مطلوبة"}
	}
	if *in.ResetHour != math.Trunc(*in.ResetHour) {
		return false, 0, "", &ValidationError{Msg: "ساعة إعادة التعيين يجب أن تكون رقمًا صحيحًا"}
	}
	resetHour = int(*in.ResetHour)
	if resetHour < 0 || resetHour > 23 {
		return false, 0, "", &ValidationError{Msg: "ساعة إعادة التعيين يجب أن تكون بين 0 و 23"}
	}
	if in.Timezone != nil {
		timezone = strings.TrimSpace(*in.Timezone)
	}
	if len([]rune(timezone)) > 100 {
		return false, 0, "", &ValidationError{Msg: "اسم المنطقة الزمنية طويل جدًا"}
	}
	if !store.ValidIANATimezone(timezone) {
		return false, 0, "", &ValidationError{Msg: "المنطقة الزمنية غير صالحة"}
	}
	return *in.Enabled, resetHour, timezone, nil
}

// resolveDailyResetDevice resolves the (connection, device) pair for
// a daily-reset call: tenant-scoped (cross-tenant → 404 NOT_FOUND),
// embedded connection_id "" + remote, rows keyed by the resolved
// pair (Lite resolveOwnedDeviceConnection). After tenancy, the
// actor's device allow-list is asserted (Lite assertDeviceAccess on
// all three account.ts daily-reset routes): a restricted user whose
// grant does not cover the resolved pair gets 403 DEVICE_FORBIDDEN,
// so accounts:read/write alone never reaches another account's
// settings or run-now. Tenancy first (404) before grant (403) — see
// assertDeviceGrant.
func (s *LifecycleService) resolveDailyResetDevice(ctx context.Context, actor *store.SessionUser, deviceID, connectionID string) (tenantID, connID, storageID string, err error) {
	tenantID, err = s.tenantForLifecycle(ctx)
	if err != nil {
		return "", "", "", err
	}
	if strings.TrimSpace(deviceID) == "" {
		return "", "", "", &ValidationError{Msg: "معرّف الحساب مطلوب"}
	}
	target, err := s.resolveLifecycleDevice(ctx, deviceID, connectionID)
	if err != nil {
		return "", "", "", err
	}
	if err := assertDeviceGrant(actor, target.ConnectionID, target.StorageID); err != nil {
		return "", "", "", err
	}
	return tenantID, target.ConnectionID, target.StorageID, nil
}

// GetDailyResetSettings returns one device's settings (Lite
// getDailyResetSettings): the defaults (disabled, hour 2, timezone
// "") for a device with no saved row.
func (s *LifecycleService) GetDailyResetSettings(ctx context.Context, actor *store.SessionUser, deviceID, connectionID string) (*store.DailyResetSettings, error) {
	tenantID, connID, storageID, err := s.resolveDailyResetDevice(ctx, actor, deviceID, connectionID)
	if err != nil {
		return nil, err
	}
	settings, err := s.st.GetDailyResetSettings(ctx, tenantID, connID, storageID)
	if errors.Is(err, store.ErrNotFound) {
		return store.DefaultDailyResetSettings(connID, storageID), nil
	}
	if err != nil {
		return nil, err
	}
	return settings, nil
}

// UpdateDailyResetSettings saves the settings (Lite
// updateDailyResetSettings, schedule-change last_run_date
// adjustment in the store).
func (s *LifecycleService) UpdateDailyResetSettings(ctx context.Context, actor *store.SessionUser, deviceID, connectionID string, in DailyResetInput) (*store.DailyResetSettings, error) {
	tenantID, connID, storageID, err := s.resolveDailyResetDevice(ctx, actor, deviceID, connectionID)
	if err != nil {
		return nil, err
	}
	enabled, resetHour, timezone, err := validateDailyResetInput(in)
	if err != nil {
		return nil, err
	}
	return s.st.UpdateDailyResetSettings(ctx, tenantID, connID, storageID,
		enabled, resetHour, timezone, time.Now())
}

// RunDailyResetNow runs the reset immediately (Lite
// resetAssignedChatsForDevice trigger 'manual'): open assigned 1:1
// chats go back to pending, released events are written, and a
// tenant-scoped CHAT_DAILY_RESET is broadcast when anything moved.
func (s *LifecycleService) RunDailyResetNow(ctx context.Context, actor *store.SessionUser, deviceID, connectionID string) (*store.DailyResetResult, error) {
	tenantID, connID, storageID, err := s.resolveDailyResetDevice(ctx, actor, deviceID, connectionID)
	if err != nil {
		return nil, err
	}
	var actorID *int64
	actorName := "System"
	if actor != nil && actor.User != nil {
		actorID = &actor.User.ID
		actorName = actor.User.DisplayName
	}
	result, err := s.st.ResetAssignedChatsForDevice(ctx, tenantID, connID, storageID,
		actorID, actorName, "manual", time.Now(), "")
	if err != nil {
		return nil, err
	}
	if result != nil && result.ResetCount > 0 {
		s.broadcastDailyReset(tenantID, result)
	}
	return result, nil
}

// broadcastDailyReset fans the CHAT_DAILY_RESET frame out to the
// owning tenant only (Lite buildDailyResetWsPayload: message
// manual_reset | daily_reset, connection_id omitted when embedded).
func (s *LifecycleService) broadcastDailyReset(tenantID string, result *store.DailyResetResult) {
	message := "daily_reset"
	if result.Trigger == "manual" {
		message = "manual_reset"
	}
	s.broadcast(tenantID, ws.WsEvent{
		Code:         "CHAT_DAILY_RESET",
		Message:      message,
		Result:       result,
		DeviceID:     result.DeviceID,
		ConnectionID: result.ConnectionID,
	})
}

// startDailyResetJob builds + starts the scheduler job over this
// service's store and hub. Called from StartRatingRetry so the job
// shares the existing lite-owned start/stop lifecycle (the boot
// wiring in cmd/rest.go already drives it; no GOWA-owned change).
func (s *LifecycleService) startDailyResetJob(ctx context.Context) func() {
	job := jobs.NewDailyResetJob(s.st, s.broadcastDailyReset)
	return job.Start(ctx)
}
