// PR13 (business hours) service tests — RED first: BusinessHoursService,
// the migration-011 tables and the store methods do not exist yet.
//
// Behaviour oracle: Gowa-Lite @ 0814ff8,
// server/routes/business-hours.ts, server/services/business-hours-service.ts,
// server/db/business-hours-repo.ts, shared/business-hours.ts,
// server/ws-bridge/upstream-relay.ts (enforcement point),
// server/db/schema.ts:494-657 (the six migration-011 tables).
package service_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

var errFakeSend = errors.New("fake send failure")

// bhMonday is Monday 2026-12-07 12:30 UTC = 15:30 Riyadh (the 15:00–16:00
// break: outside the default Sat–Thu windows).
var bhMondayMs = time.Date(2026, 12, 7, 12, 30, 0, 0, time.UTC).UnixMilli()

// bhMondayInHours is Monday 2026-12-07 10:00 UTC = 13:00 Riyadh, inside
// the default 08:00–15:00 window.
var bhMondayInHoursMs = time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC).UnixMilli()

// bhFridayMidday is Friday 2026-12-11 10:00 UTC = 13:00 Riyadh: outside
// the default Friday window (16:00–24:00 only).
var bhFridayMiddayMs = time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC).UnixMilli()

type fakeAwaySender struct {
	sends []awaySend
	fail  error
}

type awaySend struct {
	tenantID, connectionID, deviceID, jid, text, key string
}

func (f *fakeAwaySender) SendAwayReply(_ context.Context, tenantID, connectionID, deviceID, jid, text, key string) (string, error) {
	if f.fail != nil {
		return "", f.fail
	}
	f.sends = append(f.sends, awaySend{tenantID, connectionID, deviceID, jid, text, key})
	return "away-msg-1", nil
}

type bhEnv struct {
	*lifeEnv
	sender *fakeAwaySender
	svc    *service.BusinessHoursService
	nowMs  *int64
}

func newBHEnv(t *testing.T) *bhEnv {
	t.Helper()
	life := newLifeEnv(t)
	nowMs := bhMondayMs
	sender := &fakeAwaySender{}
	svc := service.NewBusinessHoursService(life.st, life.devices, sender, nil,
		service.WithBusinessHoursNow(func() time.Time { return time.UnixMilli(nowMs) }),
		service.WithBusinessHoursRand(func() float64 { return 0 }),
	)
	return &bhEnv{lifeEnv: life, sender: sender, svc: svc, nowMs: &nowMs}
}

// bhInput is an enabled Monday-only 08:00–15:00 setting with a 5-minute
// delay: long enough that the timer armed by MaybeScheduleAwayReply
// never fires during the test (the test fires explicitly), short
// enough to keep the assertions readable.
func bhInput() store.BusinessHoursSettingsInput {
	return store.BusinessHoursSettingsInput{
		Enabled:      true,
		UTCOffsetMin: 180,
		AwayMessages: []string{"Away, back {open_time}"},
		MinDelayMin:  5,
		MaxDelayMin:  5,
		Windows: []store.BusinessHourWindow{
			{Days: []int{1}, StartTime: "08:00", EndTime: "15:00"},
		},
	}
}

func TestBusinessHoursDefaults(t *testing.T) {
	env := newBHEnv(t)
	s, err := env.svc.GetSettings(env.ctxA, &store.SessionUser{}, lifeDevA, "")
	require.NoError(t, err)
	require.False(t, s.Enabled)
	require.Equal(t, 180, s.UTCOffsetMin)
	require.Len(t, s.AwayMessages, 1)
	require.Contains(t, s.AwayMessages[0], "{open_time}")
	require.Equal(t, 2, s.MinDelayMin)
	require.Equal(t, 5, s.MaxDelayMin)
	// Lite's library defaults (shared/business-hours.ts): Sat–Thu
	// 08:00–15:00 + 16:00–24:00, Friday 16:00–24:00.
	require.Len(t, s.Windows, 3)
	require.Equal(t, []int{6, 0, 1, 2, 3, 4}, s.Windows[0].Days)
	require.Equal(t, "08:00", s.Windows[0].StartTime)
	require.Equal(t, "15:00", s.Windows[0].EndTime)
	require.Equal(t, []int{5}, s.Windows[2].Days)
}

func TestBusinessHoursCRUDRoundTrip(t *testing.T) {
	env := newBHEnv(t)
	saved, err := env.svc.UpdateSettings(env.ctxA, &store.SessionUser{}, lifeDevA, "", bhInput())
	require.NoError(t, err)
	require.True(t, saved.Enabled)
	require.Equal(t, []string{"Away, back {open_time}"}, saved.AwayMessages)
	require.Len(t, saved.Windows, 1)
	require.Equal(t, "08:00", saved.Windows[0].StartTime)

	got, err := env.svc.GetSettings(env.ctxA, &store.SessionUser{}, lifeDevA, "")
	require.NoError(t, err)
	require.Equal(t, saved, got)

	// A second PUT replaces the windows entirely (Lite deletes +
	// re-inserts on every PUT).
	in := bhInput()
	in.Windows = []store.BusinessHourWindow{
		{Days: []int{1, 2}, StartTime: "09:00", EndTime: "12:00"},
		{Days: []int{1, 2}, StartTime: "13:00", EndTime: "17:00"},
	}
	saved, err = env.svc.UpdateSettings(env.ctxA, &store.SessionUser{}, lifeDevA, "", in)
	require.NoError(t, err)
	require.Len(t, saved.Windows, 2)
	require.Equal(t, []int{1, 2}, saved.Windows[0].Days)
}

func TestBusinessHoursValidation(t *testing.T) {
	env := newBHEnv(t)
	cases := map[string]func(*store.BusinessHoursSettingsInput){
		"offset too large":   func(in *store.BusinessHoursSettingsInput) { in.UTCOffsetMin = 900 },
		"offset too small":   func(in *store.BusinessHoursSettingsInput) { in.UTCOffsetMin = -721 },
		"no away messages":   func(in *store.BusinessHoursSettingsInput) { in.AwayMessages = nil },
		"too many variants":  func(in *store.BusinessHoursSettingsInput) { in.AwayMessages = []string{"a", "b", "c", "d", "e"} },
		"empty variant":      func(in *store.BusinessHoursSettingsInput) { in.AwayMessages = []string{"  "} },
		"min delay over max": func(in *store.BusinessHoursSettingsInput) { in.MinDelayMin = 10; in.MaxDelayMin = 5 },
		"delay over 60":      func(in *store.BusinessHoursSettingsInput) { in.MaxDelayMin = 61 },
		"too many windows": func(in *store.BusinessHoursSettingsInput) {
			in.Windows = make([]store.BusinessHourWindow, 15)
			for i := range in.Windows {
				in.Windows[i] = store.BusinessHourWindow{Days: []int{1}, StartTime: "08:00", EndTime: "09:00"}
			}
		},
		"bad start time":       func(in *store.BusinessHoursSettingsInput) { in.Windows[0].StartTime = "25:00" },
		"end 24:00 start only": func(in *store.BusinessHoursSettingsInput) { in.Windows[0].StartTime = "24:00" },
		"empty days":           func(in *store.BusinessHoursSettingsInput) { in.Windows[0].Days = nil },
		"day out of range":     func(in *store.BusinessHoursSettingsInput) { in.Windows[0].Days = []int{7} },
		"duplicate day":        func(in *store.BusinessHoursSettingsInput) { in.Windows[0].Days = []int{1, 1} },
		"overlapping windows": func(in *store.BusinessHoursSettingsInput) {
			in.Windows = append(in.Windows, store.BusinessHourWindow{Days: []int{1}, StartTime: "14:00", EndTime: "16:00"})
		},
		"duplicate window": func(in *store.BusinessHoursSettingsInput) {
			in.Windows = append(in.Windows, store.BusinessHourWindow{Days: []int{1}, StartTime: "08:00", EndTime: "15:00"})
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			in := bhInput()
			mutate(&in)
			_, err := env.svc.UpdateSettings(env.ctxA, &store.SessionUser{}, lifeDevA, "", in)
			require.Error(t, err)
			var valErr *service.ValidationError
			require.ErrorAs(t, err, &valErr)
		})
	}
	// A 24:00 end and an overnight window are valid in Lite.
	in := bhInput()
	in.Windows = []store.BusinessHourWindow{{Days: []int{1}, StartTime: "16:00", EndTime: "24:00"}}
	_, err := env.svc.UpdateSettings(env.ctxA, &store.SessionUser{}, lifeDevA, "", in)
	require.NoError(t, err)
	in.Windows = []store.BusinessHourWindow{{Days: []int{1}, StartTime: "22:00", EndTime: "02:00"}}
	_, err = env.svc.UpdateSettings(env.ctxA, &store.SessionUser{}, lifeDevA, "", in)
	require.NoError(t, err)
}

func TestBusinessHoursCrossTenant404(t *testing.T) {
	env := newBHEnv(t)
	// Tenant B's device (lifeDevB) through tenant A's session.
	_, err := env.svc.GetSettings(env.ctxA, &store.SessionUser{}, lifeDevB, "")
	require.ErrorIs(t, err, store.ErrNotFound)
	_, err = env.svc.UpdateSettings(env.ctxA, &store.SessionUser{}, lifeDevB, "", bhInput())
	require.ErrorIs(t, err, store.ErrNotFound)
	// Tenant B's own session sees its own (default) settings.
	_, err = env.svc.GetSettings(env.ctxB, &store.SessionUser{}, lifeDevB, "")
	require.NoError(t, err)
}

func TestBusinessHoursInHoursAllowed(t *testing.T) {
	env := newBHEnv(t)
	_, err := env.svc.UpdateSettings(env.ctxA, &store.SessionUser{}, lifeDevA, "", bhInput())
	require.NoError(t, err)
	*env.nowMs = bhMondayInHoursMs // Monday 13:00 Riyadh, inside 08:00–15:00.
	pending, err := env.svc.MaybeScheduleAwayReply(env.ctxA, env.tenantA.ID, service.InboundAwayReply{
		DeviceID: lifeDevA, ChatJID: lifeChat1, SenderJID: "9999999999@s.whatsapp.net",
	})
	require.NoError(t, err)
	require.Nil(t, pending)
	require.Empty(t, env.sender.sends)
}

func TestBusinessHoursOutOfHoursSchedules(t *testing.T) {
	env := newBHEnv(t)
	_, err := env.svc.UpdateSettings(env.ctxA, &store.SessionUser{}, lifeDevA, "", bhInput())
	require.NoError(t, err)
	defer env.svc.Stop()
	// Monday 15:30 Riyadh: outside the Monday-only 08:00–15:00 window.
	pending, err := env.svc.MaybeScheduleAwayReply(env.ctxA, env.tenantA.ID, service.InboundAwayReply{
		DeviceID: lifeDevA, ChatJID: lifeChat1, SenderJID: "9999999999@s.whatsapp.net",
		EventTimestampMs: bhMondayMs,
	})
	require.NoError(t, err)
	require.NotNil(t, pending)
	require.Equal(t, lifeDevA, pending.DeviceID)
	require.Equal(t, lifeChat1, pending.JID)
	require.Equal(t, bhMondayMs+5*60*1000, pending.ScheduledAt) // 5-minute delay
	require.Equal(t, bhMondayMs, pending.CreatedAt)

	// The 12h cooldown is reserved at schedule time: a second inbound
	// from the same customer schedules nothing.
	again, err := env.svc.MaybeScheduleAwayReply(env.ctxA, env.tenantA.ID, service.InboundAwayReply{
		DeviceID: lifeDevA, ChatJID: lifeChat1, SenderJID: "9999999999@s.whatsapp.net",
		EventTimestampMs: bhMondayMs,
	})
	require.NoError(t, err)
	require.Nil(t, again)
}

func TestBusinessHoursScheduleSkips(t *testing.T) {
	env := newBHEnv(t)
	_, err := env.svc.UpdateSettings(env.ctxA, &store.SessionUser{}, lifeDevA, "", bhInput())
	require.NoError(t, err)
	defer env.svc.Stop()
	base := service.InboundAwayReply{
		DeviceID: lifeDevA, ChatJID: lifeChat1, SenderJID: "9999999999@s.whatsapp.net",
		EventTimestampMs: bhMondayMs,
	}
	// Disabled settings schedule nothing.
	off := bhInput()
	off.Enabled = false
	_, err = env.svc.UpdateSettings(env.ctxA, &store.SessionUser{}, lifeDevA, "", off)
	require.NoError(t, err)
	p, err := env.svc.MaybeScheduleAwayReply(env.ctxA, env.tenantA.ID, base)
	require.NoError(t, err)
	require.Nil(t, p)
	_, err = env.svc.UpdateSettings(env.ctxA, &store.SessionUser{}, lifeDevA, "", bhInput())
	require.NoError(t, err)

	// Group / newsletter / status / from-me never get a reply.
	for _, tc := range []struct {
		name string
		in   service.InboundAwayReply
	}{
		{"group", service.InboundAwayReply{DeviceID: lifeDevA, ChatJID: "123@g.us", SenderJID: base.SenderJID, EventTimestampMs: bhMondayMs}},
		{"newsletter", service.InboundAwayReply{DeviceID: lifeDevA, ChatJID: "123@newsletter", SenderJID: base.SenderJID, EventTimestampMs: bhMondayMs}},
		{"status", service.InboundAwayReply{DeviceID: lifeDevA, ChatJID: "status@broadcast", SenderJID: base.SenderJID, EventTimestampMs: bhMondayMs}},
		{"from-me", service.InboundAwayReply{DeviceID: lifeDevA, ChatJID: lifeChat1, SenderJID: base.SenderJID, IsFromMe: true, EventTimestampMs: bhMondayMs}},
		{"internal number", service.InboundAwayReply{DeviceID: lifeDevA, ChatJID: lifeChat1, SenderJID: lifeDevB, EventTimestampMs: bhMondayMs}},
		// Own-device sender via DeviceOwnJID: the sender is NOT a
		// mapped device, so the GetDeviceTenant internal-number check
		// would not catch it — only the DeviceOwnJID branch skips it
		// (fix round 1, I-2).
		{"own device JID", service.InboundAwayReply{DeviceID: lifeDevA, ChatJID: lifeChat1, SenderJID: "9999999999@s.whatsapp.net", DeviceOwnJID: "9999999999@s.whatsapp.net", EventTimestampMs: bhMondayMs}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, err := env.svc.MaybeScheduleAwayReply(env.ctxA, env.tenantA.ID, tc.in)
			require.NoError(t, err)
			require.Nil(t, p)
		})
	}

	// Empty windows read as inside hours (Lite fail-silent): nothing
	// is scheduled even though the device is enabled.
	empty := bhInput()
	empty.Windows = nil
	_, err = env.svc.UpdateSettings(env.ctxA, &store.SessionUser{}, lifeDevA, "", empty)
	require.NoError(t, err)
	p, err = env.svc.MaybeScheduleAwayReply(env.ctxA, env.tenantA.ID, base)
	require.NoError(t, err)
	require.Nil(t, p)
}

// TestBusinessHoursHandleIngestEventOwnDevice (fix round 1, I-2):
// HandleIngestEvent must pass the event's device id as DeviceOwnJID,
// so a message whose sender IS the device never schedules — even when
// the sender is not a mapped device (the GetDeviceTenant
// internal-number check would not catch it). Settings are seeded at
// the store level because the device JID is deliberately unmapped;
// on the old code (no DeviceOwnJID wired) this schedules a row.
func TestBusinessHoursHandleIngestEventOwnDevice(t *testing.T) {
	env := newBHEnv(t)
	defer env.svc.Stop()
	own := "9999999999@s.whatsapp.net"
	_, err := env.st.UpsertBusinessHoursSettings(context.Background(), env.tenantA.ID, "", own, bhInput())
	require.NoError(t, err)
	env.svc.HandleIngestEvent(context.Background(), env.tenantA.ID, service.IngestEvent{
		DeviceID: own, ChatJID: lifeChat1, Code: "MESSAGE_RECEIVED",
		Message: &store.CachedMessage{
			ID: "own-1", SenderJID: own, TimestampMs: bhMondayMs,
		},
	})
	rows, err := env.st.ListPendingAwayReplies(context.Background())
	require.NoError(t, err)
	require.Empty(t, rows)
}

func TestBusinessHoursFireSends(t *testing.T) {
	env := newBHEnv(t)
	_, err := env.svc.UpdateSettings(env.ctxA, &store.SessionUser{}, lifeDevA, "", bhInput())
	require.NoError(t, err)
	defer env.svc.Stop()
	pending, err := env.svc.MaybeScheduleAwayReply(env.ctxA, env.tenantA.ID, service.InboundAwayReply{
		DeviceID: lifeDevA, ChatJID: lifeChat1, SenderJID: "9999999999@s.whatsapp.net",
		EventTimestampMs: bhMondayMs,
	})
	require.NoError(t, err)
	require.NotNil(t, pending)

	outcome, err := env.svc.FirePendingAwayReply(context.Background(), pending.ID)
	require.NoError(t, err)
	require.Equal(t, service.AwayReplySent, outcome)
	require.Len(t, env.sender.sends, 1)
	sent := env.sender.sends[0]
	require.Equal(t, env.tenantA.ID, sent.tenantID)
	require.Equal(t, lifeChat1, sent.jid)
	require.NotContains(t, sent.text, "{open_time}")
	// The test window is Monday-only 08:00–15:00, so the next opening
	// after Monday 15:30 Riyadh is next Monday 08:00.
	require.Contains(t, sent.text, "8:00")
	require.Contains(t, sent.text, "الاثنين")
	require.Contains(t, sent.key, "away-reply-")

	// The pending row is gone and the log records the send.
	_, err = env.st.GetPendingAwayReply(context.Background(), pending.ID)
	require.ErrorIs(t, err, store.ErrNotFound)
	log, err := env.st.GetAwayReplyLog(context.Background(), env.tenantA.ID, "", lifeDevA, lifeChat1)
	require.NoError(t, err)
	require.Equal(t, bhMondayMs, log.LastSentAt)
	require.Equal(t, 0, log.LastVariantIdx)

	// Firing again finds nothing.
	outcome, err = env.svc.FirePendingAwayReply(context.Background(), pending.ID)
	require.NoError(t, err)
	require.Equal(t, service.AwayReplyGone, outcome)
}

func TestBusinessHoursFireCancelledByAgentReply(t *testing.T) {
	env := newBHEnv(t)
	_, err := env.svc.UpdateSettings(env.ctxA, &store.SessionUser{}, lifeDevA, "", bhInput())
	require.NoError(t, err)
	defer env.svc.Stop()
	pending, err := env.svc.MaybeScheduleAwayReply(env.ctxA, env.tenantA.ID, service.InboundAwayReply{
		DeviceID: lifeDevA, ChatJID: lifeChat1, SenderJID: "9999999999@s.whatsapp.net",
		EventTimestampMs: bhMondayMs,
	})
	require.NoError(t, err)
	require.NotNil(t, pending)

	// An agent (from-me) message cached after the schedule cancels it.
	_, err = env.st.UpsertCachedMessages(context.Background(), env.tenantA.ID,
		[]store.CachedMessage{{
			ConnectionID: "", DeviceID: lifeDevA, ChatJID: lifeChat1, ID: "agent-1",
			SenderJID: "me", Content: "hello", TimestampMs: bhMondayMs + 1000, IsFromMe: true,
		}}, store.UpsertCachedOptions{})
	require.NoError(t, err)

	outcome, err := env.svc.FirePendingAwayReply(context.Background(), pending.ID)
	require.NoError(t, err)
	require.Equal(t, service.AwayReplyCancelled, outcome)
	require.Empty(t, env.sender.sends)
	_, err = env.st.GetPendingAwayReply(context.Background(), pending.ID)
	require.ErrorIs(t, err, store.ErrNotFound)
}

func TestBusinessHoursFireCancelledInsideHours(t *testing.T) {
	env := newBHEnv(t)
	_, err := env.svc.UpdateSettings(env.ctxA, &store.SessionUser{}, lifeDevA, "", bhInput())
	require.NoError(t, err)
	defer env.svc.Stop()
	pending, err := env.svc.MaybeScheduleAwayReply(env.ctxA, env.tenantA.ID, service.InboundAwayReply{
		DeviceID: lifeDevA, ChatJID: lifeChat1, SenderJID: "9999999999@s.whatsapp.net",
		EventTimestampMs: bhMondayMs,
	})
	require.NoError(t, err)
	require.NotNil(t, pending)

	*env.nowMs = bhMondayInHoursMs // the shop opened before the timer fired
	outcome, err := env.svc.FirePendingAwayReply(context.Background(), pending.ID)
	require.NoError(t, err)
	require.Equal(t, service.AwayReplyCancelled, outcome)
	require.Empty(t, env.sender.sends)
}

func TestBusinessHoursFireSendFailureDropsPending(t *testing.T) {
	env := newBHEnv(t)
	_, err := env.svc.UpdateSettings(env.ctxA, &store.SessionUser{}, lifeDevA, "", bhInput())
	require.NoError(t, err)
	defer env.svc.Stop()
	pending, err := env.svc.MaybeScheduleAwayReply(env.ctxA, env.tenantA.ID, service.InboundAwayReply{
		DeviceID: lifeDevA, ChatJID: lifeChat1, SenderJID: "9999999999@s.whatsapp.net",
		EventTimestampMs: bhMondayMs,
	})
	require.NoError(t, err)
	require.NotNil(t, pending)
	env.sender.fail = errFakeSend

	outcome, err := env.svc.FirePendingAwayReply(context.Background(), pending.ID)
	require.NoError(t, err)
	require.Equal(t, service.AwayReplyFailed, outcome)
	_, err = env.st.GetPendingAwayReply(context.Background(), pending.ID)
	require.ErrorIs(t, err, store.ErrNotFound)
}

func TestBusinessHoursVariantRotation(t *testing.T) {
	env := newBHEnv(t)
	in := bhInput()
	in.AwayMessages = []string{"First {open_time}", "Second {open_time}"}
	_, err := env.svc.UpdateSettings(env.ctxA, &store.SessionUser{}, lifeDevA, "", in)
	require.NoError(t, err)
	defer env.svc.Stop()
	schedule := func(nowMs int64) *store.PendingAwayReply {
		t.Helper()
		*env.nowMs = nowMs
		p, err := env.svc.MaybeScheduleAwayReply(env.ctxA, env.tenantA.ID, service.InboundAwayReply{
			DeviceID: lifeDevA, ChatJID: lifeChat1, SenderJID: "9999999999@s.whatsapp.net",
			EventTimestampMs: nowMs,
		})
		require.NoError(t, err)
		require.NotNil(t, p, "now %d should schedule", nowMs)
		return p
	}
	p1 := schedule(bhMondayMs)
	outcome, err := env.svc.FirePendingAwayReply(context.Background(), p1.ID)
	require.NoError(t, err)
	require.Equal(t, service.AwayReplySent, outcome)
	require.Len(t, env.sender.sends, 1)
	first := env.sender.sends[0].text

	// 13h later (Tuesday 04:30 Riyadh): still outside the Monday-only
	// window, and past the 12h cooldown, so a second reply schedules —
	// and it must not repeat the first variant.
	p2 := schedule(bhMondayMs + 13*60*60*1000)
	outcome, err = env.svc.FirePendingAwayReply(context.Background(), p2.ID)
	require.NoError(t, err)
	require.Equal(t, service.AwayReplySent, outcome)
	require.Len(t, env.sender.sends, 2)
	require.NotEqual(t, first, env.sender.sends[1].text)
	require.Contains(t, env.sender.sends[1].text, "Second")
}

func TestBusinessHoursRearm(t *testing.T) {
	env := newBHEnv(t)
	ctx := context.Background()
	_, err := env.st.ClaimPendingAwayReply(ctx, env.tenantA.ID, "", lifeDevA, lifeChat1,
		bhMondayMs+60*60*1000, bhMondayMs)
	require.NoError(t, err)
	defer env.svc.Stop()
	n, err := env.svc.RearmPendingAwayReplies(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, n)
}

func TestIsWithinBusinessHours(t *testing.T) {
	def := service.DefaultBusinessHoursWindows()
	in := func(ms int64) bool {
		return service.IsWithinBusinessHours(def, time.UnixMilli(ms), 180)
	}
	// Monday 13:00 Riyadh: inside 08:00–15:00.
	require.True(t, in(bhMondayInHoursMs))
	// Monday 15:30 Riyadh: the break.
	require.False(t, in(bhMondayMs))
	// Friday 13:00 Riyadh: Friday opens at 16:00 only.
	require.False(t, in(bhFridayMiddayMs))
	// Friday 17:00 Riyadh: inside.
	require.True(t, in(time.Date(2026, 12, 11, 14, 0, 0, 0, time.UTC).UnixMilli()))
	// Empty / broken windows read as inside (fail-silent).
	require.True(t, service.IsWithinBusinessHours(nil, time.UnixMilli(bhMondayMs), 180))
	require.True(t, service.IsWithinBusinessHours(
		[]store.BusinessHourWindow{{Days: []int{1}, StartTime: "25:00", EndTime: "26:00"}},
		time.UnixMilli(bhMondayMs), 180))
	// Overnight window: Monday 22:00–02:00 covers Monday 23:00 and
	// Tuesday 01:00, but not Tuesday 03:00.
	overnight := []store.BusinessHourWindow{{Days: []int{1}, StartTime: "22:00", EndTime: "02:00"}}
	require.True(t, service.IsWithinBusinessHours(overnight,
		time.Date(2026, 12, 7, 20, 0, 0, 0, time.UTC), 180)) // Mon 23:00 Riyadh
	require.True(t, service.IsWithinBusinessHours(overnight,
		time.Date(2026, 12, 7, 22, 0, 0, 0, time.UTC), 180)) // Tue 01:00 Riyadh
	require.False(t, service.IsWithinBusinessHours(overnight,
		time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC), 180)) // Tue 03:00 Riyadh
}

func TestNextOpeningTime(t *testing.T) {
	def := service.DefaultBusinessHoursWindows()
	atMs, label, ok := service.NextOpeningTime(def, time.UnixMilli(bhMondayMs), 180)
	require.True(t, ok)
	// Monday 15:30 Riyadh → next opening Monday 16:00 Riyadh =
	// 13:00 UTC.
	require.Equal(t, time.Date(2026, 12, 7, 13, 0, 0, 0, time.UTC).UnixMilli(), atMs)
	require.Contains(t, label, "4:00")
	// Friday 13:00 Riyadh → Friday 16:00 Riyadh.
	atMs, _, ok = service.NextOpeningTime(def, time.UnixMilli(bhFridayMiddayMs), 180)
	require.True(t, ok)
	require.Equal(t, time.Date(2026, 12, 11, 13, 0, 0, 0, time.UTC).UnixMilli(), atMs)
	// No valid window → no opening.
	_, _, ok = service.NextOpeningTime(nil, time.UnixMilli(bhMondayMs), 180)
	require.False(t, ok)
}
