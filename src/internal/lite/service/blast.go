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
//     at preview, at creation, and again immediately before each
//     send.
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
	blastPreviewExcludedCap        = 1000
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
)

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
	return p != nil && p.BlastEnabled &&
		p.BlastDailyCapPerDevice > 0 && p.BlastDailyCapTenant > 0 &&
		p.BlastMaxRecipientsPerCampaign > 0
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

	startOnce sync.Once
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

// NewBlastService builds the service. The engine does not run until
// StartEngine (wired lazily from RegisterSendRoutes) or a test calls
// RunBlastTick directly.
func NewBlastService(st *store.Store, devices *DeviceService, sender BlastSender, opts ...BlastOption) *BlastService {
	svc := &BlastService{
		st: st, devices: devices, sender: sender,
		now: time.Now, jitter: blastRandomJitter,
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

// resolveBlastDevice resolves a device for the caller with tenant
// scoping (cross-tenant → 404 from ResolveDevice) and the device
// grant parity check every other device surface applies.
func (s *BlastService) resolveBlastDevice(ctx context.Context, actor *store.SessionUser,
	deviceID, connectionID string) (*ResolvedDevice, error) {
	deviceID = strings.TrimSpace(deviceID)
	if deviceID == "" {
		return nil, &ValidationError{Msg: "device_id is required"}
	}
	target, err := s.devices.ResolveDevice(ctx, deviceID, strings.TrimSpace(connectionID))
	if err != nil {
		return nil, err
	}
	if err := assertDeviceGrantAny(actor, target.ConnectionID,
		target.StorageID, target.GatewayID, target.SlotID, deviceID); err != nil {
		return nil, err
	}
	return target, nil
}

// --- Status ---

// BlastStatus is GET /blast/status.
type BlastStatus struct {
	Enabled            bool
	DailyCapPerDevice  int
	DailyCapTenant     int
	MaxRecipients      int
	UsageDate          string
	UsageTenant        int
	UsagePerDevice     []store.BlastUsageRow
	MinIntervalSeconds int
	MaxIntervalSeconds int
}

// Status reports plan enablement, caps, and today's reserved usage.
func (s *BlastService) Status(ctx context.Context) (*BlastStatus, error) {
	tenantID, isSuper, err := TenantFromSession(ctx)
	if err != nil || isSuper {
		return nil, ErrNoTenant
	}
	_, plan, err := s.tenantPlan(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	out := &BlastStatus{
		MinIntervalSeconds: BlastMinIntervalSeconds,
		MaxIntervalSeconds: BlastMaxIntervalSeconds,
		UsagePerDevice:     []store.BlastUsageRow{},
	}
	if plan != nil {
		out.Enabled = blastPlanEnabled(plan)
		out.DailyCapPerDevice = plan.BlastDailyCapPerDevice
		out.DailyCapTenant = plan.BlastDailyCapTenant
		out.MaxRecipients = plan.BlastMaxRecipientsPerCampaign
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
// invalid_phone → duplicate → missing_opt_in → opted_out → blocked
// → missing_variable → over_campaign_cap. campaignCap <= 0 means no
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
			case row.OptInSource == "" || len(row.OptInSource) > 200 || !parsed || optInAt.After(now):
				// No source, unparseable, or future-dated consent is
				// not evidence of opt-in.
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
		case optedOut[row.Phone]:
			row.Reason = "opted_out"
		case blocked[row.Phone+"@s.whatsapp.net"]:
			row.Reason = "blocked"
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

// Preview validates a would-be campaign without writing anything.
func (s *BlastService) Preview(ctx context.Context, actor *store.SessionUser,
	deviceID, connectionID, template, csvText string) (*BlastPreview, error) {
	tenantID, isSuper, err := TenantFromSession(ctx)
	if err != nil || isSuper {
		return nil, ErrNoTenant
	}
	target, err := s.resolveBlastDevice(ctx, actor, deviceID, connectionID)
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
		campaignCap = plan.BlastMaxRecipientsPerCampaign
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
		if len(out.Excluded) < blastPreviewExcludedCap {
			phone := row.Phone
			if phone == "" {
				phone = row.PhoneRaw
			}
			out.Excluded = append(out.Excluded, BlastExcludedRow{Row: row.RowNum, Phone: phone, Reason: row.Reason})
		}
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
	tenantID, isSuper, err := TenantFromSession(ctx)
	if err != nil || isSuper {
		return nil, false, ErrNoTenant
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
	if in.ScheduledAt != nil && !in.ScheduledAt.After(now) {
		return nil, false, &ValidationError{Msg: "scheduled_at must be in the future"}
	}
	hash := blastContentHash(in, interval)

	// Idempotent replay before any other gate: a retry of an
	// accepted campaign returns it even if the plan changed since.
	if existing, err := s.st.GetBlastCampaignByIdempotencyKey(ctx, tenantID, key); err == nil {
		if existing.ContentHash != hash {
			return nil, false, ErrBlastIdempotencyConflict
		}
		return existing, false, nil
	} else if !errors.Is(err, store.ErrNotFound) {
		return nil, false, err
	}

	target, err := s.resolveBlastDevice(ctx, actor, in.DeviceID, in.ConnectionID)
	if err != nil {
		return nil, false, err
	}
	_, plan, err := s.tenantPlan(ctx, tenantID)
	if err != nil {
		return nil, false, err
	}
	if !blastPlanEnabled(plan) {
		return nil, false, ErrBlastNotEnabled
	}
	rows, err := s.analyzeBlastRows(ctx, tenantID, target, in.Template, in.CSVText,
		plan.BlastMaxRecipientsPerCampaign)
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
			})
		}
		status := ""
		switch row.Reason {
		case "":
			status = "pending"
		case "opted_out":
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

// ListCampaigns returns the tenant's campaigns with counts.
func (s *BlastService) ListCampaigns(ctx context.Context, limit, offset int) ([]*store.BlastCampaign, error) {
	tenantID, isSuper, err := TenantFromSession(ctx)
	if err != nil || isSuper {
		return nil, ErrNoTenant
	}
	return s.st.ListBlastCampaigns(ctx, tenantID, clampBlastLimit(limit), max(offset, 0))
}

// GetCampaign returns one campaign plus a page of recipients.
func (s *BlastService) GetCampaign(ctx context.Context, id string, limit, offset int) (
	*store.BlastCampaign, []*store.BlastRecipient, int, error) {
	tenantID, isSuper, err := TenantFromSession(ctx)
	if err != nil || isSuper {
		return nil, nil, 0, ErrNoTenant
	}
	campaign, err := s.st.GetBlastCampaign(ctx, tenantID, id)
	if err != nil {
		return nil, nil, 0, err
	}
	recipients, total, err := s.st.ListBlastRecipients(ctx, tenantID, id, clampBlastLimit(limit), max(offset, 0))
	return campaign, recipients, total, err
}

func clampBlastLimit(limit int) int {
	if limit <= 0 {
		return 100
	}
	return min(limit, 500)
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
	tenantID, isSuper, err := TenantFromSession(ctx)
	if err != nil || isSuper {
		return nil, ErrNoTenant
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
	tenantID, isSuper, err := TenantFromSession(ctx)
	if err != nil || isSuper {
		return nil, false, ErrNoTenant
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

// RemoveOptOut deletes an opt-out; absent (or cross-tenant) = 404.
func (s *BlastService) RemoveOptOut(ctx context.Context, actor *store.SessionUser, rawPhone string) error {
	tenantID, isSuper, err := TenantFromSession(ctx)
	if err != nil || isSuper {
		return ErrNoTenant
	}
	phone, ok := NormalizeBlastPhone(rawPhone)
	if !ok {
		return store.ErrNotFound
	}
	deleted, err := s.st.DeleteBlastOptOut(ctx, tenantID, phone, actor.User.ID)
	if err != nil {
		return err
	}
	if !deleted {
		return store.ErrNotFound
	}
	return nil
}

// ListOptOuts / ListOptIns are the audit read surfaces.
func (s *BlastService) ListOptOuts(ctx context.Context, limit, offset int) ([]store.BlastOptOut, int, error) {
	tenantID, isSuper, err := TenantFromSession(ctx)
	if err != nil || isSuper {
		return nil, 0, ErrNoTenant
	}
	return s.st.ListBlastOptOuts(ctx, tenantID, clampBlastLimit(limit), max(offset, 0))
}

func (s *BlastService) ListOptIns(ctx context.Context, limit, offset int) ([]store.BlastOptIn, int, error) {
	tenantID, isSuper, err := TenantFromSession(ctx)
	if err != nil || isSuper {
		return nil, 0, ErrNoTenant
	}
	return s.st.ListBlastOptIns(ctx, tenantID, clampBlastLimit(limit), max(offset, 0))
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

// recordInboundBlastOptOut is called from EventIngest.Ingest for
// every persisted inbound 1:1 message. It records the opt-out
// (tenant from the device, phone from the chat JID) with an audit
// row and sends NO automatic reply. Fail-silent by contract: an
// opt-out write failure is logged, never blocks ingestion.
func recordInboundBlastOptOut(ctx context.Context, st *store.Store, tenantID string, msg *store.CachedMessage) {
	if msg == nil || msg.IsFromMe {
		return
	}
	chatJID := msg.ChatJID
	if !strings.HasSuffix(chatJID, "@s.whatsapp.net") {
		return // groups/newsletters/status/LID: no trustworthy phone
	}
	keyword, ok := blastOptOutKeyword(msg.Content)
	if !ok {
		return
	}
	phone, ok := NormalizeBlastPhone(strings.TrimSuffix(chatJID, "@s.whatsapp.net"))
	if !ok {
		return
	}
	if _, err := st.AddBlastOptOut(ctx, store.BlastOptOut{
		TenantID: tenantID, Phone: phone, Source: "inbound_keyword", Keyword: keyword,
	}, 0); err != nil {
		log.Printf("lite blast: inbound opt-out record failed: %v", err)
	}
}
