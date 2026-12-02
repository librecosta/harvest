package center

import (
	"context"

	"github.com/gofiber/fiber/v3"
	"github.com/librecosta/harvest/internal/protocol"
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
	management.Get("/product-sources/coverage", a.sourceCoverage)
	management.Post("/product-sources", a.registerSource)
	management.Put("/product-sources/:id", a.updateSource)
	management.Post("/product-sources/:id/revoke", a.revokeSource)
	management.Post("/product-sources/sync/:provider", a.syncProvider)
	management.Get("/plans", a.listPlans)
	management.Post("/plans", a.createPlan)
	management.Put("/plans/:id", a.updatePlan)
	management.Post("/plans/:id/run", a.runPlan)
	management.Get("/plans/:id/runs", a.listRuns)
	management.Get("/on-demand/runs", a.listOnDemandRuns)
	management.Get("/runs", a.runHistory)
	management.Get("/runs/:id/capacity", a.runCapacity)
	management.Get("/runs/:id/diagnostics", a.runDiagnostics)
	management.Get("/runs/:id/work", a.runWork)
	management.Get("/runs/:id", a.getRun)
	management.Get("/result-retention", a.retention)
	management.Put("/result-retention", a.updateRetention)

	management.Get("/catalog/steam", a.catalog)
	management.Get("/network", a.networkConfig)
	management.Get("/network/status", a.networkStatus)
	management.Put("/network/workers", a.saveWorker)
	management.Put("/network/nodes", a.saveNode)
	management.Put("/network/policies", a.savePolicy)
	management.Put("/network/accounts", a.saveAccount)

	worker := authenticate(a.workers)
	app.Post(protocol.HeartbeatPath, worker, a.heartbeat)
	app.Post(protocol.ClaimPath, worker, a.claim)
	app.Post(protocol.ResultsPath, worker, a.submit)

	product := app.Group("/internal/v2/product", authenticate(a.products))
	product.Post("/:provider/collection-requests", a.createCollectionRequest)
	product.Get("/:provider/collection-requests/:id", a.getCollectionRequest)
	product.Get("/:provider/collection-requests/:id/prefill", a.collectionPrefill)
	product.Post("/:provider/sync", a.syncOwnInventory)

	publicResults := app.Group("/internal/v2/results", authenticate(a.products))
	publicResults.Get("/:provider/snapshot", a.snapshot)
	publicResults.Get("/:provider/content", a.resultContent)
	publicResults.Get("/:provider", a.incremental)
	app.Get("/internal/v2/discovery/steam/catalog", authenticate(a.products), a.catalog)
}
