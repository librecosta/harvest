package center

import (
	"context"

	"github.com/gofiber/fiber/v3"
)

func (a *api) register(app *fiber.App, ready func(context.Context) bool) {
	app.Get("/livez", func(c fiber.Ctx) error { return c.SendStatus(204) })
	app.Get("/readyz", func(c fiber.Ctx) error {
		if !ready(c.Context()) {
			return errorResponse(c, 503, "not_ready")
		}
		return c.SendStatus(204)
	})

	management := app.Group("/internal/v2/management", authenticate(a.operators))
	management.Get("/product-sources", a.listSources)
	management.Post("/product-sources", a.registerSource)
	management.Put("/product-sources/:id", a.updateSource)
	management.Post("/product-sources/:id/revoke", a.revokeSource)
	management.Post("/product-sources/sync/:provider", a.syncProvider)
	management.Get("/plans", a.listPlans)
	management.Post("/plans", a.createPlan)
	management.Put("/plans/:id", a.updatePlan)
	management.Post("/plans/:id/run", a.runPlan)
	management.Get("/plans/:id/runs", a.listRuns)
	management.Get("/runs/:id", a.getRun)
	management.Get("/result-retention", a.retention)
	management.Put("/result-retention", a.updateRetention)

	publicResults := app.Group("/internal/v2/results", authenticate(a.products))
	publicResults.Get("/:provider/snapshot", a.snapshot)
	publicResults.Get("/:provider", a.incremental)
}
