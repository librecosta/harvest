package center

import (
	"strconv"

	"github.com/gofiber/fiber/v3"
)

func (a *api) catalog(c fiber.Ctx) error {
	after, err := strconv.ParseInt(c.Query("after", "0"), 10, 64)
	limit, limitErr := strconv.ParseInt(c.Query("limit", "50"), 10, 32)
	if err != nil || limitErr != nil {
		return reply(c, 0, nil, errInput)
	}
	entries, err := a.collection.ListCatalog(c.Context(), after, int32(limit))
	return reply(c, 200, entries, err)
}
