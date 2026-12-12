package cmd

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestDeviceGroupIsRegisteredLast pins the ordering invariant in buildApp.
//
// apiGroup.Group("", DeviceMiddleware(dm)) does not scope the middleware to
// the returned group: fiber registers it as a root "use" route that matches
// every path, and the route stack is walked in registration order. So every
// route mounted on apiGroup *after* that call silently inherits
// DeviceMiddleware — which is what broke the chatwoot config endpoints in
// multi-device setups (#837).
//
// The invariant is checked against the source: the device group must be
// the last thing registered on apiGroup. (Upstream deleted its copy of
// this test in v10 in favor of TestAdminListsPagination; ours stays
// because it also pins the Lite mounts above the device group.)
func TestDeviceGroupIsRegisteredLast(t *testing.T) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "rest.go", nil, 0)
	require.NoError(t, err)

	var body *ast.BlockStmt
	for _, decl := range file.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == "buildApp" {
			body = fn.Body
			break
		}
	}
	require.NotNil(t, body, "buildApp not found in rest.go")

	isAPIGroup := func(e ast.Expr) bool {
		id, ok := e.(*ast.Ident)
		return ok && id.Name == "apiGroup"
	}

	var groupPos token.Pos
	type mount struct {
		pos  token.Pos
		desc string
	}
	var mounts []mount

	ast.Inspect(body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		// apiGroup.<Method>(...)
		if sel, ok := call.Fun.(*ast.SelectorExpr); ok && isAPIGroup(sel.X) {
			if sel.Sel.Name == "Group" {
				groupPos = call.Pos()
			} else {
				mounts = append(mounts, mount{call.Pos(), "apiGroup." + sel.Sel.Name + "(...)"})
			}
			return true
		}
		// f(apiGroup, ...) — InitRest*, uimcp.Register, registerUIRoute
		for _, arg := range call.Args {
			if isAPIGroup(arg) {
				mounts = append(mounts, mount{call.Pos(), callName(call) + "(apiGroup, ...)"})
				break
			}
		}
		return true
	})

	require.NotZero(t, groupPos, `apiGroup.Group("", DeviceMiddleware(dm)) not found in buildApp`)
	require.NotEmpty(t, mounts, "no apiGroup registrations found — test is not checking anything")

	for _, m := range mounts {
		require.Less(t, int(m.pos), int(groupPos),
			"%s is registered at %s, after the device group at %s — it will inherit DeviceMiddleware. "+
				"Move it above the apiGroup.Group(\"\", ...) call.",
			m.desc, fset.Position(m.pos), fset.Position(groupPos))
	}
}

func callName(call *ast.CallExpr) string {
	switch fn := call.Fun.(type) {
	case *ast.Ident:
		return fn.Name
	case *ast.SelectorExpr:
		if x, ok := fn.X.(*ast.Ident); ok {
			return x.Name + "." + fn.Sel.Name
		}
		return fn.Sel.Name
	}
	return "call"
}

// TestWebhookRoutesRegisteredBeforeAuthedGroup pins the L-28 ordering
// invariant in registerLiteAPI, for the same reason as
// TestDeviceGroupIsRegisteredLast: Fiber group middleware at the /api
// prefix runs for parent routes registered after the group is
// created, so the public HMAC webhook routes must register before
// the shared authed group exists (or RequireAuth 401s a valid
// delivery before the signature check), and the admin group must
// stay after both. registerLiteAPI opens the live Lite store, so
// there is no runtime seam here; the handler package covers the
// runtime behavior in the same mount order
// (TestWebhookProductionMountOrder).
func TestWebhookRoutesRegisteredBeforeAuthedGroup(t *testing.T) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "rest.go", nil, 0)
	require.NoError(t, err)

	var body *ast.BlockStmt
	for _, decl := range file.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == "registerLiteAPI" {
			body = fn.Body
			break
		}
	}
	require.NotNil(t, body, "registerLiteAPI not found in rest.go")

	var webhookPos, authedPos, adminPos token.Pos
	ast.Inspect(body, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.AssignStmt:
			// authed := api.Group("", auth.RequireAuth)
			if len(node.Lhs) == 1 {
				if id, ok := node.Lhs[0].(*ast.Ident); ok && id.Name == "authed" {
					authedPos = node.Pos()
				}
			}
		case *ast.CallExpr:
			if sel, ok := node.Fun.(*ast.SelectorExpr); ok {
				switch sel.Sel.Name {
				case "RegisterWebhookRoutes":
					webhookPos = node.Pos()
				case "RegisterAdminRoutes":
					adminPos = node.Pos()
				}
			}
		}
		return true
	})

	require.NotZero(t, webhookPos, "RegisterWebhookRoutes call not found in registerLiteAPI")
	require.NotZero(t, authedPos, "authed group assignment not found in registerLiteAPI")
	require.NotZero(t, adminPos, "RegisterAdminRoutes call not found in registerLiteAPI")
	require.Less(t, int(webhookPos), int(authedPos),
		"RegisterWebhookRoutes at %s is after the authed group at %s — RequireAuth will leak onto the public webhook (L-28)",
		fset.Position(webhookPos), fset.Position(authedPos))
	require.Less(t, int(authedPos), int(adminPos),
		"RegisterAdminRoutes at %s is before the authed group at %s — the admin group must stay last",
		fset.Position(adminPos), fset.Position(authedPos))
}

// TestAdminRoutesRegisteredLast pins the L-12 ordering invariant in
// registerLiteAPI: RegisterAdminRoutes must be the last Register*Routes
// call, after every tenant/public registration, not merely after the
// authed group is created.
//
// The admin routes mount on api.Group("", RequireAuth,
// RequireSuperAdmin) at the /api prefix. Fiber group middleware at a
// prefix does not scope to the returned group: it registers as a
// "use" route walked in registration order, so any route registered
// after that group silently inherits RequireSuperAdmin and tenant
// requests 403. A future Register*Routes call added below the admin
// line would break that way with no compile or mount error, so the
// ordering is pinned against the source (registerLiteAPI opens the
// live Lite store; there is no runtime seam to assert this on).
func TestAdminRoutesRegisteredLast(t *testing.T) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "rest.go", nil, 0)
	require.NoError(t, err)

	var body *ast.BlockStmt
	for _, decl := range file.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == "registerLiteAPI" {
			body = fn.Body
			break
		}
	}
	require.NotNil(t, body, "registerLiteAPI not found in rest.go")

	type registration struct {
		name string
		pos  token.Pos
	}
	var registrations []registration
	var adminPos token.Pos
	adminCount := 0
	ast.Inspect(body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		name := sel.Sel.Name
		if !strings.HasPrefix(name, "Register") || !strings.HasSuffix(name, "Routes") {
			return true
		}
		registrations = append(registrations, registration{name, call.Pos()})
		if name == "RegisterAdminRoutes" {
			adminPos = call.Pos()
			adminCount++
		}
		return true
	})

	require.NotEmpty(t, registrations, "no Register*Routes calls found in registerLiteAPI — test is not checking anything")
	require.Equal(t, 1, adminCount, "expected exactly one RegisterAdminRoutes call in registerLiteAPI, found %d", adminCount)
	require.Greater(t, len(registrations), 1, "only RegisterAdminRoutes found in registerLiteAPI — test is not checking anything")

	for _, reg := range registrations {
		if reg.name == "RegisterAdminRoutes" {
			continue
		}
		require.Less(t, int(reg.pos), int(adminPos),
			"%s at %s is registered after RegisterAdminRoutes at %s — it will inherit RequireSuperAdmin from the admin group and tenant requests will 403 (L-12). "+
				"Move it above the RegisterAdminRoutes call.",
			reg.name, fset.Position(reg.pos), fset.Position(adminPos))
	}
}
