package handler_test

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/stretchr/testify/require"
)

// F-21 API contract test: every /api path the vendored Lite UI calls
// must have a registered Lite route, so UI/backend drift fails CI
// instead of reaching the customer (the privacy-route 404 class).
// The UI calls relative paths (axios baseURL "/api"); a few absolute
// "/api/..." literals exist. Interpolated segments (${...}) and
// route :params both match one segment. The route inventory is
// service.RouteGateTable, already proven identical to the registered
// routes by TestGateTableCoversEveryRegisteredRoute.
//
// Extraction is deliberately dumb (string literals in the minified
// dist), so non-API literals are allowlisted below with reasons.
// A new UI page route or a new unimplemented call fails here until a
// human classifies it — that is the point.
var contractAllowlist = map[string]string{
	// Junk / non-API literals.
	"/":                    "root literal",
	"//":                   "URL-join artifact",
	"/__cookie_check.html": "cookie probe page",
	"/api":                 "axios baseURL itself",
	"/misc":                "UI section name, not a call",
	// SPA page routes (client-side router, served by the UI handler).
	"/account":                 "page route",
	"/accounts":                "page route",
	"/admin":                   "page route",
	"/blast":                   "page route (Blast UI, Lite@7497574; API is /blast/*)",
	"/chats":                   "page route",
	"/dashboard":               "page route",
	"/groups":                  "page route",
	"/login":                   "page route",
	"/scheduled":               "page route",
	"/settings":                "page route",
	"/settings/business-hours": "page route",
	"/settings/canned":         "page route",
	"/settings/inbox":          "page route",
	"/settings/roles":          "page route",
	"/settings/users":          "page route",
	"/setup":                   "page route",
	"/signup":                  "page route",
	"/welcome":                 "page route",
	// Known unimplemented calls: newsletter subroutes stay
	// unregistered and answer an honest 404 (documented scope cut
	// in service/misc.go). Implementing them removes these lines.
	"/devices/*/newsletters/follow":              "unimplemented, honest 404 (misc.go scope)",
	"/devices/*/newsletters/info":                "unimplemented, honest 404 (misc.go scope)",
	"/devices/*/newsletters/live-updates":        "unimplemented, honest 404 (misc.go scope)",
	"/devices/*/newsletters/message-updates":     "unimplemented, honest 404 (misc.go scope)",
	"/devices/*/newsletters/messages":            "unimplemented, honest 404 (misc.go scope)",
	"/devices/*/newsletters/messages/*/download": "unimplemented, honest 404 (misc.go scope)",
	"/devices/*/newsletters/unfollow":            "unimplemented, honest 404 (misc.go scope)",
}

var (
	contractLiteralRe = regexp.MustCompile("`(/[^`]*)`|\"(/[^\"]*)\"")
	contractInterpRe  = regexp.MustCompile(`\$\{[^}]*\}`)
	contractPathRe    = regexp.MustCompile(`^/[a-zA-Z0-9/_*.:-]*$`)
)

func contractSegments(path string) []string {
	path = strings.Trim(path, "/")
	if path == "" {
		return nil
	}
	return strings.Split(path, "/")
}

func TestVendoredUICallsHaveRoutes(t *testing.T) {
	// Registered Lite routes, /api mount stripped, :param -> *.
	var routes [][]string
	for _, gate := range service.RouteGateTable() {
		pattern := strings.TrimPrefix(gate.Pattern, "/api")
		segs := contractSegments(pattern)
		for i, seg := range segs {
			if strings.HasPrefix(seg, ":") {
				segs[i] = "*"
			}
		}
		routes = append(routes, segs)
	}
	require.NotEmpty(t, routes)

	// Path literals from the vendored UI build.
	files, err := filepath.Glob(filepath.Join("..", "ui", "dist", "assets", "*.js"))
	require.NoError(t, err)
	require.NotEmpty(t, files, "vendored UI dist not found")
	called := map[string]bool{}
	for _, file := range files {
		raw, err := os.ReadFile(file)
		require.NoError(t, err)
		for _, m := range contractLiteralRe.FindAllSubmatch(raw, -1) {
			p := string(m[1])
			if p == "" {
				p = string(m[2])
			}
			p = strings.SplitN(p, "?", 2)[0]
			p = contractInterpRe.ReplaceAllString(p, "*")
			if len(p) > 80 || !contractPathRe.MatchString(p) {
				continue
			}
			called[p] = true
		}
	}
	require.NotEmpty(t, called)

	var unmatched []string
	for p := range called {
		if _, ok := contractAllowlist[p]; ok {
			continue
		}
		segs := contractSegments(strings.TrimPrefix(p, "/api"))
		matched := false
		for _, route := range routes {
			if len(route) != len(segs) {
				continue
			}
			ok := true
			for i := range segs {
				if segs[i] != "*" && route[i] != "*" && segs[i] != route[i] {
					ok = false
					break
				}
			}
			if ok {
				matched = true
				break
			}
		}
		if !matched {
			unmatched = append(unmatched, p)
		}
	}
	sort.Strings(unmatched)
	require.Empty(t, unmatched,
		"vendored UI calls paths with no Lite route (implement the route, or allowlist with a reason in contract_test.go): %v", unmatched)

	// The allowlist must not rot: every entry is still called.
	for p := range contractAllowlist {
		require.True(t, called[p], "stale contract allowlist entry %q: UI no longer calls it, remove the line", p)
	}
}
