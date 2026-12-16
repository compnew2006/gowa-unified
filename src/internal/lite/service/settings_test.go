// PR15 (settings): inbox-policy, GOWA settings, close-ratings and
// call auto-reject settings over the per-tenant settings KV
// (migration 013). Behaviour oracle: Gowa-Lite @ 0814ff8,
// server/services/chat-lifecycle-policy.ts,
// server/services/auth-settings-handlers.ts,
// server/services/chat-close-rating.ts,
// server/services/call-auto-reject.ts.
package service_test

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

func newSettingsEnv(t *testing.T) (*lifeEnv, *service.SettingsService) {
	t.Helper()
	env := newLifeEnv(t)
	svc := service.NewSettingsService(env.st, env.gateways, env.devices)
	return env, svc
}

func strptr(s string) *string { return &s }
func boolptr(b bool) *bool    { return &b }

// TestSettingsInboxPolicy: defaults are auto_claim/block (Lite
// DEFAULT_INBOX_POLICY); invalid values are 400s; a partial update
// keeps the other field; values are per-tenant.
func TestSettingsInboxPolicy(t *testing.T) {
	env, svc := newSettingsEnv(t)

	got, err := svc.GetInboxPolicy(env.ctxA)
	require.NoError(t, err)
	require.Equal(t, "auto_claim", got.UnassignedReplyPolicy)
	require.Equal(t, "block", got.ClosedReplyPolicy)

	_, err = svc.UpdateInboxPolicy(env.ctxA, strptr("nope"), nil)
	var valErr *service.ValidationError
	require.ErrorAs(t, err, &valErr)
	_, err = svc.UpdateInboxPolicy(env.ctxA, nil, strptr("nope"))
	require.ErrorAs(t, err, &valErr)

	updated, err := svc.UpdateInboxPolicy(env.ctxA, strptr("require_claim"), nil)
	require.NoError(t, err)
	require.Equal(t, "require_claim", updated.UnassignedReplyPolicy)
	require.Equal(t, "block", updated.ClosedReplyPolicy)

	// Tenant B still sees the defaults.
	gotB, err := svc.GetInboxPolicy(env.ctxB)
	require.NoError(t, err)
	require.Equal(t, "auto_claim", gotB.UnassignedReplyPolicy)
}

// TestSettingsGowaNoConnection: with no gateway connection the legacy
// KV keys hold the single-gateway config (Lite setGowaConfig writes
// the keys when no connection exists; getGowaConfig reads them first).
func TestSettingsGowaNoConnection(t *testing.T) {
	env, svc := newSettingsEnv(t)

	got, err := svc.GetGowaSettings(env.ctxA)
	require.NoError(t, err)
	require.Equal(t, "", got.URL)
	require.Equal(t, "", got.Username)
	require.False(t, got.HasPassword)

	updated, err := svc.UpdateGowaSettings(env.ctxA, service.GowaSettingsInput{
		URL: strptr("http://127.0.0.1:3000"), Username: strptr("admin"), Password: strptr("s3cret"),
	})
	require.NoError(t, err)
	require.Equal(t, "http://127.0.0.1:3000", updated.URL)
	require.Equal(t, "admin", updated.Username)
	require.True(t, updated.HasPassword)

	// The password never leaves the server in plaintext: GET reports
	// only the flag, and the stored KV value is ciphertext.
	got, err = svc.GetGowaSettings(env.ctxA)
	require.NoError(t, err)
	require.True(t, got.HasPassword)
	raw, ok, err := env.st.GetSetting(context.Background(), env.tenantA.ID, "gowa_password")
	require.NoError(t, err)
	require.True(t, ok)
	require.NotContains(t, raw, "s3cret")

	// clear_password wipes it; an omitted password keeps the old one.
	updated, err = svc.UpdateGowaSettings(env.ctxA, service.GowaSettingsInput{
		URL: strptr("http://127.0.0.1:3000"), Username: strptr("admin"), ClearPassword: true,
	})
	require.NoError(t, err)
	require.False(t, updated.HasPassword)
	updated, err = svc.UpdateGowaSettings(env.ctxA, service.GowaSettingsInput{
		URL: strptr("http://127.0.0.1:3000"), Username: strptr("admin"), Password: strptr("again"),
	})
	require.NoError(t, err)
	require.True(t, updated.HasPassword)
	updated, err = svc.UpdateGowaSettings(env.ctxA, service.GowaSettingsInput{
		URL: strptr("http://127.0.0.1:3000"), Username: strptr("admin2"),
	})
	require.NoError(t, err)
	require.True(t, updated.HasPassword, "omitted password keeps the saved one")
	require.Equal(t, "admin2", updated.Username)

	// An invalid URL is a 400 (INVALID_GOWA_URL via ValidateGowaURL),
	// not a stored value.
	_, err = svc.UpdateGowaSettings(env.ctxA, service.GowaSettingsInput{URL: strptr("ftp://x"), Username: strptr("u")})
	var gwErr *service.GatewayError
	require.ErrorAs(t, err, &gwErr)
	require.Equal(t, "INVALID_GOWA_URL", gwErr.Code)
	require.Equal(t, 400, gwErr.Status)
}

// TestSettingsGowaWriteThroughConnection: with an enabled connection
// the PUT updates the connection row in place (Lite setGowaConfig
// write-through) and never probes it — the URL is unreachable here,
// so any probe would fail the call.
func TestSettingsGowaWriteThroughConnection(t *testing.T) {
	env, svc := newSettingsEnv(t)
	ctx := context.Background()

	conn, err := env.gateways.CreateConnection(env.ctxA, service.GatewayConnectionInput{
		Name: "Main", URL: "http://127.0.0.1:3000", Username: "old", Enabled: false,
	})
	require.NoError(t, err)
	_, err = env.st.SetGatewayConnectionEnabled(ctx, env.tenantA.ID, conn.ID, true)
	require.NoError(t, err)

	updated, err := svc.UpdateGowaSettings(env.ctxA, service.GowaSettingsInput{
		URL: strptr("http://127.0.0.1:9"), Username: strptr("new"), Password: strptr("pw"),
	})
	require.NoError(t, err, "PUT must not probe the unreachable URL")
	require.Equal(t, "http://127.0.0.1:9", updated.URL)
	require.Equal(t, "new", updated.Username)
	require.True(t, updated.HasPassword)

	row, err := env.st.GetGatewayConnection(ctx, env.tenantA.ID, conn.ID)
	require.NoError(t, err)
	require.Equal(t, "http://127.0.0.1:9", row.URL)
	require.Equal(t, "new", row.Username)
	require.NotEmpty(t, row.PasswordEnc)

	// GET reads through the connection, not the (absent) KV keys.
	got, err := svc.GetGowaSettings(env.ctxA)
	require.NoError(t, err)
	require.Equal(t, "http://127.0.0.1:9", got.URL)
	require.True(t, got.HasPassword)
}

// TestSettingsGowaTestReusesSavedCredentialsOnSameOrigin (fix round 1,
// I1): Lite reuses the saved credentials when the tested URL has the
// same origin as the saved one (server/security.ts,
// canReuseSavedGowaCredentials) — a trailing slash must not drop them,
// and a different origin must not reuse them.
func TestSettingsGowaTestReusesSavedCredentialsOnSameOrigin(t *testing.T) {
	env, svc := newSettingsEnv(t)

	// Fake GOWA servers: record the Authorization header seen on
	// /devices and answer like an empty gateway.
	var mu sync.Mutex
	seen := map[string]string{}
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen["fake"] = r.Header.Get("Authorization")
		mu.Unlock()
		switch r.URL.Path {
		case "/devices":
			_, _ = w.Write([]byte(`{"code":"SUCCESS","message":"ok","results":{"data":[],"pagination":{"limit":0,"offset":0,"total":0}}}`))
		case "/app/info":
			_, _ = w.Write([]byte(`{"code":"SUCCESS","message":"ok","results":{}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer fake.Close()
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen["other"] = r.Header.Get("Authorization")
		mu.Unlock()
		_, _ = w.Write([]byte(`{"code":"SUCCESS","message":"ok","results":{"data":[],"pagination":{"limit":0,"offset":0,"total":0}}}`))
	}))
	defer other.Close()

	_, err := svc.UpdateGowaSettings(env.ctxA, service.GowaSettingsInput{
		URL: strptr(fake.URL), Username: strptr("admin"), Password: strptr("s3cret"),
	})
	require.NoError(t, err)

	// Same origin, trailing slash only: the probe must carry the
	// saved credentials.
	res, err := svc.TestGowaSettings(env.ctxA, service.GowaSettingsInput{URL: strptr(fake.URL + "/")})
	require.NoError(t, err)
	require.True(t, res.OK, "probe error: %s", res.Error)
	mu.Lock()
	require.Equal(t, "Basic "+base64.StdEncoding.EncodeToString([]byte("admin:s3cret")), seen["fake"])
	mu.Unlock()

	// A different origin must NOT reuse them.
	res, err = svc.TestGowaSettings(env.ctxA, service.GowaSettingsInput{URL: strptr(other.URL)})
	require.NoError(t, err)
	require.True(t, res.OK, "probe error: %s", res.Error)
	mu.Lock()
	require.Equal(t, "", seen["other"], "different-origin probe must not send the saved credentials")
	mu.Unlock()
}

// TestSettingsGowaStoredEmptyWinsOverEnv (fix round 1, I2): Lite
// uses presence (??), not non-emptiness — a stored empty gowa_url /
// gowa_username stays empty even when GOWA_URL / GOWA_USERNAME are
// set in the environment.
func TestSettingsGowaStoredEmptyWinsOverEnv(t *testing.T) {
	env, svc := newSettingsEnv(t)
	t.Setenv("GOWA_URL", "http://127.0.0.1:3000")
	t.Setenv("GOWA_USERNAME", "envuser")

	_, err := svc.UpdateGowaSettings(env.ctxA, service.GowaSettingsInput{
		URL: strptr(""), Username: strptr(""),
	})
	require.NoError(t, err)

	got, err := svc.GetGowaSettings(env.ctxA)
	require.NoError(t, err)
	require.Equal(t, "", got.URL, "stored empty URL must win over GOWA_URL")
	require.Equal(t, "", got.Username, "stored empty username must win over GOWA_USERNAME")
}

// TestSettingsGowaTest: the test endpoint reuses the gateway probe
// (PR4) — an unreachable candidate reports ok:false, never an error.
func TestSettingsGowaTest(t *testing.T) {
	env, svc := newSettingsEnv(t)

	res, err := svc.TestGowaSettings(env.ctxA, service.GowaSettingsInput{
		URL: strptr("http://127.0.0.1:9"), Username: strptr("u"), Password: strptr("p"),
	})
	require.NoError(t, err)
	require.False(t, res.OK)
	require.NotEmpty(t, res.Error)
}

// TestSettingsCloseRatings: defaults (disabled, default prompt),
// round-trip of enabled + custom prompt, prompt == default deletes
// the custom key, and a cross-tenant device is 404.
func TestSettingsCloseRatings(t *testing.T) {
	env, svc := newSettingsEnv(t)

	got, err := svc.GetCloseRatings(env.ctxA, lifeDevA, "")
	require.NoError(t, err)
	require.Equal(t, lifeDevA, got.DeviceID)
	require.False(t, got.Enabled)
	require.False(t, got.IsCustomPrompt)
	require.Equal(t, service.DefaultRatingPrompt, got.PromptMessage)
	require.Equal(t, 0, got.Count)

	updated, err := svc.UpdateCloseRatings(env.ctxA, lifeDevA, "", boolptr(true), strptr("قيّم خدمتنا من 1 إلى 5"), nil, nil)
	require.NoError(t, err)
	require.True(t, updated.Enabled)
	require.True(t, updated.IsCustomPrompt)
	require.Equal(t, "قيّم خدمتنا من 1 إلى 5", updated.PromptMessage)

	// Resetting the prompt to the default deletes the custom key.
	updated, err = svc.UpdateCloseRatings(env.ctxA, lifeDevA, "", nil, strptr(service.DefaultRatingPrompt), nil, nil)
	require.NoError(t, err)
	require.True(t, updated.Enabled, "enabled is untouched by a prompt-only patch")
	require.False(t, updated.IsCustomPrompt)
	require.Equal(t, service.DefaultRatingPrompt, updated.PromptMessage)

	// Cross-tenant: tenant B's device is not tenant A's.
	_, err = svc.GetCloseRatings(env.ctxB, lifeDevA, "")
	require.ErrorIs(t, err, store.ErrNotFound)
	_, err = svc.UpdateCloseRatings(env.ctxB, lifeDevA, "", boolptr(true), nil, nil, nil)
	require.ErrorIs(t, err, store.ErrNotFound)

	// Prompt over 1000 chars is a 400 (Lite closeRatingSettingsSchema).
	long := make([]byte, 1001)
	for i := range long {
		long[i] = 'x'
	}
	_, err = svc.UpdateCloseRatings(env.ctxA, lifeDevA, "", nil, strptr(string(long)), nil, nil)
	var valErr2 *service.ValidationError
	require.ErrorAs(t, err, &valErr2)
}

// TestSettingsCloseRatingsReport: a recorded rating shows up in the
// account report (count/average/by_user/recent).
func TestSettingsCloseRatingsReport(t *testing.T) {
	env, svc := newSettingsEnv(t)
	_, err := svc.UpdateCloseRatings(env.ctxA, lifeDevA, "", boolptr(true), nil, nil, nil)
	require.NoError(t, err)

	_, err = env.svc.ClaimChat(env.ctxA, env.agentA1, lifeDevA, lifeChat1, "", service.LifecycleActionOptions{})
	require.NoError(t, err)
	closed, err := env.svc.CloseChat(env.ctxA, env.adminA, lifeDevA, lifeChat1, "", service.LifecycleActionOptions{})
	require.NoError(t, err)
	require.True(t, closed.RatingQueued)
	_, err = env.svc.RecordRating(env.ctxA, lifeDevA, lifeChat1, "", 5, "wamid.9", time.Now())
	require.NoError(t, err)

	got, err := svc.GetCloseRatings(env.ctxA, lifeDevA, "")
	require.NoError(t, err)
	require.Equal(t, 1, got.Count)
	require.InDelta(t, 5.0, got.Average, 0.001)
	require.Len(t, got.ByUser, 1)
	require.Len(t, got.Recent, 1)
	require.Equal(t, 5, got.Recent[0].Score)
}

// TestSettingsCallAutoReject: defaults (disabled, default message),
// round-trip, reset_message deletes the custom key, cross-tenant 404.
func TestSettingsCallAutoReject(t *testing.T) {
	env, svc := newSettingsEnv(t)

	got, err := svc.GetCallAutoReject(env.ctxA, lifeDevA, "")
	require.NoError(t, err)
	require.False(t, got.Enabled)
	require.False(t, got.IsCustomMessage)
	require.Equal(t, service.DefaultCallAutoRejectMessage, got.ReplyMessage)
	require.Empty(t, got.Recent)

	updated, err := svc.UpdateCallAutoReject(env.ctxA, lifeDevA, "", boolptr(true), strptr("لا نستقبل مكالمات"), false)
	require.NoError(t, err)
	require.True(t, updated.Enabled)
	require.True(t, updated.IsCustomMessage)
	require.Equal(t, "لا نستقبل مكالمات", updated.ReplyMessage)

	updated, err = svc.UpdateCallAutoReject(env.ctxA, lifeDevA, "", nil, nil, true)
	require.NoError(t, err)
	require.True(t, updated.Enabled, "enabled is untouched by a reset-only patch")
	require.False(t, updated.IsCustomMessage)
	require.Equal(t, service.DefaultCallAutoRejectMessage, updated.ReplyMessage)

	_, err = svc.GetCallAutoReject(env.ctxB, lifeDevA, "")
	require.ErrorIs(t, err, store.ErrNotFound)
}

// TestSettingsCloseRatingsEmptyPatch (fix round 1, M2): an empty
// patch is a 400 (Lite closeRatingSettingsSchema refine), not a
// silent no-op 200.
func TestSettingsCloseRatingsEmptyPatch(t *testing.T) {
	env, svc := newSettingsEnv(t)
	_, err := svc.UpdateCloseRatings(env.ctxA, lifeDevA, "", nil, nil, nil, nil)
	var valErr *service.ValidationError
	require.ErrorAs(t, err, &valErr)
	require.Equal(t, "يرجى تحديد إعداد واحد على الأقل للتحديث", valErr.Msg)
}

// TestSettingsCallAutoRejectEmptyPatch (fix round 1, M2): an empty
// patch is a 400 (Lite callAutoRejectSettingsSchema refine), not a
// silent no-op 200.
func TestSettingsCallAutoRejectEmptyPatch(t *testing.T) {
	env, svc := newSettingsEnv(t)
	_, err := svc.UpdateCallAutoReject(env.ctxA, lifeDevA, "", nil, nil, false)
	var valErr *service.ValidationError
	require.ErrorAs(t, err, &valErr)
	require.Equal(t, "يرجى تحديد إعداد واحد على الأقل للتحديث", valErr.Msg)
}
