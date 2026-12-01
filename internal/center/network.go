package center

import (
	"github.com/gofiber/fiber/v3"

	"github.com/librecosta/harvest/internal/network"
)

func (a *api) networkConfig(c fiber.Ctx) error {
	out, err := a.network.Configuration(c.Context())
	return reply(c, 200, out, err)
}

func (a *api) saveWorker(c fiber.Ctx) error {
	var input struct {
		Revision int64 `json:"revision"`
		network.WorkerSpec
	}
	if err := decodeInput(c, &input); err != nil {
		return reply(c, 0, nil, err)
	}
	out, err := a.network.SaveWorker(c.Context(), input.WorkerSpec, input.Revision)
	return reply(c, 200, out, err)
}

func (a *api) saveNode(c fiber.Ctx) error {
	var input struct {
		Revision int64 `json:"revision"`
		network.NodeSpec
	}
	if err := decodeInput(c, &input); err != nil {
		return reply(c, 0, nil, err)
	}
	out, err := a.network.SaveNode(c.Context(), input.NodeSpec, input.Revision)
	return reply(c, 200, out, err)
}

func (a *api) savePolicy(c fiber.Ctx) error {
	var input struct {
		Revision int64 `json:"revision"`
		network.PolicySpec
	}
	if err := decodeInput(c, &input); err != nil {
		return reply(c, 0, nil, err)
	}
	out, err := a.network.SavePolicy(c.Context(), input.PolicySpec, input.Revision)
	return reply(c, 200, out, err)
}

func (a *api) saveAccount(c fiber.Ctx) error {
	var input struct {
		Revision int64 `json:"revision"`
		network.AccountSpec
	}
	if err := decodeInput(c, &input); err != nil {
		return reply(c, 0, nil, err)
	}
	out, err := a.network.SaveAccount(c.Context(), input.AccountSpec, input.Revision)
	return reply(c, 200, out, err)
}
