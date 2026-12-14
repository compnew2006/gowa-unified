// Package surface decides whether the parallel GOWA HTTP surface is
// mounted alongside Lite (Phase 2 F-1, hosted multi-tenant P0).
//
// The GOWA surface — device REST (/devices, /app, /send, /chat, ...),
// MCP (/mcp, incl. its OAuth discovery/login routes), the gowa-ui
// dashboard (/gowa), the host WebSocket hub (/ws without a Lite
// ticket), stored media (/statics) and the authenticated Chatwoot
// sync/config routes — is guarded only by the single shared
// APP_BASIC_AUTH credential and knows nothing about Lite tenants.
// In a hosted multi-tenant deployment that is a tenant-isolation
// bypass: anyone holding (or guessing) the shared credential, and
// every tenant who was ever given it, can list, pair, read and send
// from every other tenant's devices. The same shared credential
// also sat in front of the Lite UI/API itself, which no tenant can
// be given.
//
// So when Lite is enabled the GOWA surface is NOT mounted by
// default: those routes answer 404, the shared Basic Auth middleware
// is not installed, and Lite's own session auth (/api, /ws ticket)
// is the only gate. Lite is unaffected — it reaches the embedded
// gateway through in-process usecases, never through this HTTP
// surface. The Chatwoot webhook stays mounted: it is inbound-only
// and secret-signed, not credential-shared.
//
// An operator who still needs the GOWA surface (single-tenant or
// trusted-network deployments, external GOWA API clients, MCP,
// gowa-ui) opts in explicitly:
//
//	LITE_GOWA_SURFACE=operator
//
// That restores the historical behavior exactly, shared Basic Auth
// included, and re-opens the bypass above: only enable it where
// every holder of APP_BASIC_AUTH is trusted with every device, or
// where the surface is not reachable by tenants (separate listener
// or reverse-proxy rules). Any other value — unset, empty, or a
// typo — keeps the surface off (fail closed).
package surface

import (
	"os"
	"strings"
)

// EnvVar is the operator opt-in variable.
const EnvVar = "LITE_GOWA_SURFACE"

// OperatorValue is the only value that enables the GOWA surface.
const OperatorValue = "operator"

// OperatorEnabled reports whether the operator explicitly opted in
// to mounting the parallel GOWA surface next to Lite.
func OperatorEnabled() bool {
	return strings.EqualFold(strings.TrimSpace(os.Getenv(EnvVar)), OperatorValue)
}

// RawValue returns the configured value verbatim, so the wiring can
// warn about a set-but-unrecognized value instead of silently
// keeping the surface off.
func RawValue() string {
	return strings.TrimSpace(os.Getenv(EnvVar))
}

// Enabled reports whether the GOWA surface mounts. Without Lite
// (upstream GOWA-only runs and hermetic buildApp tests) the surface
// is the product and stays on; with Lite it needs the opt-in.
func Enabled(lite bool) bool {
	return !lite || OperatorEnabled()
}
