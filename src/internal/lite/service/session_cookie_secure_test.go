package service_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/gofiber/fiber/v3"
	"github.com/stretchr/testify/require"
	"github.com/valyala/fasthttp"
)

// TestSetSessionCookieSecureFlag locks the session-cookie Secure flag
// to the request scheme. Fiber v3 Ctx.Protocol() is the HTTP version
// ("HTTP/1.1"), never "https", so the old check never set Secure.
// Ctx.Scheme() is "https" for a direct TLS connection and, behind a
// proxy, only when the peer is a trusted proxy (rest.go restFiberConfig:
// TrustProxy with TrustProxyConfig.Proxies = APP_TRUSTED_PROXIES) that
// announces X-Forwarded-Proto: https. A forwarded header from an
// untrusted peer must be ignored.
func TestSetSessionCookieSecureFlag(t *testing.T) {
	newApp := func() *fiber.App {
		// Mirror cmd/rest.go restFiberConfig's proxy trust shape.
		app := fiber.New(fiber.Config{
			TrustProxy:         true,
			TrustProxyConfig:   fiber.TrustProxyConfig{Proxies: []string{"192.0.2.0/24"}},
			ProxyHeader:        fiber.HeaderXForwardedFor,
			EnableIPValidation: true,
		})
		app.Get("/login", func(c fiber.Ctx) error {
			if peer := c.Query("peer"); peer != "" {
				c.RequestCtx().SetRemoteAddr(&net.TCPAddr{IP: net.ParseIP(peer)})
			}
			service.SetSessionCookie(c, "test-token")
			return c.SendStatus(fiber.StatusOK)
		})
		app.Get("/logout", func(c fiber.Ctx) error {
			if peer := c.Query("peer"); peer != "" {
				c.RequestCtx().SetRemoteAddr(&net.TCPAddr{IP: net.ParseIP(peer)})
			}
			service.ClearSessionCookie(c)
			return c.SendStatus(fiber.StatusOK)
		})
		return app
	}

	requireSecure := func(t *testing.T, cookie string) {
		t.Helper()
		require.Contains(t, cookie, "gowa_session=test-token")
		require.Contains(t, cookie, "; Secure")
		require.Contains(t, cookie, "SameSite=None")
		require.Contains(t, cookie, "Partitioned")
		require.Contains(t, cookie, "HttpOnly")
	}
	requireNotSecure := func(t *testing.T, cookie string) {
		t.Helper()
		require.Contains(t, cookie, "gowa_session=test-token")
		require.NotContains(t, cookie, "Secure")
		require.Contains(t, cookie, "SameSite=Lax")
		require.Contains(t, cookie, "HttpOnly")
	}

	for _, tt := range []struct {
		name    string
		peer    string
		headers map[string]string
		secure  bool
	}{
		{name: "plain http is not Secure", peer: "198.51.100.1"},
		{
			name:    "trusted proxy forwarding https is Secure",
			peer:    "192.0.2.1",
			headers: map[string]string{"X-Forwarded-Proto": "https"},
			secure:  true,
		},
		{
			name:    "trusted proxy forwarding http is not Secure",
			peer:    "192.0.2.1",
			headers: map[string]string{"X-Forwarded-Proto": "http"},
		},
		{
			name:    "untrusted peer cannot spoof https via X-Forwarded-Proto",
			peer:    "198.51.100.1",
			headers: map[string]string{"X-Forwarded-Proto": "https"},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/login?peer="+tt.peer, nil)
			for k, v := range tt.headers {
				req.Header.Set(k, v)
			}
			resp, err := newApp().Test(req)
			require.NoError(t, err)
			defer func() { require.NoError(t, resp.Body.Close()) }()
			require.Equal(t, fiber.StatusOK, resp.StatusCode)
			cookie := resp.Header.Get("Set-Cookie")
			if tt.secure {
				requireSecure(t, cookie)
			} else {
				requireNotSecure(t, cookie)
			}
		})
	}

	t.Run("direct https is Secure", func(t *testing.T) {
		// app.Test cannot fake a TLS connection (fasthttp IsTLS checks
		// the conn type), so serve the app on a real TLS listener with
		// a throwaway self-signed cert.
		listener, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
			Certificates: []tls.Certificate{selfSignedCert(t)},
			MinVersion:   tls.VersionTLS12,
		})
		require.NoError(t, err)
		defer func() { require.NoError(t, listener.Close()) }()
		go func() { _ = fasthttp.Serve(listener, newApp().Handler()) }()

		client := &http.Client{Transport: &http.Transport{
			// Self-signed test cert generated above; nothing real is
			// being authenticated here.
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec
		}}
		resp, err := client.Get("https://" + listener.Addr().String() + "/login")
		require.NoError(t, err)
		defer func() { require.NoError(t, resp.Body.Close()) }()
		require.Equal(t, fiber.StatusOK, resp.StatusCode)
		requireSecure(t, resp.Header.Get("Set-Cookie"))
	})

	// The clear must mirror the set: only a Secure + SameSite=None +
	// Partitioned clear deletes the partitioned https cookie.
	t.Run("clear over trusted-proxy https mirrors the secure attributes", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/logout?peer=192.0.2.1", nil)
		req.Header.Set("X-Forwarded-Proto", "https")
		resp, err := newApp().Test(req)
		require.NoError(t, err)
		defer func() { require.NoError(t, resp.Body.Close()) }()
		cookie := resp.Header.Get("Set-Cookie")
		require.Contains(t, cookie, "gowa_session=;")
		require.Contains(t, cookie, "Max-Age=0")
		require.Contains(t, cookie, "; Secure")
		require.Contains(t, cookie, "SameSite=None")
		require.Contains(t, cookie, "Partitioned")
	})

	t.Run("clear over plain http stays SameSite=Lax", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/logout?peer=198.51.100.1", nil)
		req.Header.Set("X-Forwarded-Proto", "https") // untrusted: ignored
		resp, err := newApp().Test(req)
		require.NoError(t, err)
		defer func() { require.NoError(t, resp.Body.Close()) }()
		cookie := resp.Header.Get("Set-Cookie")
		require.Contains(t, cookie, "gowa_session=;")
		require.NotContains(t, cookie, "Secure")
		require.Contains(t, cookie, "SameSite=Lax")
	})
}

func selfSignedCert(t *testing.T) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "localhost"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{"localhost"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	require.NoError(t, err)
	keyDER, err := x509.MarshalECPrivateKey(key)
	require.NoError(t, err)
	cert, err := tls.X509KeyPair(
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}),
	)
	require.NoError(t, err)
	return cert
}
