package handler

import (
	"fmt"
	"strings"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/gofiber/fiber/v3"
)

// gated wraps a Lite /api router so every route registered through
// it must declare its gate in service's declarative route table
// (F-14). A route with no declared gate panics at registration —
// boot and tests fail loudly instead of the route silently
// shipping with whatever gate its registration order happened to
// give it. Declared tenant/permission/super-admin routes also get
// the gate middleware prepended, so enforcement holds even if the
// route is mounted outside the shared authed group; GateSelf
// routes keep their in-chain RequireAuth (see
// service.GateMiddleware) and public/webhook routes need no
// session check.
//
// The router handed to each Register*Routes is the /api group
// (see registerLiteAPI in cmd/rest.go); subgroup prefixes are
// tracked so the full pattern can be looked up in the table.
func gated(r fiber.Router) fiber.Router {
	if g, ok := r.(*gatedRouter); ok {
		return g
	}
	return &gatedRouter{Router: r}
}

type gatedRouter struct {
	fiber.Router
	prefix string // subgroup prefix below /api, e.g. "/admin"
}

func (g *gatedRouter) Group(prefix string, handlers ...any) fiber.Router {
	return &gatedRouter{Router: g.Router.Group(prefix, handlers...), prefix: g.prefix + prefix}
}

// declare resolves the gate for one registration, panicking when
// the route has no declared gate, and returns the handler list
// with the gate middleware prepended where applicable.
func (g *gatedRouter) declare(method, path string, handler any, handlers []any) (any, []any) {
	pattern := "/api" + g.prefix + path
	if len(pattern) > 1 {
		pattern = strings.TrimSuffix(pattern, "/")
	}
	gate, ok := service.DeclaredGate(method, pattern)
	if !ok || gate.Kind == service.GateUndeclared {
		panic(fmt.Sprintf("lite handler: route %s %s has no declared gate in service routeGateTable (F-14 default-deny)", method, pattern))
	}
	// F-16: every Lite route also carries its per-route body cap
	// (bodylimit.go), after the gate so auth semantics answer first.
	limit := bodyLimitFor(pattern)
	switch gate.Kind {
	case service.GateTenant, service.GatePermission, service.GateSuperAdmin:
		return service.GateMiddleware(gate), append([]any{limit, handler}, handlers...)
	default:
		return limit, append([]any{handler}, handlers...)
	}
}

func (g *gatedRouter) Get(path string, handler any, handlers ...any) fiber.Router {
	h, hs := g.declare(fiber.MethodGet, path, handler, handlers)
	return g.Router.Get(path, h, hs...)
}

func (g *gatedRouter) Post(path string, handler any, handlers ...any) fiber.Router {
	h, hs := g.declare(fiber.MethodPost, path, handler, handlers)
	return g.Router.Post(path, h, hs...)
}

func (g *gatedRouter) Put(path string, handler any, handlers ...any) fiber.Router {
	h, hs := g.declare(fiber.MethodPut, path, handler, handlers)
	return g.Router.Put(path, h, hs...)
}

func (g *gatedRouter) Patch(path string, handler any, handlers ...any) fiber.Router {
	h, hs := g.declare(fiber.MethodPatch, path, handler, handlers)
	return g.Router.Patch(path, h, hs...)
}

func (g *gatedRouter) Delete(path string, handler any, handlers ...any) fiber.Router {
	h, hs := g.declare(fiber.MethodDelete, path, handler, handlers)
	return g.Router.Delete(path, h, hs...)
}
