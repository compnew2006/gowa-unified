package service

// F-3 SSRF guard: a tenant admin (trial included) must not point a
// gateway at host loopback/private space — directly, via a hostname
// that resolves there, via a mixed DNS answer, or via a redirect.
// Private/loopback targets pass only when the operator allowlisted
// the literal IP (GOWA_URL_ALLOWLIST). Internal package test: it pins
// gatewayLookupIP to synthetic DNS answers.

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// stubGatewayDNS pins gatewayLookupIP to synthetic answers; IP
// literals resolve to themselves, unknown names fail.
func stubGatewayDNS(t *testing.T, answers map[string][]string) {
	t.Helper()
	orig := gatewayLookupIP
	gatewayLookupIP = func(_ context.Context, host string) ([]net.IP, error) {
		if ip := net.ParseIP(host); ip != nil {
			return []net.IP{ip}, nil
		}
		raw, ok := answers[host]
		if !ok {
			return nil, fmt.Errorf("no such host: %s", host)
		}
		ips := make([]net.IP, 0, len(raw))
		for _, s := range raw {
			ips = append(ips, net.ParseIP(s))
		}
		return ips, nil
	}
	t.Cleanup(func() { gatewayLookupIP = orig })
}

func writeDevicesEnvelope(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"code": "SUCCESS", "message": "ok",
		"results": map[string]any{
			"data":       []map[string]any{{"id": "remote-1", "state": "logged_in"}},
			"pagination": map[string]any{"limit": 0, "offset": 0, "total": 1},
		},
	})
}

func TestGatewayIPAllowedPolicy(t *testing.T) {
	t.Setenv("GOWA_URL_ALLOWLIST", "")
	t.Setenv("BLOCK_PRIVATE_GOWA_URL", "")

	// Public addresses pass with no operator configuration.
	for _, s := range []string{"93.184.216.34", "8.8.8.8", "2606:4700:4700::1111"} {
		require.True(t, gatewayIPAllowed(net.ParseIP(s)), s)
	}
	// Private, loopback, CGNAT, link-local, metadata, unspecified
	// and multicast are all denied by default.
	for _, s := range []string{
		"127.0.0.1", "127.0.0.2", "::1", "10.0.0.7", "172.16.0.9",
		"192.168.1.5", "100.64.0.1", "169.254.169.254", "169.254.10.20",
		"100.100.100.200", "fd00:ec2::254", "fe80::1", "0.0.0.0", "::",
		"224.0.0.1", "fd00::1",
	} {
		require.False(t, gatewayIPAllowed(net.ParseIP(s)), s)
	}

	// The operator allowlist admits exactly the listed literal IPs.
	t.Setenv("GOWA_URL_ALLOWLIST", "127.0.0.1,192.168.1.5,169.254.169.254")
	require.True(t, gatewayIPAllowed(net.ParseIP("127.0.0.1")))
	require.True(t, gatewayIPAllowed(net.ParseIP("192.168.1.5")))
	require.False(t, gatewayIPAllowed(net.ParseIP("127.0.0.2")))
	// Metadata/link-local stays blocked even when allowlisted.
	require.False(t, gatewayIPAllowed(net.ParseIP("169.254.169.254")))

	// The blanket operator opt-out admits private space, never metadata.
	t.Setenv("GOWA_URL_ALLOWLIST", "")
	t.Setenv("BLOCK_PRIVATE_GOWA_URL", "false")
	require.True(t, gatewayIPAllowed(net.ParseIP("127.0.0.1")))
	require.True(t, gatewayIPAllowed(net.ParseIP("192.168.1.5")))
	require.False(t, gatewayIPAllowed(net.ParseIP("169.254.169.254")))
}

func TestGatewayDialGuardHostnameResolvingPrivate(t *testing.T) {
	t.Setenv("GOWA_URL_ALLOWLIST", "")
	t.Setenv("BLOCK_PRIVATE_GOWA_URL", "")
	stubGatewayDNS(t, map[string][]string{
		"gw.example.test":    {"192.168.1.5"},
		"loop.example.test":  {"127.0.0.1"},
		"mixed.example.test": {"93.184.216.34", "10.0.0.7"},
	})

	// A public-looking hostname passes textual validation; the dial
	// guard rejects what it resolves to.
	client, err := NewGowaClient(GowaConfig{URL: "http://gw.example.test:3000"})
	require.NoError(t, err)
	_, err = client.ListDevices(context.Background())
	require.Error(t, err)
	var gwErr *GatewayError
	require.ErrorAs(t, err, &gwErr)
	require.Equal(t, "GOWA_UNREACHABLE", gwErr.Code)

	// The binary-asset client dials through the same guard.
	_, _, err = client.FetchBinary(context.Background(), "/qr.png")
	require.Error(t, err)

	// Hostname→loopback and a mixed public+private answer (rebinding
	// round-robin) are rejected before any dial.
	for _, host := range []string{"loop.example.test", "mixed.example.test"} {
		_, err := gatewayDialContext(context.Background(), "tcp", net.JoinHostPort(host, "3000"))
		require.ErrorContains(t, err, "blocked address", host)
	}
}

func TestGatewayAllowlistedLoopbackAllowed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeDevicesEnvelope(w)
	}))
	t.Cleanup(srv.Close)
	port := strings.TrimPrefix(srv.URL, "http://127.0.0.1:")

	// Without the operator allowlist, loopback is rejected up front.
	t.Setenv("GOWA_URL_ALLOWLIST", "")
	t.Setenv("BLOCK_PRIVATE_GOWA_URL", "")
	_, err := NewGowaClient(GowaConfig{URL: srv.URL})
	require.Error(t, err)

	// Allowlisted loopback: the legitimate same-host gateway works.
	t.Setenv("GOWA_URL_ALLOWLIST", "127.0.0.1")
	client, err := NewGowaClient(GowaConfig{URL: srv.URL})
	require.NoError(t, err)
	devices, err := client.ListDevices(context.Background())
	require.NoError(t, err)
	require.Len(t, devices, 1)

	// A hostname resolving to the allowlisted IP works too.
	stubGatewayDNS(t, map[string][]string{"gw.example.test": {"127.0.0.1"}})
	byName, err := NewGowaClient(GowaConfig{URL: "http://gw.example.test:" + port})
	require.NoError(t, err)
	devices, err = byName.ListDevices(context.Background())
	require.NoError(t, err)
	require.Len(t, devices, 1)

	// Removing the allowlist entry revokes it at dial time, even for
	// a client constructed while it was admitted.
	t.Setenv("GOWA_URL_ALLOWLIST", "")
	_, err = byName.ListDevices(context.Background())
	require.Error(t, err)
}

func TestGatewayRedirectToLoopbackRejected(t *testing.T) {
	t.Setenv("GOWA_URL_ALLOWLIST", "127.0.0.1")
	t.Setenv("BLOCK_PRIVATE_GOWA_URL", "")

	// The "internal service" a redirect tries to reach: loopback, but
	// not the allowlisted address.
	var secretHits int
	secretLn, err := net.Listen("tcp", "127.0.0.2:0")
	require.NoError(t, err)
	secret := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		secretHits++
		_, _ = w.Write([]byte("top-secret"))
	})}
	go func() { _ = secret.Serve(secretLn) }()
	t.Cleanup(func() { _ = secret.Close() })
	secretAddr := secretLn.Addr().String()

	stubGatewayDNS(t, map[string][]string{
		"internal.example.test": {"192.168.1.5"},
	})

	redirectGateway := func(target string) *httptest.Server {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, target, http.StatusFound)
		}))
		t.Cleanup(srv.Close)
		return srv
	}

	// Redirect to a non-allowlisted loopback literal: re-validation
	// rejects it before dialing.
	client, err := NewGowaClient(GowaConfig{URL: redirectGateway("http://" + secretAddr + "/secret").URL})
	require.NoError(t, err)
	_, err = client.ListDevices(context.Background())
	require.Error(t, err)
	require.Equal(t, 0, secretHits, "redirect target must never be fetched")

	// Redirect to a hostname resolving private: textual validation
	// passes, the dial guard rejects it.
	client, err = NewGowaClient(GowaConfig{URL: redirectGateway("http://internal.example.test:3000/secret").URL})
	require.NoError(t, err)
	_, err = client.ListDevices(context.Background())
	require.Error(t, err)
	require.Equal(t, 0, secretHits, "redirect target must never be fetched")

	// Control: a same-origin redirect (canonical path) still works.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/devices" {
			http.Redirect(w, r, "/real-devices", http.StatusFound)
			return
		}
		writeDevicesEnvelope(w)
	}))
	t.Cleanup(srv.Close)
	client, err = NewGowaClient(GowaConfig{URL: srv.URL})
	require.NoError(t, err)
	devices, err := client.ListDevices(context.Background())
	require.NoError(t, err)
	require.Len(t, devices, 1)
}

// Same-origin redirect enforcement: ValidateGowaURL alone admits any
// public target and any allowlisted IP on any port, so without this
// rule a gateway could redirect to another service on the same host
// (port-only change — Go keeps Authorization on same-host redirects)
// or to a different public origin entirely.
func TestSameGatewayOrigin(t *testing.T) {
	parse := func(raw string) *url.URL {
		u, err := url.Parse(raw)
		require.NoError(t, err)
		return u
	}
	for _, tc := range []struct {
		a, b string
		same bool
	}{
		{"https://gw.example/devices", "https://gw.example/real", true},
		{"https://gw.example/devices", "https://gw.example:443/real", true},
		{"http://gw.example/devices", "http://gw.example:80/real", true},
		{"https://GW.example./devices", "https://gw.example/real", true},
		{"http://127.0.0.1:3000/devices", "http://127.0.0.1:3000/real", true},
		{"http://[::1]:3000/devices", "http://[::1]:3000/real", true},
		// Port-only change: a different service on the same host.
		{"http://127.0.0.1:3000/devices", "http://127.0.0.1:8080/secret", false},
		{"https://gw.example/devices", "https://gw.example:8443/secret", false},
		// Scheme downgrade / upgrade is a different origin.
		{"https://gw.example/devices", "http://gw.example/secret", false},
		{"http://gw.example/devices", "https://gw.example/secret", false},
		// Different host or subdomain.
		{"https://gw.example/devices", "https://other.example/secret", false},
		{"https://gw.example/devices", "https://sub.gw.example/secret", false},
	} {
		require.Equal(t, tc.same, sameGatewayOrigin(parse(tc.a), parse(tc.b)), "%s -> %s", tc.a, tc.b)
	}
}

func TestGatewayRedirectPortOnlyChangeRejected(t *testing.T) {
	t.Setenv("GOWA_URL_ALLOWLIST", "127.0.0.1")
	t.Setenv("BLOCK_PRIVATE_GOWA_URL", "")

	// Another service on the same allowlisted host, different port:
	// ValidateGowaURL and the dial guard both admit 127.0.0.1, so
	// only same-origin enforcement keeps the gateway (and its
	// Authorization header) away from it.
	var secretHits int
	var secretAuth string
	secret := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		secretHits++
		secretAuth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte("top-secret"))
	}))
	t.Cleanup(secret.Close)

	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, secret.URL+"/secret", http.StatusFound)
	}))
	t.Cleanup(gateway.Close)

	client, err := NewGowaClient(GowaConfig{
		URL: gateway.URL, Username: "gw-user", Password: "gw-pass",
	})
	require.NoError(t, err)
	_, err = client.ListDevices(context.Background())
	require.Error(t, err)
	require.Equal(t, 0, secretHits, "port-only redirect target must never be fetched")
	require.Empty(t, secretAuth, "gateway credentials must not reach the other service")
}
