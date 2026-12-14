package handler

import (
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/stretchr/testify/require"
)

// F-14: a route registered without a declared gate in the service
// route table panics at registration, so it fails boot/tests
// instead of silently shipping with whatever gate its registration
// order happened to give it.
func TestRouteWithoutDeclaredGatePanics(t *testing.T) {
	app := fiber.New()
	r := gated(app.Group("/api"))
	require.Panics(t, func() {
		r.Get("/brand-new-ungated-route", func(c fiber.Ctx) error { return nil })
	})
	require.Panics(t, func() {
		r.Post("/unified/chats", func(c fiber.Ctx) error { return nil }) // wrong method for a declared path
	})
	// A declared route registers fine.
	require.NotPanics(t, func() {
		r.Get("/unified/chats", func(c fiber.Ctx) error { return nil })
	})
}
