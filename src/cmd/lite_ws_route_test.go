package cmd

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	litews "github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/ws"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/ui/websocket"
	fws "github.com/fasthttp/websocket"
	"github.com/gofiber/fiber/v3"
	"github.com/stretchr/testify/require"
)

// L-01: Lite and the host (GOWA) hub share GET /ws. restServer mounts
// the Lite hub first; the host routes arrive later via
// registerDeviceScopedRoutes. The Lite handler must fall through
// (c.Next) when no ?ticket= is present so the host hub stays
// reachable, while a present-but-invalid ticket is Lite's 401 and
// never reaches the host. These tests pin that router-level contract
// with the real host RegisterRoutes behind the real Lite hub.

func liteWsTestHub() *litews.Hub {
	return litews.NewHub(
		func(ticket string) (int64, litews.SessionCheck, bool) {
			if ticket == "good" {
				// L-11: a valid ticket must carry a non-nil
				// SessionCheck or the hub fails closed.
				return 1, func() bool { return true }, true
			}
			return 0, nil, false
		},
		func(_ context.Context, id int64) (*litews.WsUser, error) {
			return &litews.WsUser{ID: id, Username: "alice", IsActive: true}, nil
		},
		func(_ context.Context, _ *litews.WsUser) (litews.BridgeStatus, error) {
			return litews.BridgeStatus{Message: "connected"}, nil
		},
	)
}

// registerWsStack mirrors restServer's registration order for /ws:
// Lite hub first, host routes second. The nil host service is only
// touched by a FETCH_DEVICES frame, which these tests never send.
func registerWsStack(app *fiber.App) {
	app.Get("/ws", liteWsTestHub().Handler())
	websocket.RegisterRoutes(app, nil)
}

func TestHostWsReachableBehindLiteHub(t *testing.T) {
	get := func(app *fiber.App, path string) (int, string, string) {
		t.Helper()
		resp, err := app.Test(httptest.NewRequest(fiber.MethodGet, path, nil))
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		return resp.StatusCode, resp.Header.Get(fiber.HeaderContentType), string(body)
	}

	// Host-only reference: what GOWA answered before Lite existed.
	hostOnly := fiber.New()
	websocket.RegisterRoutes(hostOnly, nil)
	wantStatus, wantType, wantBody := get(hostOnly, "/ws")
	require.Equal(t, fiber.StatusUpgradeRequired, wantStatus)

	app := fiber.New()
	registerWsStack(app)

	// No ticket, no upgrade: the host guard answers, byte-identical
	// to the host-only app (status, content type, body).
	status, contentType, body := get(app, "/ws")
	require.Equal(t, wantStatus, status)
	require.Equal(t, wantType, contentType)
	require.Equal(t, wantBody, body)

	// Garbage ticket: Lite's 401 — the host guard (426) never runs.
	status, _, body = get(app, "/ws?ticket=garbage")
	require.Equal(t, fiber.StatusUnauthorized, status)
	require.Contains(t, body, "invalid or expired ticket")

	// Valid ticket, no upgrade: Lite's own 426.
	status, _, _ = get(app, "/ws?ticket=good")
	require.Equal(t, fiber.StatusUpgradeRequired, status)

	// Upgrade paths on a real listener. RunHub mirrors restServer
	// (`go websocket.RunHub()`); without it a host upgrade would block
	// on the Register channel.
	go websocket.RunHub()
	live := fiber.New()
	registerWsStack(live)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	go func() { _ = live.Listener(ln) }()
	t.Cleanup(func() { _ = live.Shutdown() })
	base := "ws://" + ln.Addr().String() + "/ws"
	dialer := fws.Dialer{HandshakeTimeout: 5 * time.Second}

	// Upgrade with no ticket: the HOST hub accepts (101) and sends no
	// Lite BRIDGE_STATUS frame.
	hostConn, resp, err := dialer.Dial(base, nil)
	require.NoError(t, err)
	require.Equal(t, http.StatusSwitchingProtocols, resp.StatusCode)
	_ = hostConn.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	_, _, err = hostConn.ReadMessage()
	require.Error(t, err, "host socket must not receive Lite frames")
	_ = hostConn.Close()

	// Upgrade with a garbage ticket: Lite rejects before upgrade.
	_, resp, err = dialer.Dial(base+"?ticket=garbage", nil)
	require.Error(t, err)
	require.NotNil(t, resp)
	require.Equal(t, http.StatusUnauthorized, resp.StatusCode)

	// Upgrade with a valid ticket: Lite serves, BRIDGE_STATUS first.
	liteConn, resp, err := dialer.Dial(base+"?ticket=good", nil)
	require.NoError(t, err)
	require.Equal(t, http.StatusSwitchingProtocols, resp.StatusCode)
	defer func() { _ = liteConn.Close() }()
	_ = liteConn.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, data, err := liteConn.ReadMessage()
	require.NoError(t, err)
	require.Contains(t, string(data), "BRIDGE_STATUS")
}

// TestLiteWsRouteRegistrationOrder pins the source order the
// fall-through depends on: in restServer the Lite /ws mount must come
// BEFORE the registerDeviceScopedRoutes(headerDeviceGroup) call that
// registers the host /ws routes (websocket.RegisterRoutes inside that
// closure). If the order flips, the host guard answers Lite clients
// (426) and the Lite ticket path dies; if the Lite mount moves after
// the device group it also inherits DeviceMiddleware.
func TestLiteWsRouteRegistrationOrder(t *testing.T) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "rest.go", nil, 0)
	require.NoError(t, err)

	var body *ast.BlockStmt
	for _, decl := range file.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == "restServer" {
			body = fn.Body
			break
		}
	}
	require.NotNil(t, body, "restServer not found in rest.go")

	var litePos, hostCallPos token.Pos
	ast.Inspect(body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		// app.Get("/ws", liteHub.Handler())
		if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Get" && len(call.Args) == 2 {
			if x, ok := sel.X.(*ast.Ident); ok && x.Name == "app" {
				if lit, ok := call.Args[0].(*ast.BasicLit); ok {
					if path, err := strconv.Unquote(lit.Value); err == nil && path == "/ws" {
						litePos = call.Pos()
					}
				}
			}
		}
		// registerDeviceScopedRoutes(headerDeviceGroup) — the call
		// that registers the host routes, not the closure definition.
		if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "registerDeviceScopedRoutes" && len(call.Args) == 1 {
			if arg, ok := call.Args[0].(*ast.Ident); ok && arg.Name == "headerDeviceGroup" {
				hostCallPos = call.Pos()
			}
		}
		return true
	})
	require.NotZero(t, litePos, `app.Get("/ws", liteHub.Handler()) not found in restServer`)
	require.NotZero(t, hostCallPos, "registerDeviceScopedRoutes(headerDeviceGroup) call not found in restServer")

	// The closure that call invokes must really contain the host WS
	// registration, otherwise the order assertion guards nothing.
	hostRoutes := false
	ast.Inspect(body, func(n ast.Node) bool {
		assign, ok := n.(*ast.AssignStmt)
		if !ok || len(assign.Lhs) != 1 || len(assign.Rhs) != 1 {
			return true
		}
		id, ok := assign.Lhs[0].(*ast.Ident)
		if !ok || id.Name != "registerDeviceScopedRoutes" {
			return true
		}
		ast.Inspect(assign.Rhs[0], func(inner ast.Node) bool {
			call, ok := inner.(*ast.CallExpr)
			if !ok {
				return true
			}
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "RegisterRoutes" {
				if x, ok := sel.X.(*ast.Ident); ok && x.Name == "websocket" {
					hostRoutes = true
				}
			}
			return true
		})
		return true
	})
	require.True(t, hostRoutes, "websocket.RegisterRoutes not found inside registerDeviceScopedRoutes closure")

	require.Less(t, int(litePos), int(hostCallPos),
		"Lite /ws mount at %s must precede registerDeviceScopedRoutes(headerDeviceGroup) at %s — "+
			"the L-01 fall-through needs Lite first, host second",
		fset.Position(litePos), fset.Position(hostCallPos))
}
