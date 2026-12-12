package service_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestEnvExampleTrustsNoProxyByDefault locks audit L-27: the shipped
// .env.example must not pre-trust any proxy range. With a non-empty
// APP_TRUSTED_PROXIES, rest.go sets Fiber's ProxyHeader to
// X-Forwarded-Host, so c.Host()/c.Hostname() — the values the CSRF
// origin guards (BrowserOriginGuard, isSafeCookieMutationRequest)
// compare Origin/Referer against — come from that header. Shipping
// 0.0.0.0/0 made every client a "trusted proxy", so a front proxy that
// forwards a client-supplied X-Forwarded-Host let any client spoof the
// request host. A fresh copy of the template must trust none: the
// variable stays present but empty (root.go only applies non-empty
// values), with the warning comment above it.
func TestEnvExampleTrustsNoProxyByDefault(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", ".env.example"))
	require.NoError(t, err)

	found := false
	for _, line := range strings.Split(string(raw), "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "#") {
			continue
		}
		if value, ok := strings.CutPrefix(trimmed, "APP_TRUSTED_PROXIES="); ok {
			found = true
			require.Empty(t, strings.TrimSpace(value),
				".env.example must not pre-trust a proxy range (L-27); got %q", value)
		}
	}
	require.True(t, found, ".env.example should keep APP_TRUSTED_PROXIES documented (empty)")
	require.Contains(t, string(raw), "X-Forwarded-Host",
		".env.example should warn that the proxy must overwrite X-Forwarded-Host")
}
