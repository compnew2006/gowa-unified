package service

import (
	"context"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
)

// Restricted Blast (owner decision 2026-12-19): bulk sending inside
// Lite only, gated per plan, hard-capped, opt-in/opt-out enforced.
//
// Deliberate boundaries:
//   - The upstream /send/blasts surface is NOT exposed (F-1); this
//     engine is Lite-owned and sends through the dedicated
//     SendService.SendBlastText path with a stable per-recipient
//     idempotency key "blast:<recipient_id>". A blast send does
//     not open or assign a conversation as an agent would (no
//     inbox policy, no claim, no read-state: userID 0), but it is
//     cached as a from-me message like every system send. An
//     opted-in recipient may have no prior conversation on the
//     device, so SendBlastText — callable only by this engine,
//     after its plan/cap/opt-in/opt-out/blocked gates — skips ONLY
//     the embedded existing-chat verification (R15) and may start
//     a new chat; tenant-from-context, expired-tenant refusal,
//     tenant-scoped device resolution, idempotency and
//     outcome-unknown terminality are unchanged. User sends and
//     the other system sends (rating prompt, away reply) keep the
//     R15 check.
//   - Blast is OFF unless the tenant's plan enables it with positive
//     caps. A blast cap of 0 means FORBIDDEN, never unlimited — the
//     opposite of the quota columns. Hard ceilings below bound even
//     a misconfigured plan.
//   - Every recipient needs recorded opt-in evidence in the CSV
//     (source + timestamp, not in the future); opt-outs (manual or
//     inbound keyword) and the lifecycle block list are re-checked
//     at preview, at creation, and again inside the atomic final
//     send decision. HONEST LIMIT: the CSV opt-in is an UPLOADER
//     ATTESTATION recorded with source, timestamp, uploader and
//     device — it is NOT independent proof of consent, and nothing
//     here can make it one. What the code does enforce: non-empty
//     non-generic source, non-future timestamp, tenant+device
//     binding, audit rows, opt-out always wins, and an opt-out can
//     only be lifted by a strictly newer attestation.
//   - FEATURE GATE (separate activation lock, Instinct 2026-12-19
//     on #258): Blast is not merely default-off. The environment
//     gate LITE_BLAST_FEATURE_GATE is LOCKED unless set to exactly
//     "open". While locked: the platform plan API refuses to save
//     blast_enabled=true for any plan (BLAST_GATE_LOCKED), campaign
//     creation refuses, status reports enabled=false +
//     gate_locked=true, and the engine pauses/refuses even if a
//     stored plan row is somehow enabled. Opening the gate is an
//     OPERATIONS decision taken only after external review
//     acceptance (Instinct re-review) — never a plan toggle, never
//     a tenant action. Tests open it explicitly via t.Setenv.
//   - Blast authority is PLATFORM SUPER-ADMIN ONLY (migration 023,
//     Instinct round 2 on #259): no tenant role — not even the
//     tenant system admin — may use Blast, blast:* keys no longer
//     exist in the catalog or on any role, and there is no
//     delegation. Management lives under /api/admin/blast/*
//     (RequireSuperAdmin) with an explicit tenant_id per request;
//     the tenant surface /api/blast/* refuses everyone with 403.
//     This service re-verifies the actor is an active super-admin
//     in the DB on every operation (never a stale session claim),
//     and the engine re-verifies the campaign creator the same way
//     before every send: creator logout does NOT stop a campaign,
//     creator deactivation/demotion/deletion pauses it (audited).
//   - A send ATTEMPT consumes the daily cap even when it fails; the
//     reservation is never refunded.

const (
	// Hard ceilings: no plan may exceed these, whatever the admin UI
	// or API is asked to store.
	BlastHardCapDeviceDaily        = 500
	BlastHardCapTenantDaily        = 2000
	BlastHardCapCampaignRecipients = 500
	BlastMinIntervalSeconds        = 30
	BlastMaxIntervalSeconds        = 3600
	BlastDefaultIntervalSeconds    = 60
	BlastMaxTemplateRunes          = 4096
	BlastMaxCSVBytes               = 1 << 20 // 1 MiB
	BlastMaxCSVRows                = 5000
	blastMaxJitterSeconds          = 15
	blastSendingLease              = 5 * time.Minute
	blastEngineTick                = 2 * time.Second
	blastMaxSkipsPerTick           = 100
	blastPreviewSampleSize         = 5
	// No excluded-rows cap: preview returns EVERY excluded row's
	// reason (bounded by BlastMaxCSVRows), never a silent first-N.
)

// Blast errors mapped by the handler to stable codes.
var (
	// ErrBlastNotEnabled: the tenant's plan does not enable Blast
	// (403 BLAST_NOT_ENABLED).
	ErrBlastNotEnabled = errors.New("lite blast: blast is not enabled on this plan")
	// ErrBlastIdempotencyConflict: same key, different content
	// (409 IDEMPOTENCY_KEY_CONFLICT).
	ErrBlastIdempotencyConflict = errors.New("lite blast: idempotency key belongs to a different campaign")
	// ErrBlastInvalidTransition: pause/resume/cancel from a status
	// that does not allow it (409 BLAST_INVALID_TRANSITION).
	ErrBlastInvalidTransition = errors.New("lite blast: campaign status does not allow this transition")
	// ErrBlastGateLocked: the LITE_BLAST_FEATURE_GATE activation
	// lock is closed (403 BLAST_GATE_LOCKED). Saving an enabled
	// plan, creating a campaign, and engine sends all refuse.
	ErrBlastGateLocked = errors.New("lite blast: blast feature gate is locked (LITE_BLAST_FEATURE_GATE)")
)

// BlastFeatureGateEnv is the activation-lock environment variable.
const BlastFeatureGateEnv = "LITE_BLAST_FEATURE_GATE"

// BlastFeatureGateOpen reports whether the activation lock is
// open. Only the exact value "open" opens it; unset/anything else
// is locked. Read on every call so operations can lock instantly
// by restarting with the variable removed (and tests can toggle).
func BlastFeatureGateOpen() bool {
	return strings.TrimSpace(os.Getenv(BlastFeatureGateEnv)) == "open"
}

// validateBlastPlan enforces the restricted-Blast plan rules. Caps
// may be stored while disabled (pre-configuration), but they must
// always be internally consistent and inside the hard ceilings;
// enabling requires all three caps positive.
func validateBlastPlan(p *store.Plan) error {
	if p.BlastDailyCapPerDevice < 0 || p.BlastDailyCapTenant < 0 ||
		p.BlastMaxRecipientsPerCampaign < 0 {
		return &ValidationError{Msg: "blast caps must not be negative"}
	}
	if p.BlastDailyCapPerDevice > BlastHardCapDeviceDaily {
		return &ValidationError{Msg: fmt.Sprintf(
			"blast_daily_cap_per_device must not exceed %d", BlastHardCapDeviceDaily)}
	}
	if p.BlastDailyCapTenant > BlastHardCapTenantDaily {
		return &ValidationError{Msg: fmt.Sprintf(
			"blast_daily_cap_tenant must not exceed %d", BlastHardCapTenantDaily)}
	}
	if p.BlastMaxRecipientsPerCampaign > BlastHardCapCampaignRecipients {
		return &ValidationError{Msg: fmt.Sprintf(
			"blast_max_recipients_per_campaign must not exceed %d", BlastHardCapCampaignRecipients)}
	}
	if p.BlastEnabled && !BlastFeatureGateOpen() {
		// Activation lock: no plan may be saved enabled while the
		// feature gate is locked, whoever asks.
		return ErrBlastGateLocked
	}
	if p.BlastEnabled {
		// Cap 0 = forbidden (see file header): an enabled plan with
		// a zero cap would be a contradiction, so refuse to store it.
		if p.BlastDailyCapPerDevice == 0 || p.BlastDailyCapTenant == 0 ||
			p.BlastMaxRecipientsPerCampaign == 0 {
			return &ValidationError{Msg: "blast_enabled requires blast_daily_cap_per_device, " +
				"blast_daily_cap_tenant and blast_max_recipients_per_campaign all greater than 0"}
		}
	}
	if p.BlastDailyCapTenant > 0 && p.BlastDailyCapPerDevice > p.BlastDailyCapTenant {
		return &ValidationError{Msg: "blast_daily_cap_per_device must not exceed blast_daily_cap_tenant"}
	}
	if p.BlastDailyCapTenant > 0 && p.BlastMaxRecipientsPerCampaign > p.BlastDailyCapTenant {
		return &ValidationError{Msg: "blast_max_recipients_per_campaign must not exceed blast_daily_cap_tenant"}
	}
	return nil
}

// blastPlanEnabled is the single "may this tenant blast" predicate:
// flag on AND every cap positive (defense in depth against a plan
// row written before validation existed).
func blastPlanEnabled(p *store.Plan) bool {
	return BlastFeatureGateOpen() && p != nil && p.BlastEnabled &&
		p.BlastDailyCapPerDevice > 0 && p.BlastDailyCapTenant > 0 &&
		p.BlastMaxRecipientsPerCampaign > 0
}

// blastEffectiveCaps clamps stored plan caps to the hard ceilings.
// The engine enforces these itself (and the store re-clamps), so a
// plan row written above the ceilings — however it got there — can
// never widen a send bound.
func blastEffectiveCaps(p *store.Plan) (device, tenant, campaign int) {
	if p == nil {
		return 0, 0, 0
	}
	return min(p.BlastDailyCapPerDevice, BlastHardCapDeviceDaily),
		min(p.BlastDailyCapTenant, BlastHardCapTenantDaily),
		min(p.BlastMaxRecipientsPerCampaign, BlastHardCapCampaignRecipients)
}

// ErrBlastForbidden: caller is not the platform super-admin (403).
var ErrBlastForbidden = errors.New("lite blast: blast is restricted to the platform super-admin")

// ErrBlastOptOutRemovalRefused aliases the store guard (409).
var ErrBlastOptOutRemovalRefused = store.ErrBlastOptOutRemovalRefused

// assertBlastSuperAdmin is the service-layer defense in depth, run
// on EVERY Blast operation. The target tenant travels in ctx — set
// by the admin handler from the request's explicit tenant_id, never
// from a session (the super-admin owns no tenant) — and the actor
// must be an active platform super-admin in the DB right now: a
// tenant admin/manager/agent/custom role, a stale session, or a
// demoted/deactivated super-admin all fail here regardless of
// middleware. The tenant must exist (unknown tenant_id → 404).
func (s *BlastService) assertBlastSuperAdmin(ctx context.Context, actor *store.SessionUser) (string, error) {
	tenantID, _, err := TenantFromSession(ctx)
	if err != nil || tenantID == "" {
		return "", ErrNoTenant
	}
	if actor == nil || actor.User == nil || !actor.IsSuperAdmin {
		return "", ErrBlastForbidden
	}
	super, err := s.st.IsSuperAdminUser(ctx, actor.User.ID)
	if err != nil {
		return "", err
	}
	if !super {
		return "", ErrBlastForbidden
	}
	if _, err := s.st.GetTenant(ctx, tenantID); err != nil {
		return "", err
	}
	return tenantID, nil
}

// BlastSender is the send surface the engine needs: SendService's
// dedicated Blast path (SendBlastText — see its contract: the
// R15 existing-chat skip is valid only behind this engine's
// gates). Tests inject a fake; nothing here sends for real.
type BlastSender interface {
	SendBlastText(ctx context.Context, deviceID, chatJID, connectionID, message, idempotencyKey string) (SendResult, error)
}

// BlastService owns the Blast API logic and the engine worker.
type BlastService struct {
	st      *store.Store
	devices *DeviceService
	sender  BlastSender

	// now/jitter are injectable for deterministic engine tests.
	now    func() time.Time
	jitter func() int // seconds, 0..blastMaxJitterSeconds

	// preSendHook, when set (tests only), runs after the atomic
	// send decision commits and before the final recheck — the
	// seam that proves a STOP/revocation landing in the
	// post-commit window cancels the send. Nil in production.
	preSendHook func()

	// workerID identifies this engine instance in recipient claims
	// (fencing); each BlastService is a distinct worker.
	workerID string

	startOnce sync.Once
	stopOnce  sync.Once
	stopCh    chan struct{}
	doneCh    chan struct{}
}

// BlastOption tunes a BlastService (tests inject clock/jitter).
type BlastOption func(*BlastService)

// WithBlastClock overrides the service clock (tests).
func WithBlastClock(now func() time.Time) BlastOption {
	return func(s *BlastService) { s.now = now }
}

// WithBlastJitter overrides the pacing jitter in seconds (tests).
func WithBlastJitter(jitter func() int) BlastOption {
	return func(s *BlastService) { s.jitter = jitter }
}

// WithBlastPreSendHook installs the post-decision test seam.
func WithBlastPreSendHook(hook func()) BlastOption {
	return func(s *BlastService) { s.preSendHook = hook }
}

// NewBlastService builds the service. The engine does not run until
// StartEngine (wired lazily from RegisterSendRoutes) or a test calls
// RunBlastTick directly.
func NewBlastService(st *store.Store, devices *DeviceService, sender BlastSender, opts ...BlastOption) *BlastService {
	svc := &BlastService{
		st: st, devices: devices, sender: sender,
		now: time.Now, jitter: blastRandomJitter,
		workerID: newBlastWorkerID(),
		stopCh:   make(chan struct{}),
		doneCh:   make(chan struct{}),
	}
	for _, opt := range opts {
		opt(svc)
	}
	return svc
}

// tenantPlan loads the caller's tenant + plan (plan nil when the
// tenant has none assigned — Blast is then simply not enabled).
func (s *BlastService) tenantPlan(ctx context.Context, tenantID string) (*store.Tenant, *store.Plan, error) {
	tenant, err := s.st.GetTenant(ctx, tenantID)
	if err != nil {
		return nil, nil, err
	}
	if tenant.PlanID == "" {
		return tenant, nil, nil
	}
	plan, err := s.st.GetPlan(ctx, tenant.PlanID)
	if err != nil {
		return nil, nil, err
	}
	return tenant, plan, nil
}

// resolveBlastDevice resolves a device inside the explicit target
// tenant (ctx): a device belonging to another tenant, moved, or
// deleted is a 404 from ResolveDevice. No device-grant scoping
// applies — the caller is the platform super-admin, verified by
// assertBlastSuperAdmin before this runs.
func (s *BlastService) resolveBlastDevice(ctx context.Context, actor *store.SessionUser,
	deviceID, connectionID string) (*ResolvedDevice, error) {
	deviceID = strings.TrimSpace(deviceID)
	if deviceID == "" {
		return nil, &ValidationError{Msg: "device_id is required"}
	}
	return s.devices.ResolveDevice(ctx, deviceID, strings.TrimSpace(connectionID))
}

// resolveBlastDeviceReadOnly is resolveBlastDevice with cache
// writes suppressed (preview must not write at all).
func (s *BlastService) resolveBlastDeviceReadOnly(ctx context.Context, actor *store.SessionUser,
	deviceID, connectionID string) (*ResolvedDevice, error) {
	return s.resolveBlastDevice(WithReadOnlyDeviceResolve(ctx), actor, deviceID, connectionID)
}

// --- Status ---

// BlastStatus is GET /blast/status.
type BlastStatus struct {
	Enabled            bool
	GateLocked         bool
	DailyCapPerDevice  int
	DailyCapTenant     int
	MaxRecipients      int
	UsageDate          string
	UsageTenant        int
	UsagePerDevice     []store.BlastUsageRow
	MinIntervalSeconds int
	MaxIntervalSeconds int
}

// Status reports plan enablement, effective (clamped) caps, and
// today's reserved usage.
func (s *BlastService) Status(ctx context.Context, actor *store.SessionUser) (*BlastStatus, error) {
	tenantID, err := s.assertBlastSuperAdmin(ctx, actor)
	if err != nil {
		return nil, err
	}
	_, plan, err := s.tenantPlan(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	out := &BlastStatus{
		GateLocked:         !BlastFeatureGateOpen(),
		MinIntervalSeconds: BlastMinIntervalSeconds,
		MaxIntervalSeconds: BlastMaxIntervalSeconds,
		UsagePerDevice:     []store.BlastUsageRow{},
	}
	if plan != nil {
		out.Enabled = blastPlanEnabled(plan)
		out.DailyCapPerDevice, out.DailyCapTenant, out.MaxRecipients = blastEffectiveCaps(plan)
	}
	out.UsageDate = s.blastUsageDate(ctx, tenantID, s.now())
	rows, total, err := s.st.BlastUsageForDate(ctx, tenantID, out.UsageDate)
	if err != nil {
		return nil, err
	}
	if rows != nil {
		out.UsagePerDevice = rows
	}
	out.UsageTenant = total
	return out, nil
}

// blastLocation is the tenant timezone for usage dates: the
// tenant's "timezone" setting (IANA name) when present and valid,
// else UTC. No other timezone source exists in Lite settings today.
func (s *BlastService) blastLocation(ctx context.Context, tenantID string) *time.Location {
	if v, ok, err := s.st.GetSetting(ctx, tenantID, "timezone"); err == nil && ok {
		if loc, err := time.LoadLocation(strings.TrimSpace(v)); err == nil {
			return loc
		}
	}
	return time.UTC
}

func (s *BlastService) blastUsageDate(ctx context.Context, tenantID string, now time.Time) string {
	return now.In(s.blastLocation(ctx, tenantID)).Format("2006-01-02")
}

// blastNextUsageDayStart is the next local midnight after now (the
// moment a fresh daily cap opens), in UTC.
func (s *BlastService) blastNextUsageDayStart(ctx context.Context, tenantID string, now time.Time) time.Time {
	loc := s.blastLocation(ctx, tenantID)
	local := now.In(loc)
	next := time.Date(local.Year(), local.Month(), local.Day()+1, 0, 0, 0, 0, loc)
	return next.UTC()
}

// --- Phone / template / CSV ---

// NormalizeBlastPhone normalizes an international phone number to
// bare digits: spaces/dashes/parentheses/dots dropped, a leading
// "+" or "00" international prefix removed. The result must be
// 7–15 digits and must not start with 0 (a local-format number is
// ambiguous without a country, so it is rejected, never guessed).
func NormalizeBlastPhone(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	s = strings.NewReplacer(" ", "", "-", "", "(", "", ")", "", ".", "", "\t", "").Replace(s)
	if strings.HasPrefix(s, "+") {
		s = s[1:]
	} else if strings.HasPrefix(s, "00") {
		s = s[2:]
	}
	if len(s) < 7 || len(s) > 15 || strings.HasPrefix(s, "0") {
		return "", false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return "", false
		}
	}
	return s, true
}

var blastTemplateVar = regexp.MustCompile(`\{\{\s*([A-Za-z0-9_]+)\s*\}\}`)

// blastTemplateVars returns the distinct {{var}} names in order, or
// an error for a malformed template (unclosed braces, empty, or
// over the length cap).
func blastTemplateVars(template string) ([]string, error) {
	if strings.TrimSpace(template) == "" {
		return nil, &ValidationError{Msg: "message_template is required"}
	}
	if utf8.RuneCountInString(template) > BlastMaxTemplateRunes {
		return nil, &ValidationError{Msg: fmt.Sprintf(
			"message_template must not exceed %d characters", BlastMaxTemplateRunes)}
	}
	// Any "{{" the regex did not consume is malformed.
	if strings.Count(template, "{{") != len(blastTemplateVar.FindAllString(template, -1)) {
		return nil, &ValidationError{Msg: "message_template has a malformed {{variable}}"}
	}
	seen := map[string]bool{}
	var vars []string
	for _, m := range blastTemplateVar.FindAllStringSubmatch(template, -1) {
		if !seen[m[1]] {
			seen[m[1]] = true
			vars = append(vars, m[1])
		}
	}
	return vars, nil
}

// renderBlastTemplate substitutes {{var}} from values. Callers
// guarantee every var is present and non-empty.
func renderBlastTemplate(template string, values map[string]string) string {
	return blastTemplateVar.ReplaceAllStringFunc(template, func(match string) string {
		name := blastTemplateVar.FindStringSubmatch(match)[1]
		return values[name]
	})
}

// blastRow is one analyzed CSV data row.
type blastRow struct {
	RowNum      int // spreadsheet row (header = 1)
	PhoneRaw    string
	Phone       string // normalized, "" when invalid
	Variables   map[string]string
	OptInSource string
	OptInAt     time.Time
	Reason      string // "" = valid
	Rendered    string
}

// BlastPreview is POST /blast/preview's result. Preview writes
// nothing; it only reads opt-out/blocked state.
type BlastPreview struct {
	Enabled       bool
	TotalRows     int
	ValidCount    int
	ExcludedCount int
	Excluded      []BlastExcludedRow
	Sample        []BlastSampleRow
}

type BlastExcludedRow struct {
	Row    int    `json:"row"`
	Phone  string `json:"phone"`
	Reason string `json:"reason"`
}

type BlastSampleRow struct {
	Phone    string `json:"phone"`
	Rendered string `json:"rendered"`
}

// parseBlastCSV parses and structurally validates the CSV. The
// header must carry phone,opt_in_source,opt_in_at; every other
// column is a template variable (name included). Per-row problems
// are reasons, not errors; structural problems (bad header, ragged
// rows, oversize) are 400s.
func parseBlastCSV(csvText string) (header []string, records [][]string, err error) {
	if len(csvText) > BlastMaxCSVBytes {
		return nil, nil, &ValidationError{Msg: fmt.Sprintf("csv_text must not exceed %d bytes", BlastMaxCSVBytes)}
	}
	csvText = strings.TrimPrefix(csvText, "\ufeff")
	r := csv.NewReader(strings.NewReader(csvText))
	r.FieldsPerRecord = -1
	r.TrimLeadingSpace = true
	all, err := r.ReadAll()
	if err != nil {
		return nil, nil, &ValidationError{Msg: "csv_text is not valid CSV"}
	}
	// Drop fully-empty trailing records the reader kept.
	for len(all) > 0 && len(all[len(all)-1]) == 1 && strings.TrimSpace(all[len(all)-1][0]) == "" {
		all = all[:len(all)-1]
	}
	if len(all) == 0 {
		return nil, nil, &ValidationError{Msg: "csv_text is empty"}
	}
	header = make([]string, len(all[0]))
	seen := map[string]bool{}
	for i, h := range all[0] {
		h = strings.ToLower(strings.TrimSpace(h))
		if h == "" || seen[h] {
			return nil, nil, &ValidationError{Msg: "csv header has an empty or duplicate column"}
		}
		seen[h] = true
		header[i] = h
	}
	for _, required := range []string{"phone", "opt_in_source", "opt_in_at"} {
		if !seen[required] {
			return nil, nil, &ValidationError{Msg: "csv header must include phone,opt_in_source,opt_in_at"}
		}
	}
	records = all[1:]
	if len(records) > BlastMaxCSVRows {
		return nil, nil, &ValidationError{Msg: fmt.Sprintf("csv_text must not exceed %d rows", BlastMaxCSVRows)}
	}
	for i, rec := range records {
		if len(rec) != len(header) {
			return nil, nil, &ValidationError{Msg: fmt.Sprintf(
				"csv row %d has %d fields, header has %d", i+2, len(rec), len(header))}
		}
	}
	return header, records, nil
}

// blastGenericOptInSources are placeholder sources that attest
// nothing: the uploader must name where consent was captured
// (e.g. "signup-form", "checkout-2026", "in-store-register").
// This does not turn the attestation into proof — it only refuses
// content-free claims.
var blastGenericOptInSources = map[string]bool{
	"csv": true, "list": true, "import": true, "manual": true,
	"unknown": true, "n/a": true, "na": true, "-": true,
	"opt-in": true, "optin": true, "opt_in": true, "consent": true,
	"database": true, "contacts": true, "crm": true, "excel": true,
	"sheet": true, "file": true, "upload": true, "other": true,
}

func blastGenericOptInSource(source string) bool {
	return blastGenericOptInSources[strings.ToLower(strings.TrimSpace(source))]
}

// parseBlastOptInAt accepts RFC3339 or YYYY-MM-DD (UTC midnight).
func parseBlastOptInAt(raw string) (time.Time, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, false
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t.UTC(), true
	}
	if t, err := time.Parse("2006-01-02", raw); err == nil {
		return t.UTC(), true
	}
	return time.Time{}, false
}

// analyzeBlastRows classifies every CSV row. Reason precedence:
// invalid_phone → duplicate → missing_opt_in → opted_out (current
// opt-out or last-STOP tombstone at/after the attestation) →
// blocked → unresolved_lid_opt_out (device-level) →
// missing_variable → over_campaign_cap. campaignCap <= 0 means no
// campaign cap applies (preview on a disabled plan); valid rows
// beyond the cap are excluded as over_campaign_cap (documented
// choice: exclusion, not whole-campaign rejection — the preview
// shows exactly who is in and who is out before anything is sent).
func (s *BlastService) analyzeBlastRows(ctx context.Context, tenantID string,
	target *ResolvedDevice, template, csvText string, campaignCap int) ([]blastRow, error) {
	vars, err := blastTemplateVars(template)
	if err != nil {
		return nil, err
	}
	header, records, err := parseBlastCSV(csvText)
	if err != nil {
		return nil, err
	}
	col := map[string]int{}
	for i, h := range header {
		col[h] = i
	}
	now := s.now()
	rows := make([]blastRow, 0, len(records))
	seenPhones := map[string]bool{}
	var candidatePhones, candidateJIDs []string
	for i, rec := range records {
		row := blastRow{RowNum: i + 2, Variables: map[string]string{}}
		row.PhoneRaw = strings.TrimSpace(rec[col["phone"]])
		row.OptInSource = strings.TrimSpace(rec[col["opt_in_source"]])
		for _, h := range header {
			if h == "phone" || h == "opt_in_source" || h == "opt_in_at" {
				continue
			}
			row.Variables[h] = strings.TrimSpace(rec[col[h]])
		}
		phone, ok := NormalizeBlastPhone(row.PhoneRaw)
		switch {
		case !ok:
			row.Reason = "invalid_phone"
		case seenPhones[phone]:
			row.Phone = phone
			row.Reason = "duplicate"
		default:
			row.Phone = phone
			seenPhones[phone] = true
			optInAt, parsed := parseBlastOptInAt(rec[col["opt_in_at"]])
			switch {
			case row.OptInSource == "" || len(row.OptInSource) > 200 ||
				blastGenericOptInSource(row.OptInSource) || !parsed || optInAt.After(now):
				// No source, a generic placeholder source ("csv",
				// "list", ...), unparseable, or future-dated consent
				// is not even an attestation of opt-in.
				row.Reason = "missing_opt_in"
			default:
				row.OptInAt = optInAt
				candidatePhones = append(candidatePhones, phone)
				candidateJIDs = append(candidateJIDs, phone+"@s.whatsapp.net")
			}
		}
		rows = append(rows, row)
	}
	optedOut, err := s.st.BlastOptOutPhones(ctx, tenantID, candidatePhones)
	if err != nil {
		return nil, err
	}
	// STOP tombstones: the last STOP wins over any attestation not
	// strictly newer, even if the opt-out row was lifted.
	lastStops, err := s.st.BlastLastStopTimes(ctx, tenantID, candidatePhones)
	if err != nil {
		return nil, err
	}
	// An unresolved LID STOP on this device excludes every
	// candidate: the stopper cannot be tied to a phone, so no
	// recipient on this device is provably not them.
	unresolvedLID, err := s.st.BlastUnresolvedLIDOptOut(ctx, tenantID, target.ConnectionID, target.StorageID)
	if err != nil {
		return nil, err
	}
	blocked, err := s.st.BlastBlockedJIDs(ctx, tenantID, target.ConnectionID, target.StorageID, candidateJIDs)
	if err != nil {
		return nil, err
	}
	valid := 0
	for i := range rows {
		row := &rows[i]
		if row.Reason != "" {
			continue
		}
		switch {
		case optedOut[row.Phone] || (!lastStops[row.Phone].IsZero() && !lastStops[row.Phone].Before(row.OptInAt)):
			// Current opt-out, or last STOP at/after the opt-in
			// attestation (tombstone wins; only a strictly newer
			// attestation re-opens).
			row.Reason = "opted_out"
		case blocked[row.Phone+"@s.whatsapp.net"]:
			row.Reason = "blocked"
		case unresolvedLID:
			row.Reason = "unresolved_lid_opt_out"
		default:
			missing := false
			for _, v := range vars {
				if strings.TrimSpace(row.Variables[v]) == "" {
					missing = true
					break
				}
			}
			switch {
			case missing:
				row.Reason = "missing_variable"
			case campaignCap > 0 && valid >= campaignCap:
				row.Reason = "over_campaign_cap"
			default:
				valid++
				row.Rendered = renderBlastTemplate(template, row.Variables)
			}
		}
	}
	return rows, nil
}

// BlastDeviceOption is one sender-picker row for the selected
// tenant (UI contract: {id, display_name?, phone_number?, state?}).
type BlastDeviceOption struct {
	ID          string `json:"id"`
	DisplayName string `json:"display_name,omitempty"`
	PhoneNumber string `json:"phone_number,omitempty"`
	State       string `json:"state,omitempty"`
}

// ListDevices lists the explicit tenant's devices for the
// super-admin sender picker. The tenant scope comes from ctx
// (tenant_id), never from the actor: device listing filters by
// the ctx tenant, so another tenant's devices cannot appear.
func (s *BlastService) ListDevices(ctx context.Context, actor *store.SessionUser) ([]BlastDeviceOption, error) {
	if _, err := s.assertBlastSuperAdmin(ctx, actor); err != nil {
		return nil, err
	}
	infos, _, err := s.devices.ListDevices(ctx, actor)
	if err != nil {
		return nil, err
	}
	out := make([]BlastDeviceOption, 0, len(infos))
	for _, d := range infos {
		name := d.DisplayName
		if name == "" {
			name = d.ResolvedName
		}
		if name == "" {
			name = d.Alias
		}
		out = append(out, BlastDeviceOption{
			ID: d.ID, DisplayName: name,
			PhoneNumber: d.PhoneNumber, State: d.State,
		})
	}
	return out, nil
}

// Preview validates a would-be campaign without writing ANYTHING:
// device resolution runs read-only (no connection-device cache
// upserts), analysis only reads opt-out/blocked state, and every
// excluded row is returned with its reason (no first-N cap).
func (s *BlastService) Preview(ctx context.Context, actor *store.SessionUser,
	deviceID, connectionID, template, csvText string) (*BlastPreview, error) {
	tenantID, err := s.assertBlastSuperAdmin(ctx, actor)
	if err != nil {
		return nil, err
	}
	target, err := s.resolveBlastDeviceReadOnly(ctx, actor, deviceID, connectionID)
	if err != nil {
		return nil, err
	}
	_, plan, err := s.tenantPlan(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	enabled := blastPlanEnabled(plan)
	campaignCap := 0
	if enabled {
		_, _, campaignCap = blastEffectiveCaps(plan)
	}
	rows, err := s.analyzeBlastRows(ctx, tenantID, target, template, csvText, campaignCap)
	if err != nil {
		return nil, err
	}
	out := &BlastPreview{Enabled: enabled, TotalRows: len(rows),
		Excluded: []BlastExcludedRow{}, Sample: []BlastSampleRow{}}
	for _, row := range rows {
		if row.Reason == "" {
			out.ValidCount++
			if len(out.Sample) < blastPreviewSampleSize {
				out.Sample = append(out.Sample, BlastSampleRow{Phone: row.Phone, Rendered: row.Rendered})
			}
			continue
		}
		out.ExcludedCount++
		phone := row.Phone
		if phone == "" {
			phone = row.PhoneRaw
		}
		out.Excluded = append(out.Excluded, BlastExcludedRow{Row: row.RowNum, Phone: phone, Reason: row.Reason})
	}
	return out, nil
}

// --- Campaign creation ---

// BlastCampaignInput is POST /blast/campaigns.
type BlastCampaignInput struct {
	Name            string
	DeviceID        string
	ConnectionID    string
	Template        string
	CSVText         string
	ScheduledAt     *time.Time
	IntervalSeconds *int
	IdempotencyKey  string
}

func blastContentHash(in BlastCampaignInput, interval int) string {
	scheduled := ""
	if in.ScheduledAt != nil {
		scheduled = strconv.FormatInt(in.ScheduledAt.UTC().Unix(), 10)
	}
	h := sha256.Sum256([]byte(strings.Join([]string{
		strings.TrimSpace(in.Name), strings.TrimSpace(in.DeviceID),
		strings.TrimSpace(in.ConnectionID), in.Template, in.CSVText,
		strconv.Itoa(interval), scheduled,
	}, "\x00")))
	return hex.EncodeToString(h[:])
}

// CreateCampaign validates, analyzes, and stores a campaign in
// 'running' (next_send_at = scheduled_at or now). Idempotency: the
// same key with the same content replays the existing campaign;
// the same key with different content is a 409.
func (s *BlastService) CreateCampaign(ctx context.Context, actor *store.SessionUser,
	in BlastCampaignInput) (*store.BlastCampaign, bool, error) {
	tenantID, err := s.assertBlastSuperAdmin(ctx, actor)
	if err != nil {
		return nil, false, err
	}
	name := strings.TrimSpace(in.Name)
	if name == "" || utf8.RuneCountInString(name) > 120 {
		return nil, false, &ValidationError{Msg: "name must be 1-120 characters"}
	}
	key := strings.TrimSpace(in.IdempotencyKey)
	if key == "" || len(key) > 128 {
		return nil, false, &ValidationError{Msg: "idempotency_key is required (max 128 characters)"}
	}
	interval := BlastDefaultIntervalSeconds
	if in.IntervalSeconds != nil {
		interval = *in.IntervalSeconds
	}
	if interval < BlastMinIntervalSeconds || interval > BlastMaxIntervalSeconds {
		return nil, false, &ValidationError{Msg: fmt.Sprintf(
			"interval_seconds must be between %d and %d", BlastMinIntervalSeconds, BlastMaxIntervalSeconds)}
	}
	now := s.now()
	hash := blastContentHash(in, interval)

	// Idempotent replay BEFORE the scheduled_at-future check: a
	// retry of an accepted campaign returns the original even
	// after its scheduled time has passed — it must never 400 on
	// its own schedule. BUT replay re-authorizes against CURRENT
	// state first (round 2): the actor was already re-verified as
	// an active super-admin above, and the campaign device must
	// still belong to this tenant and still resolve as the same
	// (connection, device). A device moved to another tenant,
	// deleted, or a tenant mismatch refuses the replay (404)
	// instead of returning the stored campaign.
	if existing, err := s.st.GetBlastCampaignByIdempotencyKey(ctx, tenantID, key); err == nil {
		if existing.ContentHash != hash {
			return nil, false, ErrBlastIdempotencyConflict
		}
		owned, err := s.st.BlastDeviceOwnedByTenant(ctx, tenantID, existing.ConnectionID, existing.DeviceID)
		if err != nil {
			return nil, false, err
		}
		if !owned {
			return nil, false, store.ErrNotFound
		}
		target, err := s.resolveBlastDevice(ctx, actor, in.DeviceID, in.ConnectionID)
		if err != nil {
			return nil, false, err
		}
		if target.StorageID != existing.DeviceID || target.ConnectionID != existing.ConnectionID {
			return nil, false, store.ErrNotFound
		}
		return existing, false, nil
	} else if !errors.Is(err, store.ErrNotFound) {
		return nil, false, err
	}
	if in.ScheduledAt != nil && !in.ScheduledAt.After(now) {
		return nil, false, &ValidationError{Msg: "scheduled_at must be in the future"}
	}

	target, err := s.resolveBlastDevice(ctx, actor, in.DeviceID, in.ConnectionID)
	if err != nil {
		return nil, false, err
	}
	_, plan, err := s.tenantPlan(ctx, tenantID)
	if err != nil {
		return nil, false, err
	}
	if !BlastFeatureGateOpen() {
		return nil, false, ErrBlastGateLocked
	}
	if !blastPlanEnabled(plan) {
		return nil, false, ErrBlastNotEnabled
	}
	_, _, campaignCap := blastEffectiveCaps(plan)
	rows, err := s.analyzeBlastRows(ctx, tenantID, target, in.Template, in.CSVText, campaignCap)
	if err != nil {
		return nil, false, err
	}
	valid := 0
	for _, row := range rows {
		if row.Reason == "" {
			valid++
		}
	}
	if valid == 0 {
		return nil, false, &ValidationError{Msg: "no valid recipients in csv_text"}
	}

	nextSend := now
	if in.ScheduledAt != nil {
		nextSend = *in.ScheduledAt
	}
	campaign := &store.BlastCampaign{
		TenantID: tenantID, DeviceID: target.StorageID, ConnectionID: target.ConnectionID,
		Name: name, Template: in.Template, Status: "running",
		IntervalSeconds: interval, ScheduledAt: in.ScheduledAt, NextSendAt: &nextSend,
		CreatedBy: actor.User.ID, IdempotencyKey: key, ContentHash: hash,
		TotalCount: len(rows), ExcludedCount: len(rows) - valid,
	}
	var recipients []*store.BlastRecipient
	var optIns []store.BlastOptIn
	audit := []store.BlastAuditEntry{
		{ActorUserID: actor.User.ID, Action: "campaign_created", CreatedAt: now,
			Detail: map[string]any{"name": name, "total": len(rows), "valid": valid,
				"excluded": len(rows) - valid, "interval_seconds": interval}},
		{ActorUserID: actor.User.ID, Action: "campaign_launched", CreatedAt: now,
			Detail: map[string]any{"scheduled": in.ScheduledAt != nil}},
	}
	for _, row := range rows {
		// Opt-in evidence is recorded for every row that carries
		// valid evidence, even one excluded for opt-out/blocked/cap.
		if !row.OptInAt.IsZero() {
			optIns = append(optIns, store.BlastOptIn{
				Phone: row.Phone, Source: row.OptInSource,
				OptedInAt: row.OptInAt, RecordedBy: actor.User.ID,
				DeviceID: target.StorageID, ConnectionID: target.ConnectionID,
			})
		}
		status := ""
		switch row.Reason {
		case "":
			status = "pending"
		case "opted_out", "unresolved_lid_opt_out":
			status = "skipped_optout"
		case "blocked":
			status = "skipped_blocked"
		case "over_campaign_cap":
			status = "skipped_cap"
		default:
			// invalid_phone / duplicate / missing_opt_in /
			// missing_variable: no trustworthy recipient row; the
			// individual audit entry below is the record.
		}
		if status != "" {
			varsJSON, _ := json.Marshal(row.Variables)
			recipients = append(recipients, &store.BlastRecipient{
				Phone: row.Phone, JID: row.Phone + "@s.whatsapp.net",
				VariablesJSON: string(varsJSON), OptInSource: row.OptInSource,
				OptInAt: row.OptInAt, Status: status,
			})
		}
		if row.Reason != "" {
			audit = append(audit, store.BlastAuditEntry{
				ActorUserID: actor.User.ID, Action: "recipient_skipped", CreatedAt: now,
				Detail: map[string]any{"row": row.RowNum, "phone": row.Phone,
					"phone_raw": row.PhoneRaw, "reason": row.Reason, "phase": "creation"},
			})
		}
	}
	if err := s.st.CreateBlastCampaign(ctx, campaign, recipients, optIns, audit); err != nil {
		if errors.Is(err, store.ErrBlastIdempotencyExists) {
			// Lost a concurrent create race: replay or conflict.
			// Authority/device were verified for this very request
			// above, so no stale-state replay is possible here.
			existing, gerr := s.st.GetBlastCampaignByIdempotencyKey(ctx, tenantID, key)
			if gerr != nil {
				return nil, false, gerr
			}
			if existing.ContentHash != hash {
				return nil, false, ErrBlastIdempotencyConflict
			}
			return existing, false, nil
		}
		return nil, false, err
	}
	created, err := s.st.GetBlastCampaign(ctx, tenantID, campaign.ID)
	if err != nil {
		return nil, false, err
	}
	return created, true, nil
}

// ListCampaigns returns one page of the target tenant's campaigns
// with counts plus the FULL total (explicit limit/offset pagination
// — never a silent cap). Super-admin only; no device-grant scoping
// exists for the platform authority.
func (s *BlastService) ListCampaigns(ctx context.Context, actor *store.SessionUser, limit, offset int) ([]*store.BlastCampaign, int, error) {
	tenantID, err := s.assertBlastSuperAdmin(ctx, actor)
	if err != nil {
		return nil, 0, err
	}
	limit, offset = NormalizeBlastPage(limit, offset)
	total, err := s.st.CountBlastCampaigns(ctx, tenantID)
	if err != nil {
		return nil, 0, err
	}
	campaigns, err := s.st.ListBlastCampaigns(ctx, tenantID, limit, offset)
	return campaigns, total, err
}

// GetCampaign returns one campaign plus a page of recipients
// (tenant-scoped: another tenant's campaign id is a 404).
func (s *BlastService) GetCampaign(ctx context.Context, actor *store.SessionUser, id string, limit, offset int) (
	*store.BlastCampaign, []*store.BlastRecipient, int, error) {
	tenantID, err := s.assertBlastSuperAdmin(ctx, actor)
	if err != nil {
		return nil, nil, 0, err
	}
	campaign, err := s.st.GetBlastCampaign(ctx, tenantID, id)
	if err != nil {
		return nil, nil, 0, err
	}
	limit, offset = NormalizeBlastPage(limit, offset)
	recipients, total, err := s.st.ListBlastRecipients(ctx, tenantID, id, limit, offset)
	return campaign, recipients, total, err
}

// Blast page bounds: the ONE normalization every list surface
// applies BEFORE querying, and the values echoed back in the
// {data,total,limit,offset} contract are these applied values —
// an absent limit reports the default (100), never 0, and an
// over-ceiling limit reports the ceiling (500).
const (
	BlastDefaultPageLimit = 100
	BlastMaxPageLimit     = 500
)

// NormalizeBlastPage clamps limit/offset to the applied page.
func NormalizeBlastPage(limit, offset int) (int, int) {
	if limit <= 0 {
		limit = BlastDefaultPageLimit
	}
	if limit > BlastMaxPageLimit {
		limit = BlastMaxPageLimit
	}
	if offset < 0 {
		offset = 0
	}
	return limit, offset
}

// PauseCampaign / ResumeCampaign / CancelCampaign are CAS status
// transitions; an impossible transition is a 409, a cross-tenant
// id a 404.
func (s *BlastService) PauseCampaign(ctx context.Context, actor *store.SessionUser, id string) (*store.BlastCampaign, error) {
	return s.transition(ctx, actor, id, []string{"running"}, "paused", "campaign_paused", nil, false)
}

func (s *BlastService) ResumeCampaign(ctx context.Context, actor *store.SessionUser, id string) (*store.BlastCampaign, error) {
	now := s.now()
	return s.transition(ctx, actor, id, []string{"paused"}, "running", "campaign_resumed", &now, true)
}

func (s *BlastService) CancelCampaign(ctx context.Context, actor *store.SessionUser, id string) (*store.BlastCampaign, error) {
	return s.transition(ctx, actor, id, []string{"draft", "running", "paused"}, "cancelled", "campaign_cancelled", nil, true)
}

func (s *BlastService) transition(ctx context.Context, actor *store.SessionUser, id string,
	from []string, to, action string, nextSend *time.Time, setNext bool) (*store.BlastCampaign, error) {
	tenantID, err := s.assertBlastSuperAdmin(ctx, actor)
	if err != nil {
		return nil, err
	}
	existing, err := s.st.GetBlastCampaign(ctx, tenantID, id)
	if err != nil {
		return nil, err // cross-tenant = 404
	}
	moved, err := s.st.TransitionBlastCampaign(ctx, tenantID, id, from, to, nextSend, setNext,
		store.BlastAuditEntry{ActorUserID: actor.User.ID, Action: action,
			DeviceID: existing.DeviceID, CreatedAt: s.now()})
	if err != nil {
		return nil, err
	}
	if !moved {
		return nil, ErrBlastInvalidTransition
	}
	return s.st.GetBlastCampaign(ctx, tenantID, id)
}

// --- Opt-outs / opt-ins ---

// AddOptOut records a manual opt-out. Returns the row and whether
// it was newly created.
func (s *BlastService) AddOptOut(ctx context.Context, actor *store.SessionUser, rawPhone, reason string) (*store.BlastOptOut, bool, error) {
	tenantID, err := s.assertBlastSuperAdmin(ctx, actor)
	if err != nil {
		return nil, false, err
	}
	phone, ok := NormalizeBlastPhone(rawPhone)
	if !ok {
		return nil, false, &ValidationError{Msg: "phone must be an international number (7-15 digits)"}
	}
	reason = strings.TrimSpace(reason)
	if utf8.RuneCountInString(reason) > 200 {
		return nil, false, &ValidationError{Msg: "reason must not exceed 200 characters"}
	}
	o := store.BlastOptOut{TenantID: tenantID, Phone: phone, Source: "manual",
		Reason: reason, CreatedAt: s.now()}
	created, err := s.st.AddBlastOptOut(ctx, o, actor.User.ID)
	if err != nil {
		return nil, false, err
	}
	if !created {
		// Return the existing row (its original source/keyword).
		existing, err := s.st.GetBlastOptOut(ctx, tenantID, phone)
		if err != nil {
			return nil, false, err
		}
		return existing, false, nil
	}
	return &o, true, nil
}

// RemoveOptOut deletes an opt-out ONLY when a strictly newer
// opt-in attestation exists (opted_in_at > opt-out time); absent
// (or cross-tenant) = 404, present but not liftable = 409
// ErrBlastOptOutRemovalRefused. The removal is audited with both
// timestamps. Opt-outs are tenant-wide (no device), so the
// system-admin check is the gate here.
func (s *BlastService) RemoveOptOut(ctx context.Context, actor *store.SessionUser, rawPhone string) error {
	tenantID, err := s.assertBlastSuperAdmin(ctx, actor)
	if err != nil {
		return err
	}
	phone, ok := NormalizeBlastPhone(rawPhone)
	if !ok {
		// A 'lid:<digits>' opt-out can be addressed verbatim.
		if strings.HasPrefix(rawPhone, "lid:") && len(rawPhone) > 4 {
			phone = rawPhone
		} else {
			return store.ErrNotFound
		}
	}
	return s.st.DeleteBlastOptOut(ctx, tenantID, phone, actor.User.ID)
}

// ListOptOuts / ListOptIns are the audit read surfaces
// (tenant-wide, system-admin only).
func (s *BlastService) ListOptOuts(ctx context.Context, actor *store.SessionUser, limit, offset int) ([]store.BlastOptOut, int, error) {
	tenantID, err := s.assertBlastSuperAdmin(ctx, actor)
	if err != nil {
		return nil, 0, err
	}
	limit, offset = NormalizeBlastPage(limit, offset)
	return s.st.ListBlastOptOuts(ctx, tenantID, limit, offset)
}

func (s *BlastService) ListOptIns(ctx context.Context, actor *store.SessionUser, limit, offset int) ([]store.BlastOptIn, int, error) {
	tenantID, err := s.assertBlastSuperAdmin(ctx, actor)
	if err != nil {
		return nil, 0, err
	}
	limit, offset = NormalizeBlastPage(limit, offset)
	return s.st.ListBlastOptIns(ctx, tenantID, limit, offset)
}

// --- Inbound opt-out keyword ---

// blastOptOutKeywords are the stop words recognized on inbound 1:1
// messages (Arabic + English spellings, hamza variants included).
var blastOptOutKeywords = map[string]bool{
	"إيقاف": true, "ايقاف": true, "إلغاء": true, "الغاء": true,
	"stop": true, "unsubscribe": true, "cancel": true,
}

// blastOptOutKeyword matches a SHORT inbound text (≤3 words) that
// is exactly a stop keyword or starts with one ("stop", "إيقاف",
// "stop please"). Longer texts never match — "please stop sending
// me offers" is a conversation, not an opt-out instruction, and
// false positives would silently cut a customer off. Trailing
// punctuation on the keyword is ignored.
func blastOptOutKeyword(text string) (string, bool) {
	words := strings.Fields(strings.ToLower(strings.TrimSpace(text)))
	if len(words) == 0 || len(words) > 3 {
		return "", false
	}
	first := strings.Trim(words[0], ".!؟?،,؛;:")
	if blastOptOutKeywords[first] {
		return first, true
	}
	return "", false
}

// blastStopIntent is a recognized inbound STOP: the opt-out key
// (phone digits, or 'lid:<digits>' when only LID addressing is
// known), the keyword, and any phone/LID pair learned from the
// addressing (for blast_lid_links).
type blastStopIntent struct {
	Key     string
	Keyword string
	Phone   string // resolved phone, "" when LID-only
	LID     string // lid digits, "" when phone-addressed
}

// blastLIDResolver resolves a LID to a phone JID via the device
// client's whatsmeow LID store (client.Store.LIDs.GetPNForLID, the
// pinned whatsmeow's LIDStore; GOWA chatstorage carries no LID map
// Lite can read). Set on the ingest event only for the embedded
// path; remote-gateway events rely on SenderAlt addressing. Runs in
// the ingest worker, never on the whatsmeow event loop.
type blastLIDResolver func(ctx context.Context, lidJID string) (string, error)

// blastStopFromMessage recognizes a 1:1 inbound STOP and resolves
// its identity:
//   - phone chat (@s.whatsapp.net): key = phone; a LID sender/alt
//     is captured as the link pair.
//   - LID chat (@lid): the phone is resolved, in order, from the
//     sender/alt addressing (whatsmeow SenderAlt, captured into
//     IngestEvent.SenderAltJID; webhook sender fields), the device
//     client's whatsmeow LID store (resolveLID), and locally known
//     links/cached pairs (BlastPhoneForLID). When no phone is
//     resolvable, the opt-out is keyed 'lid:<digits>' WITH the
//     device it arrived on: recipients later linked to that LID are
//     blocked individually, and until then Blast sends from that
//     device pause (unresolved_lid_opt_out) rather than risk
//     messaging the stopper — fail closed, documented.
//   - groups/newsletters/status: never an opt-out.
func blastStopFromMessage(ctx context.Context, st *store.Store, tenantID string,
	msg *store.CachedMessage, senderAltJID string, resolveLID blastLIDResolver) (*blastStopIntent, bool) {
	if msg == nil || msg.IsFromMe {
		return nil, false
	}
	keyword, ok := blastOptOutKeyword(msg.Content)
	if !ok {
		return nil, false
	}
	chatJID := msg.ChatJID
	phoneFromJID := func(jid string) (string, bool) {
		if !strings.HasSuffix(jid, "@s.whatsapp.net") {
			return "", false
		}
		return NormalizeBlastPhone(strings.TrimSuffix(jid, "@s.whatsapp.net"))
	}
	lidFromJID := func(jid string) string {
		if strings.HasSuffix(jid, "@lid") {
			return strings.TrimSuffix(jid, "@lid")
		}
		return ""
	}
	intent := &blastStopIntent{Keyword: keyword}
	// Learn any pair the addressing carries.
	for _, jid := range []string{chatJID, msg.SenderJID, senderAltJID} {
		if phone, ok := phoneFromJID(jid); ok && intent.Phone == "" {
			intent.Phone = phone
		}
		if lid := lidFromJID(jid); lid != "" && intent.LID == "" {
			intent.LID = lid
		}
	}
	switch {
	case strings.HasSuffix(chatJID, "@s.whatsapp.net"):
		phone, ok := phoneFromJID(chatJID)
		if !ok {
			return nil, false
		}
		intent.Phone, intent.Key = phone, phone
	case strings.HasSuffix(chatJID, "@lid"):
		intent.LID = lidFromJID(chatJID)
		if intent.Phone == "" && resolveLID != nil {
			if pnJID, err := resolveLID(ctx, chatJID); err == nil {
				if phone, ok := phoneFromJID(pnJID); ok {
					intent.Phone = phone
				}
			}
		}
		if intent.Phone == "" && st != nil {
			if resolved, err := st.BlastPhoneForLID(ctx, tenantID, intent.LID); err == nil {
				intent.Phone = resolved
			}
		}
		if intent.Phone != "" {
			intent.Key = intent.Phone
		} else {
			intent.Key = "lid:" + intent.LID
		}
	default:
		return nil, false // groups/newsletters/status: no 1:1 identity
	}
	return intent, true
}

// errBlastStopRecord marks a STOP outbox write failure: ingestion
// must retry/redeliver, never dedup-swallow the STOP. The embedded
// ingest worker retries the whole event on this error (no whatsmeow
// redelivery exists); the webhook path answers 503 for redelivery;
// a duplicate redelivery still finalizes a recorded pending row,
// and the engine tick finalizes pending rows as the last resort.
var errBlastStopRecord = errors.New("lite blast: record STOP pending failed")

// blastStopRecordHook is a test seam (white-box tests inject a
// first-write failure); nil in production.
var blastStopRecordHook func() error

// recordBlastStopPending durably records the STOP intent in the
// outbox BEFORE the message dedup claim, learns the LID link, and
// withdraws any away reply queued for this chat before the STOP.
// An error here must fail ingestion (retry/redelivery): the message
// is not yet persisted or deduplicated, so a retry can succeed —
// the opt-out is never lost behind a stored message.
func recordBlastStopPending(ctx context.Context, st *store.Store, tenantID, fingerprint string,
	msg *store.CachedMessage, senderAltJID, deviceID, connectionID string,
	resolveLID blastLIDResolver) (*blastStopIntent, error) {
	intent, ok := blastStopFromMessage(ctx, st, tenantID, msg, senderAltJID, resolveLID)
	if !ok {
		return nil, nil
	}
	if blastStopRecordHook != nil {
		if err := blastStopRecordHook(); err != nil {
			return nil, fmt.Errorf("%w: %v", errBlastStopRecord, err)
		}
	}
	if err := st.RecordBlastOptOutPending(ctx, tenantID, intent.Key, intent.Keyword,
		fingerprint, deviceID, connectionID); err != nil {
		return nil, fmt.Errorf("%w: %v", errBlastStopRecord, err)
	}
	if intent.Phone != "" && intent.LID != "" {
		// Best-effort link learning; the pending row already blocks.
		_ = st.LinkBlastLID(ctx, tenantID, intent.Phone, intent.LID)
	}
	// Withdraw a queued away reply for this chat (both addressing
	// forms): a reply scheduled before the STOP must not fire
	// after it. Fire-time opt-out re-check is the backstop.
	jids := []string{msg.ChatJID}
	if intent.Phone != "" {
		jids = append(jids, intent.Phone+"@s.whatsapp.net")
	}
	if intent.LID != "" {
		jids = append(jids, intent.LID+"@lid")
	}
	if _, err := st.DeletePendingAwayRepliesForChat(ctx, tenantID, connectionID, deviceID, jids...); err != nil {
		log.Printf("lite blast: withdraw pending away reply on STOP failed (fire-time check remains): %v", err)
	}
	return intent, nil
}

// finalizeBlastStop moves a pending STOP into blast_opt_outs.
// Failure leaves the pending row (which already blocks sends) for
// the engine tick / a redelivery to retry — never silent loss.
func finalizeBlastStop(ctx context.Context, st *store.Store, tenantID string, intent *blastStopIntent) {
	if intent == nil {
		return
	}
	if _, err := st.FinalizeBlastOptOutPending(ctx, tenantID, intent.Key); err != nil {
		log.Printf("lite blast: inbound opt-out finalize failed (pending row retained, sends blocked): %v", err)
	}
}

// blastPhoneFromChatJID extracts the opt-out key naming a 1:1 chat:
// phone digits for @s.whatsapp.net, 'lid:<digits>' for @lid, "" else.
func blastPhoneFromChatJID(chatJID string) string {
	if strings.HasSuffix(chatJID, "@s.whatsapp.net") {
		phone, _ := NormalizeBlastPhone(strings.TrimSuffix(chatJID, "@s.whatsapp.net"))
		return phone
	}
	if strings.HasSuffix(chatJID, "@lid") {
		return "lid:" + strings.TrimSuffix(chatJID, "@lid")
	}
	return ""
}

// isBlastStopMessage reports whether an inbound message is a STOP
// (used to suppress the away reply: a STOP never gets an automatic
// business-hours response).
func isBlastStopMessage(msg *store.CachedMessage) bool {
	if msg == nil || msg.IsFromMe {
		return false
	}
	if !strings.HasSuffix(msg.ChatJID, "@s.whatsapp.net") &&
		!strings.HasSuffix(msg.ChatJID, "@lid") {
		return false
	}
	_, ok := blastOptOutKeyword(msg.Content)
	return ok
}
