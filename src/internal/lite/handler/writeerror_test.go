package handler

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/gofiber/fiber/v3"
	"github.com/stretchr/testify/require"
)

// L-07: writeError's default branch used to render the raw internal
// error (SQL text, filesystem paths, driver detail) in the 500 body —
// reachable from every handler, including the public webhook secret
// lookup. The 500 must be generic; the detail goes to the server log.
// Typed/mapped errors keep their intentional messages byte-identical.

func runWriteError(t *testing.T, err error) (int, string, map[string]any, string) {
	t.Helper()
	var logBuf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&logBuf)
	defer log.SetOutput(prev)

	app := fiber.New()
	app.Get("/probe", func(c fiber.Ctx) error { return writeError(c, err) })
	req := httptest.NewRequest(http.MethodGet, "/probe?token=QUERY_SECRET_MARKER", nil)
	resp, reqErr := app.Test(req)
	require.NoError(t, reqErr)
	defer func() { _ = resp.Body.Close() }()
	raw, readErr := io.ReadAll(resp.Body)
	require.NoError(t, readErr)
	var decoded map[string]any
	require.NoError(t, json.Unmarshal(raw, &decoded), "body: %s", raw)
	return resp.StatusCode, string(raw), decoded, logBuf.String()
}

func TestWriteErrorInternalIsGenericAndLogged(t *testing.T) {
	raw := errors.New("sqlite: SELECT secret FROM gowa_connections WHERE id='x' " +
		"failed at /var/lib/gowa/lite.db: RAW_LEAK_MARKER")
	status, body, decoded, logged := runWriteError(t, raw)

	require.Equal(t, http.StatusInternalServerError, status)
	require.Equal(t, "INTERNAL_ERROR", decoded["code"])
	// Lite's generic 500 message (server/middleware/auth.ts
	// handleRouteError); the UI displays message verbatim.
	require.Equal(t, "حدث خطأ داخلي في الخادم", decoded["message"])
	require.NotContains(t, body, "RAW_LEAK_MARKER")
	require.NotContains(t, body, "sqlite")
	require.NotContains(t, body, "/var/lib/gowa")
	require.NotContains(t, body, "QUERY_SECRET_MARKER")

	// The detail is preserved server-side, with method + path for
	// context — but never the query string (may carry tokens).
	require.Contains(t, logged, "RAW_LEAK_MARKER")
	require.Contains(t, logged, "GET")
	require.Contains(t, logged, "/probe")
	require.NotContains(t, logged, "QUERY_SECRET_MARKER")
}

func TestWriteErrorMappedErrorsUnchanged(t *testing.T) {
	cases := []struct {
		name    string
		err     error
		status  int
		code    string
		message string
	}{
		{"not found", store.ErrNotFound, http.StatusNotFound, "NOT_FOUND", "not found"},
		{"validation", &service.ValidationError{Msg: "bad input"}, http.StatusBadRequest,
			"VALIDATION_ERROR", "lite service: bad input"},
		{"quota", &service.QuotaError{Resource: "devices", Limit: 5, Current: 5},
			http.StatusConflict, "QUOTA_EXCEEDED",
			"lite service: devices quota exceeded: limit 5, current 5"},
		{"username taken", store.ErrUsernameTaken, http.StatusConflict, "USERNAME_TAKEN",
			"lite store: username already taken"},
		{"gateway", &service.GatewayError{Status: http.StatusBadGateway,
			Code: "GOWA_UNREACHABLE", Msg: "could not reach the gowa server"},
			http.StatusBadGateway, "GOWA_UNREACHABLE", "could not reach the gowa server"},
		{"policy", &service.PolicyError{Code: "CHAT_CLOSED", Status: http.StatusConflict,
			Msg: "هذه المحادثة مغلقة حاليًا؛ يرجى إعادة فتحها قبل إرسال الرد"},
			http.StatusConflict, "CHAT_CLOSED",
			"هذه المحادثة مغلقة حاليًا؛ يرجى إعادة فتحها قبل إرسال الرد"},
		{"send in progress wrapped", fmt.Errorf("send key-1: %w", service.ErrSendInProgress),
			http.StatusConflict, "SEND_ALREADY_IN_PROGRESS",
			"send key-1: lite send: send already in progress"},
		{"forbidden", service.ErrForbidden, http.StatusForbidden, "FORBIDDEN", "forbidden"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			status, _, decoded, logged := runWriteError(t, tc.err)
			require.Equal(t, tc.status, status)
			require.Equal(t, tc.code, decoded["code"])
			require.Equal(t, tc.message, decoded["message"])
			// Mapped client errors are not internal failures: no log line.
			require.Empty(t, logged)
		})
	}
}
