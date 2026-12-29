package center

import (
	"errors"
	"strings"
	"uuid"

	"github.com/gofiber/fiber/v3"
	"github.com/librecosta/harvest/internal/collection"
	"github.com/librecosta/harvest/internal/registry"
)

func (a *api) steamCollectionProgress(c fiber.Ctx) error {
	owner, err := a.resultSource(c)
	if err != nil {
		return reply(c, 0, nil, err)
	}
	if c.Params("provider") != "steam" || c.Query("sources") == "" {
		return reply(c, 0, nil, errInput)
	}
	items, err := a.collection.SteamProgress(c.Context(), owner, strings.Split(c.Query("sources"), ","))
	return reply(c, 200, items, err)
}

func (a *api) createCollectionRequest(c fiber.Ctx) error {
	owner, err := a.resultSource(c)
	if err != nil {
		return reply(c, 0, nil, err)
	}
	var input collection.RequestSpec
	if err := decodeInput(c, &input); err != nil {
		return reply(c, 0, nil, err)
	}
	request, err := a.collection.RequestCollection(c.Context(), owner, c.Params("provider"), input)
	if errors.Is(err, collection.ErrInventoryMember) {
		// Only synchronize the authenticated registration when Harvest cannot
		// already confirm membership. The rejected attempt created no work.
		if err := a.registry.SyncSource(c.Context(), owner); err != nil {
			if errors.Is(err, registry.ErrSourceSync) {
				return errorResponse(c, 502, "product_inventory_sync_failed")
			}
			return reply(c, 0, nil, err)
		}
		request, err = a.collection.RequestCollection(c.Context(), owner, c.Params("provider"), input)
	}
	if errors.Is(err, collection.ErrRequestLimit) {
		return errorResponse(c, 429, "collection_request_limit")
	}
	return reply(c, 202, request, err)
}

func (a *api) getCollectionRequest(c fiber.Ctx) error {
	owner, err := a.resultSource(c)
	if err != nil {
		return reply(c, 0, nil, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return reply(c, 0, nil, errInput)
	}
	request, err := a.collection.GetCollectionRequest(c.Context(), owner, c.Params("provider"), id)
	return reply(c, 200, request, err)
}

func (a *api) collectionPrefill(c fiber.Ctx) error {
	owner, err := a.resultSource(c)
	if err != nil {
		return reply(c, 0, nil, err)
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil || c.Query("source") == "" {
		return reply(c, 0, nil, errInput)
	}
	result, err := a.collection.Prefill(c.Context(), owner, c.Params("provider"), id, c.Query("source"))
	return reply(c, 200, result, err)
}

func (a *api) syncOwnInventory(c fiber.Ctx) error {
	owner, err := a.resultSource(c)
	if err != nil {
		return reply(c, 0, nil, err)
	}
	err = a.registry.SyncSource(c.Context(), owner)
	if errors.Is(err, registry.ErrSourceSync) {
		return errorResponse(c, 502, "product_inventory_sync_failed")
	}
	return reply(c, 204, nil, err)
}

func (a *api) eventHistory(c fiber.Ctx) error {
	owner, err := a.resultSource(c)
	if err != nil {
		return reply(c, 0, nil, err)
	}
	if c.Params("provider") != "steam" || c.Query("source") == "" {
		return reply(c, 0, nil, errInput)
	}
	status, err := a.collection.EventHistory(c.Context(), owner, c.Query("source"))
	return reply(c, 200, status, err)
}
