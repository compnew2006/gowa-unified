// Settings service (PR15): the per-tenant settings KV (migration
// 013) behind the settings routes — the legacy single-gateway GOWA
// settings, the inbox policy, the per-device close-ratings settings
// and the per-device call auto-reject settings.
//
// Behaviour oracle: Gowa-Lite @ 0814ff8,
// server/services/auth-settings-handlers.ts (get/put/testGowaSettings),
// server/db/config-repo.ts (get/setGowaConfig),
// server/services/chat-lifecycle-policy.ts (inbox policy),
// server/services/chat-close-rating.ts (close ratings),
// server/services/call-auto-reject.ts (auto-reject).
//
// Tenancy (spec D15/R-T3, R-T4): every key is read/written under the
// caller's tenant; the platform super-admin owns no tenant and is
// denied (ErrNotFound, like the lifecycle service). Per-device keys
// live under the (connection, device) pair — Lite's scopedDeviceKey,
// "connection::device" — resolved through the device service, so a
// cross-tenant device is 404, never 403.
package service

import (
	"context"
	"strconv"
	"encoding/json"
	"net/url"
	"os"
	"strings"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
)

// DefaultRatingPrompt is Lite's DEFAULT_RATING_PROMPT
// (chat-close-rating.ts).
const DefaultRatingPrompt = "شكرًا لتواصلك معنا. قيّم الخدمة بإرسال رقم من 1 إلى 5 (5 = ممتاز).\nThanks for contacting us. Rate our service from 1 to 5 (5 = excellent)."

// DefaultCallAutoRejectMessage is Lite's
// DEFAULT_CALL_AUTO_REJECT_MESSAGE (call-auto-reject.ts).
const DefaultCallAutoRejectMessage = "مرحبًا، هذا الحساب لا يستقبل المكالمات الصوتية أو المرئية. يرجى إرسال رسالتك نصيًا وسنقوم بالرد عليك في أقرب وقت."

// MaxSettingsPromptRunes is Lite's 1000-char cap on the rating
// prompt and the auto-reject reply (validation/schemas.ts).
const MaxSettingsPromptRunes = 1000

// Settings key builders (Lite's ratingSettingKey / ratingPromptKey /
// enabledSettingKey / messageSettingKey, with the pair rendered as
// Lite's scopedDeviceKey: "connection::device").
func closeRatingEnabledKey(connectionID, deviceID string) string {
	return "close_rating_enabled:" + connectionID + "::" + deviceID
}

func closeRatingPromptKey(connectionID, deviceID string) string {
	return "close_rating_prompt:" + connectionID + "::" + deviceID
}

func closeRatingModeKey(connectionID, deviceID string) string {
	return "close_rating_mode:" + connectionID + "::" + deviceID
}

func closeRatingCooldownKey(connectionID, deviceID string) string {
	return "close_rating_cooldown_days:" + connectionID + "::" + deviceID
}

// Rating modes: text (default, existing behaviour) or poll
// (upstream v10.5 native poll, explicit per-device opt-in).
const (
	RatingModeText = "text"
	RatingModePoll = "poll"
)

// DefaultRatingCooldownDays is the poll-rating frequency guardrail:
// a chat is not polled again within this many days of the last
// rating prompt (0 disables the cooldown).
const DefaultRatingCooldownDays = 7

// closeRatingMode reads close_rating_mode:<pair>; absent/invalid
// is text — current tenants see no behaviour change.
func closeRatingMode(ctx context.Context, st *store.Store, tenantID, connectionID, deviceID string) (string, error) {
	val, ok, err := st.GetSetting(ctx, tenantID, closeRatingModeKey(connectionID, deviceID))
	if err != nil {
		return RatingModeText, err
	}
	if ok && val == RatingModePoll {
		return RatingModePoll, nil
	}
	return RatingModeText, nil
}

// closeRatingCooldownDays reads close_rating_cooldown_days:<pair>;
// absent/invalid is the default.
func closeRatingCooldownDays(ctx context.Context, st *store.Store, tenantID, connectionID, deviceID string) (int, error) {
	val, ok, err := st.GetSetting(ctx, tenantID, closeRatingCooldownKey(connectionID, deviceID))
	if err != nil {
		return DefaultRatingCooldownDays, err
	}
	if ok {
		if n, convErr := strconv.Atoi(strings.TrimSpace(val)); convErr == nil && n >= 0 && n <= 365 {
			return n, nil
		}
	}
	return DefaultRatingCooldownDays, nil
}

func callAutoRejectEnabledKey(connectionID, deviceID string) string {
	return "call_auto_reject_enabled:" + connectionID + "::" + deviceID
}

func callAutoRejectMessageKey(connectionID, deviceID string) string {
	return "call_auto_reject_message:" + connectionID + "::" + deviceID
}

// isCloseRatingEnabled reads close_rating_enabled:<pair> (Lite
// isCloseRatingEnabled): absent is disabled.
func isCloseRatingEnabled(ctx context.Context, st *store.Store, tenantID, connectionID, deviceID string) (bool, error) {
	val, ok, err := st.GetSetting(ctx, tenantID, closeRatingEnabledKey(connectionID, deviceID))
	if err != nil {
		return false, err
	}
	return ok && val == "true", nil
}

// closeRatingPrompt reads close_rating_prompt:<pair> (Lite
// getRatingPrompt): the default prompt when nothing custom is stored.
func closeRatingPrompt(ctx context.Context, st *store.Store, tenantID, connectionID, deviceID string) (prompt string, isCustom bool, err error) {
	stored, ok, err := st.GetSetting(ctx, tenantID, closeRatingPromptKey(connectionID, deviceID))
	if err != nil {
		return "", false, err
	}
	clean := strings.TrimSpace(stored)
	if !ok || clean == "" || clean == DefaultRatingPrompt {
		return DefaultRatingPrompt, false, nil
	}
	return clean, true, nil
}

// SettingsService serves the settings routes over the KV.
type SettingsService struct {
	st       *store.Store
	gateways *GatewayService
	devices  *DeviceService
}

// NewSettingsService builds the service. gateways serves the GOWA
// probe + the connection the legacy settings read/write through;
// devices resolves per-device settings to their (connection, device)
// pair.
func NewSettingsService(st *store.Store, gateways *GatewayService, devices *DeviceService) *SettingsService {
	return &SettingsService{st: st, gateways: gateways, devices: devices}
}

// tenantForSettings resolves the caller's tenant. The platform
// super-admin owns no tenant and is denied here (fail closed, like
// the lifecycle service).
func (s *SettingsService) tenantForSettings(ctx context.Context) (string, error) {
	tenantID, isSuper, err := TenantFromSession(ctx)
	if err != nil {
		return "", err
	}
	if isSuper {
		return "", store.ErrNotFound
	}
	return tenantID, nil
}

// resolveSettingsDevice resolves a device to its (connection,
// storage) pair (Lite resolveOwnedDeviceConnection): a device the
// caller's tenant does not own is ErrNotFound.
func (s *SettingsService) resolveSettingsDevice(ctx context.Context, deviceID, connectionID string) (connID, storageID string, err error) {
	target, err := s.devices.ResolveDevice(ctx, deviceID, connectionID)
	if err != nil {
		return "", "", err
	}
	return target.ConnectionID, target.StorageID, nil
}

// --- Legacy single-gateway GOWA settings ---

// GowaSettings is the GET/PUT /api/settings/gowa shape (Lite
// auth-settings-handlers.ts): credentials never leave the server,
// only has_password.
type GowaSettings struct {
	URL         string `json:"gowa_url"`
	Username    string `json:"gowa_username"`
	HasPassword bool   `json:"has_password"`
}

// GowaSettingsInput is the PUT / POST test body (Lite
// update/testGowaSettingsSchema). URL/Username nil means "" on PUT
// (the schema defaults) and "reuse the saved value" on test;
// Password nil means "keep the saved password" on PUT.
type GowaSettingsInput struct {
	URL           *string `json:"gowa_url"`
	Username      *string `json:"gowa_username"`
	Password      *string `json:"gowa_password"`
	ClearPassword bool    `json:"clear_password"`
}

// envGowaConfig is the operator's env GOWA credentials, exposed
// ONLY in a sole-tenant deployment (F-19): the env fallback is the
// operator's own gateway, and in a hosted multi-tenant deployment
// every tenant without its own config was handed the operator's
// URL/username (and could probe with the operator's password via
// the test endpoint). With more than one tenant, no tenant gets
// env values — each configures its own connection. A tenant-count
// error also withholds them (fail closed).
func (s *SettingsService) envGowaConfig(ctx context.Context) (url, username, password string) {
	tenants, err := s.st.ListTenants(ctx)
	if err != nil || len(tenants) != 1 {
		return "", "", ""
	}
	return strings.TrimRight(strings.TrimSpace(os.Getenv("GOWA_URL")), "/"),
		strings.TrimSpace(os.Getenv("GOWA_USERNAME")),
		os.Getenv("GOWA_PASSWORD")
}

// gowaConfig is Lite's getGowaConfig: the legacy KV keys win when
// any is present; otherwise the first ENABLED registry connection;
// otherwise the bootstrap-only env fallback (sole-tenant only).
func (s *SettingsService) gowaConfig(ctx context.Context, tenantID string) (url, username, password string, hasPassword bool, err error) {
	storedURL, hasURL, err := s.st.GetSetting(ctx, tenantID, "gowa_url")
	if err != nil {
		return "", "", "", false, err
	}
	storedUsername, hasUsername, err := s.st.GetSetting(ctx, tenantID, "gowa_username")
	if err != nil {
		return "", "", "", false, err
	}
	storedPassword, hasPasswordKey, err := s.st.GetSetting(ctx, tenantID, "gowa_password")
	if err != nil {
		return "", "", "", false, err
	}
	if hasURL || hasUsername || hasPasswordKey {
		envURL, envUsername, envPassword := s.envGowaConfig(ctx)
		url = storedURL
		if !hasURL {
			url = envURL
		}
		url = strings.TrimRight(strings.TrimSpace(url), "/")
		username = storedUsername
		if !hasUsername {
			username = envUsername
		}
		username = strings.TrimSpace(username)
		password = envPassword
		if hasPasswordKey && storedPassword != "" {
			// Loud, never an empty password (L-04): a missing/rotated
			// key must surface, not silently drop the credential.
			if plain, decErr := decryptSecret(storedPassword, s.gateways.keyPath); decErr != nil {
				return "", "", "", false, decErr
			} else {
				password = plain
			}
		}
		return url, username, password, password != "", nil
	}
	conns, err := s.gateways.ListConnections(ctx)
	if err != nil {
		return "", "", "", false, err
	}
	for _, conn := range conns {
		if !conn.Enabled {
			continue
		}
		_, savedPassword, _, err := s.gateways.connectionWithCredentials(ctx, conn.ID)
		if err != nil {
			return "", "", "", false, err
		}
		return conn.URL, conn.Username, savedPassword, savedPassword != "", nil
	}
	envURL, envUsername, envPassword := s.envGowaConfig(ctx)
	return envURL, envUsername, envPassword, envPassword != "", nil
}

// GetGowaSettings returns the legacy single-gateway config (Lite
// getGowaSettings).
func (s *SettingsService) GetGowaSettings(ctx context.Context) (*GowaSettings, error) {
	tenantID, err := s.tenantForSettings(ctx)
	if err != nil {
		return nil, err
	}
	url, username, password, _, err := s.gowaConfig(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	return &GowaSettings{URL: url, Username: username, HasPassword: password != ""}, nil
}

// UpdateGowaSettings saves the legacy config (Lite putGowaSettings +
// setGowaConfig): with an enabled connection the row is updated in
// place (write-through, no probe — Lite does not probe on save);
// with no connection the legacy KV keys are written.
func (s *SettingsService) UpdateGowaSettings(ctx context.Context, in GowaSettingsInput) (*GowaSettings, error) {
	tenantID, err := s.tenantForSettings(ctx)
	if err != nil {
		return nil, err
	}
	url := ""
	if in.URL != nil {
		url = strings.TrimSpace(*in.URL)
	}
	username := ""
	if in.Username != nil {
		username = strings.TrimSpace(*in.Username)
	}
	if url != "" {
		clean, err := ValidateGowaURL(url)
		if err != nil {
			return nil, err
		}
		url = clean
	}
	conns, err := s.gateways.ListConnections(ctx)
	if err != nil {
		return nil, err
	}
	for _, conn := range conns {
		if !conn.Enabled {
			continue
		}
		row, err := s.st.GetGatewayConnection(ctx, tenantID, conn.ID)
		if err != nil {
			return nil, err
		}
		// Validate the credential side before writing anything
		// (L-04): a kept password that no longer decrypts (rotated
		// GOWA_SETTINGS_SECRET, lost key file) or a new password
		// that cannot be encrypted must fail the whole update, not
		// leave the URL/username half-saved.
		passwordEnc, err := s.validatedPasswordEnc(ctx, in, row.PasswordEnc)
		if err != nil {
			return nil, err
		}
		row.URL = strings.TrimRight(url, "/")
		row.Username = username
		row.PasswordEnc = passwordEnc
		if err := s.st.UpdateGatewayConnection(ctx, row); err != nil {
			return nil, err
		}
		return s.GetGowaSettings(ctx)
	}
	storedPassword, _, err := s.st.GetSetting(ctx, tenantID, "gowa_password")
	if err != nil {
		return nil, err
	}
	passwordEnc, err := s.validatedPasswordEnc(ctx, in, storedPassword)
	if err != nil {
		return nil, err
	}
	if err := s.st.SetSetting(ctx, tenantID, "gowa_url", strings.TrimRight(url, "/")); err != nil {
		return nil, err
	}
	if err := s.st.SetSetting(ctx, tenantID, "gowa_username", username); err != nil {
		return nil, err
	}
	if in.ClearPassword || in.Password != nil {
		if err := s.st.SetSetting(ctx, tenantID, "gowa_password", passwordEnc); err != nil {
			return nil, err
		}
	}
	return s.GetGowaSettings(ctx)
}

// validatedPasswordEnc resolves the password_enc value an update
// will store, proving it usable before any write happens: clearing
// stores "", a new password is encrypted now (failing here, not
// after the URL/username writes), and a kept password must still
// decrypt under the current key material.
func (s *SettingsService) validatedPasswordEnc(ctx context.Context, in GowaSettingsInput, storedEnc string) (string, error) {
	if in.ClearPassword {
		return "", nil
	}
	if in.Password != nil {
		return encryptSecret(*in.Password, s.gateways.keyPath, s.gateways.secretsExist(ctx))
	}
	if _, err := decryptSecret(storedEnc, s.gateways.keyPath); err != nil {
		return "", err
	}
	return storedEnc, nil
}

// TestGowaSettings probes a candidate GOWA config (Lite
// testGowaSettings) reusing PR4's gateway probe — no second prober.
// Body fields override the saved config; the saved credentials are
// reused only when the tested URL matches the saved one (Lite
// canReuseSavedGowaCredentials). A probe failure is in the result,
// never an error.
func (s *SettingsService) TestGowaSettings(ctx context.Context, in GowaSettingsInput) (ProbeResult, error) {
	tenantID, err := s.tenantForSettings(ctx)
	if err != nil {
		return ProbeResult{}, err
	}
	savedURL, savedUsername, savedPassword, _, err := s.gowaConfig(ctx, tenantID)
	if err != nil {
		return ProbeResult{}, err
	}
	url := savedURL
	if in.URL != nil && strings.TrimSpace(*in.URL) != "" {
		url = strings.TrimRight(strings.TrimSpace(*in.URL), "/")
	}
	canReuse := sameOrigin(url, savedURL)
	username := ""
	if in.Username != nil {
		username = *in.Username
	} else if canReuse {
		username = savedUsername
	}
	password := ""
	if in.Password != nil {
		password = *in.Password
	} else if canReuse {
		password = savedPassword
	}
	probe, err := s.gateways.TestCandidate(ctx, GatewayConnectionInput{URL: url, Username: username, Password: password})
	if err != nil {
		return ProbeResult{OK: false, Error: err.Error(), Code: "PROBE_FAILED"}, nil
	}
	return probe, nil
}

// sameOrigin mirrors Lite's hasSameOrigin (server/security.ts):
// the URL origins are equal; true when either side is empty, so a
// missing URL never blocks credential reuse.
func sameOrigin(a, b string) bool {
	a = strings.TrimSpace(a)
	b = strings.TrimSpace(b)
	if a == "" || b == "" {
		return true
	}
	ua, err := url.Parse(a)
	if err != nil {
		return false
	}
	ub, err := url.Parse(b)
	if err != nil {
		return false
	}
	return urlOrigin(ua) == urlOrigin(ub)
}

// urlOrigin is the URL origin (scheme + host, default ports dropped),
// the way Lite's URL.origin compares two URLs.
func urlOrigin(u *url.URL) string {
	host := strings.ToLower(u.Hostname())
	if port := u.Port(); port != "" &&
		!((u.Scheme == "http" && port == "80") || (u.Scheme == "https" && port == "443")) {
		host += ":" + port
	}
	return strings.ToLower(u.Scheme) + "://" + host
}

// --- Inbox policy ---

// InboxPolicy is Lite's InboxPolicy (chat-lifecycle-policy.ts).
type InboxPolicy struct {
	UnassignedReplyPolicy string `json:"unassigned_reply_policy"`
	ClosedReplyPolicy     string `json:"closed_reply_policy"`
}

var (
	validUnassignedPolicies = map[string]bool{
		"auto_claim": true, "allow_without_claim": true, "require_claim": true,
	}
	validClosedPolicies = map[string]bool{
		"block": true, "reopen_and_claim": true,
	}
)

// GetInboxPolicy returns the tenant's inbox policy (Lite
// getInboxPolicy): the defaults when nothing is stored, and a
// corrupt stored value also falls back to the defaults.
func (s *SettingsService) GetInboxPolicy(ctx context.Context) (*InboxPolicy, error) {
	tenantID, err := s.tenantForSettings(ctx)
	if err != nil {
		return nil, err
	}
	return readInboxPolicy(ctx, s.st, tenantID)
}

// readInboxPolicy reads one tenant's stored inbox policy (shared
// by GetInboxPolicy and the send-path enforcement, which already
// holds the tenant id).
func readInboxPolicy(ctx context.Context, st *store.Store, tenantID string) (*InboxPolicy, error) {
	policy := &InboxPolicy{UnassignedReplyPolicy: "auto_claim", ClosedReplyPolicy: "block"}
	raw, ok, err := st.GetSetting(ctx, tenantID, "inbox_policy")
	if err != nil {
		return nil, err
	}
	if !ok || strings.TrimSpace(raw) == "" {
		return policy, nil
	}
	var parsed InboxPolicy
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		return policy, nil
	}
	if validUnassignedPolicies[parsed.UnassignedReplyPolicy] {
		policy.UnassignedReplyPolicy = parsed.UnassignedReplyPolicy
	}
	if validClosedPolicies[parsed.ClosedReplyPolicy] {
		policy.ClosedReplyPolicy = parsed.ClosedReplyPolicy
	}
	return policy, nil
}

// UpdateInboxPolicy patches the tenant's inbox policy (Lite
// updateInboxPolicy): nil fields keep the current value; an invalid
// value is a 400.
func (s *SettingsService) UpdateInboxPolicy(ctx context.Context, unassigned, closed *string) (*InboxPolicy, error) {
	tenantID, err := s.tenantForSettings(ctx)
	if err != nil {
		return nil, err
	}
	policy, err := s.GetInboxPolicy(ctx)
	if err != nil {
		return nil, err
	}
	if unassigned != nil {
		if !validUnassignedPolicies[*unassigned] {
			return nil, &ValidationError{Msg: "سياسة الرد على المحادثات غير المستلمة غير صالحة"}
		}
		policy.UnassignedReplyPolicy = *unassigned
	}
	if closed != nil {
		if !validClosedPolicies[*closed] {
			return nil, &ValidationError{Msg: "سياسة الرد على المحادثات المغلقة غير صالحة"}
		}
		policy.ClosedReplyPolicy = *closed
	}
	raw, err := json.Marshal(policy)
	if err != nil {
		return nil, err
	}
	if err := s.st.SetSetting(ctx, tenantID, "inbox_policy", string(raw)); err != nil {
		return nil, err
	}
	return policy, nil
}

// --- Per-device close ratings ---

// CloseRatingsSettings is Lite's getAccountCloseRatings shape
// (chat-close-rating.ts) plus the device id.
type CloseRatingsSettings struct {
	DeviceID          string                      `json:"device_id"`
	Enabled           bool                        `json:"enabled"`
	Mode              string                      `json:"mode"`
	CooldownDays      int                         `json:"cooldown_days"`
	WebhookConfigured bool                        `json:"webhook_configured"`
	PromptMessage     string                      `json:"prompt_message"`
	DefaultPrompt     string                      `json:"default_prompt"`
	IsCustomPrompt    bool                        `json:"is_custom_prompt"`
	Count             int                         `json:"count"`
	Average           float64                     `json:"average"`
	ByUser            []store.AccountRatingByUser `json:"by_user"`
	Recent            []store.AccountRatingRecent `json:"recent"`
}

// webhookConfiguredFor reports whether rating replies can arrive
// for a device. Lite checks the GOWA_WEBHOOK_SECRET env; Go has no
// such env — the equivalent is the connection's webhook secret (the
// embedded connection delivers replies through the live event sink,
// so it is always configured).
func (s *SettingsService) webhookConfiguredFor(ctx context.Context, tenantID, connID string) bool {
	if connID == "" {
		return true
	}
	row, err := s.st.GetGatewayConnection(ctx, tenantID, connID)
	if err != nil {
		return false
	}
	return row.WebhookSecretEnc != ""
}

// GetCloseRatings returns one device's close-rating settings +
// report (Lite getAccountCloseRatings).
func (s *SettingsService) GetCloseRatings(ctx context.Context, deviceID, connectionID string) (*CloseRatingsSettings, error) {
	tenantID, err := s.tenantForSettings(ctx)
	if err != nil {
		return nil, err
	}
	connID, storageID, err := s.resolveSettingsDevice(ctx, deviceID, connectionID)
	if err != nil {
		return nil, err
	}
	enabled, err := isCloseRatingEnabled(ctx, s.st, tenantID, connID, storageID)
	if err != nil {
		return nil, err
	}
	prompt, isCustom, err := closeRatingPrompt(ctx, s.st, tenantID, connID, storageID)
	if err != nil {
		return nil, err
	}
	mode, err := closeRatingMode(ctx, s.st, tenantID, connID, storageID)
	if err != nil {
		return nil, err
	}
	cooldown, err := closeRatingCooldownDays(ctx, s.st, tenantID, connID, storageID)
	if err != nil {
		return nil, err
	}
	data, err := s.st.GetAccountRatingData(ctx, tenantID, connID, storageID)
	if err != nil {
		return nil, err
	}
	return &CloseRatingsSettings{
		DeviceID:          storageID,
		Enabled:           enabled,
		Mode:              mode,
		CooldownDays:      cooldown,
		WebhookConfigured: s.webhookConfiguredFor(ctx, tenantID, connID),
		PromptMessage:     prompt,
		DefaultPrompt:     DefaultRatingPrompt,
		IsCustomPrompt:    isCustom,
		Count:             data.Count,
		Average:           data.Average,
		ByUser:            data.ByUser,
		Recent:            data.Recent,
	}, nil
}

// UpdateCloseRatings patches one device's close-rating settings
// (Lite updateAccountCloseRatingSettings): a prompt equal to the
// default (or empty) deletes the custom key.
func (s *SettingsService) UpdateCloseRatings(ctx context.Context, deviceID, connectionID string, enabled *bool, prompt *string, mode *string, cooldownDays *int) (*CloseRatingsSettings, error) {
	tenantID, err := s.tenantForSettings(ctx)
	if err != nil {
		return nil, err
	}
	connID, storageID, err := s.resolveSettingsDevice(ctx, deviceID, connectionID)
	if err != nil {
		return nil, err
	}
	if enabled == nil && prompt == nil && mode == nil && cooldownDays == nil {
		return nil, &ValidationError{Msg: "يرجى تحديد إعداد واحد على الأقل للتحديث"}
	}
	if mode != nil && *mode != RatingModeText && *mode != RatingModePoll {
		return nil, &ValidationError{Msg: "وضع التقييم يجب أن يكون text أو poll"}
	}
	if cooldownDays != nil && (*cooldownDays < 0 || *cooldownDays > 365) {
		return nil, &ValidationError{Msg: "فترة الانتظار بين التقييمات يجب أن تكون بين 0 و365 يوم"}
	}
	if enabled != nil {
		val := "false"
		if *enabled {
			val = "true"
		}
		if err := s.st.SetSetting(ctx, tenantID, closeRatingEnabledKey(connID, storageID), val); err != nil {
			return nil, err
		}
	}
	if prompt != nil {
		clean := strings.TrimSpace(*prompt)
		if len([]rune(clean)) > MaxSettingsPromptRunes {
			return nil, &ValidationError{Msg: "نص رسالة التقييم طويل جدًا (الحد الأقصى 1000 حرف)"}
		}
		if clean == "" || clean == DefaultRatingPrompt {
			if err := s.st.DeleteSetting(ctx, tenantID, closeRatingPromptKey(connID, storageID)); err != nil {
				return nil, err
			}
		} else if err := s.st.SetSetting(ctx, tenantID, closeRatingPromptKey(connID, storageID), clean); err != nil {
			return nil, err
		}
	}
	if mode != nil {
		if err := s.st.SetSetting(ctx, tenantID, closeRatingModeKey(connID, storageID), *mode); err != nil {
			return nil, err
		}
	}
	if cooldownDays != nil {
		if err := s.st.SetSetting(ctx, tenantID, closeRatingCooldownKey(connID, storageID), strconv.Itoa(*cooldownDays)); err != nil {
			return nil, err
		}
	}
	return s.GetCloseRatings(ctx, deviceID, connectionID)
}

// --- Per-device call auto-reject ---

// CallAutoRejectSettings is Lite's CallAutoRejectSettings
// (call-auto-reject.ts) plus the device id.
type CallAutoRejectSettings struct {
	DeviceID          string                     `json:"device_id"`
	Enabled           bool                       `json:"enabled"`
	WebhookConfigured bool                       `json:"webhook_configured"`
	ReplyMessage      string                     `json:"reply_message"`
	DefaultMessage    string                     `json:"default_message"`
	IsCustomMessage   bool                       `json:"is_custom_message"`
	Recent            []store.CallRejectLogEntry `json:"recent"`
}

// callAutoRejectMessage reads call_auto_reject_message:<pair> (Lite
// getCallAutoRejectMessage): the default when nothing custom is stored.
func callAutoRejectMessage(ctx context.Context, st *store.Store, tenantID, connectionID, deviceID string) (message string, isCustom bool, err error) {
	stored, ok, err := st.GetSetting(ctx, tenantID, callAutoRejectMessageKey(connectionID, deviceID))
	if err != nil {
		return "", false, err
	}
	clean := strings.TrimSpace(stored)
	if !ok || clean == "" || clean == DefaultCallAutoRejectMessage {
		return DefaultCallAutoRejectMessage, false, nil
	}
	return clean, true, nil
}

// GetCallAutoReject returns one device's auto-reject settings +
// recent log (Lite getCallAutoRejectSettings).
func (s *SettingsService) GetCallAutoReject(ctx context.Context, deviceID, connectionID string) (*CallAutoRejectSettings, error) {
	tenantID, err := s.tenantForSettings(ctx)
	if err != nil {
		return nil, err
	}
	connID, storageID, err := s.resolveSettingsDevice(ctx, deviceID, connectionID)
	if err != nil {
		return nil, err
	}
	val, ok, err := s.st.GetSetting(ctx, tenantID, callAutoRejectEnabledKey(connID, storageID))
	if err != nil {
		return nil, err
	}
	message, isCustom, err := callAutoRejectMessage(ctx, s.st, tenantID, connID, storageID)
	if err != nil {
		return nil, err
	}
	recent, err := s.st.ListRecentCallRejections(ctx, tenantID, connID, storageID)
	if err != nil {
		return nil, err
	}
	return &CallAutoRejectSettings{
		DeviceID:          storageID,
		Enabled:           ok && val == "true",
		WebhookConfigured: s.webhookConfiguredFor(ctx, tenantID, connID),
		ReplyMessage:      message,
		DefaultMessage:    DefaultCallAutoRejectMessage,
		IsCustomMessage:   isCustom,
		Recent:            recent,
	}, nil
}

// UpdateCallAutoReject patches one device's auto-reject settings
// (Lite updateCallAutoRejectSettings): reset_message deletes the
// custom message; a message equal to the default deletes it too.
func (s *SettingsService) UpdateCallAutoReject(ctx context.Context, deviceID, connectionID string, enabled *bool, replyMessage *string, resetMessage bool) (*CallAutoRejectSettings, error) {
	tenantID, err := s.tenantForSettings(ctx)
	if err != nil {
		return nil, err
	}
	connID, storageID, err := s.resolveSettingsDevice(ctx, deviceID, connectionID)
	if err != nil {
		return nil, err
	}
	if enabled == nil && replyMessage == nil && !resetMessage {
		return nil, &ValidationError{Msg: "يرجى تحديد إعداد واحد على الأقل للتحديث"}
	}
	if enabled != nil {
		val := "false"
		if *enabled {
			val = "true"
		}
		if err := s.st.SetSetting(ctx, tenantID, callAutoRejectEnabledKey(connID, storageID), val); err != nil {
			return nil, err
		}
	}
	if resetMessage {
		if err := s.st.DeleteSetting(ctx, tenantID, callAutoRejectMessageKey(connID, storageID)); err != nil {
			return nil, err
		}
	} else if replyMessage != nil {
		clean := strings.TrimSpace(*replyMessage)
		if len([]rune(clean)) > MaxSettingsPromptRunes {
			return nil, &ValidationError{Msg: "نص رسالة الرد طويل جدًا (الحد الأقصى 1000 حرف)"}
		}
		if clean == "" || clean == DefaultCallAutoRejectMessage {
			if err := s.st.DeleteSetting(ctx, tenantID, callAutoRejectMessageKey(connID, storageID)); err != nil {
				return nil, err
			}
		} else if err := s.st.SetSetting(ctx, tenantID, callAutoRejectMessageKey(connID, storageID), clean); err != nil {
			return nil, err
		}
	}
	return s.GetCallAutoReject(ctx, deviceID, connectionID)
}

// firstNonEmpty lives in gateway.go (same package).
