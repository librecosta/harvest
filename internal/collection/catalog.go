package collection

import (
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"strconv"
	"time"
	"uuid"

	"github.com/librecosta/harvest/internal/collectors"
	"github.com/librecosta/harvest/internal/database/v2queries"
)

const (
	steamCatalogKind  = "steam.catalog"
	catalogPageSize   = 64
	catalogPagesInRun = 64
)

type catalogParams struct {
	Since uint32 `json:"if_modified_since"`
	After uint32 `json:"last_appid"`
	Limit uint32 `json:"max_results"`
}

type catalogPage struct {
	Request catalogParams  `json:"request"`
	Apps    jsontext.Value `json:"apps"`
	More    bool           `json:"have_more_results"`
	Last    uint32         `json:"last_appid"`
}

type CatalogEntry struct {
	AppID             int64     `json:"app_id"`
	Name              string    `json:"name"`
	LastModified      int64     `json:"last_modified"`
	PriceChangeNumber string    `json:"price_change_number"`
	ObservedAt        time.Time `json:"observed_at"`
}

// ListCatalog reads independently discovered Steam entries for operators.
// The discovery inventory does not create product source memberships.
func (s *Service) ListCatalog(ctx context.Context, after int64, limit int32) ([]CatalogEntry, error) {
	if after < 0 || after > 1<<32-1 || limit < 1 || limit > 200 {
		return nil, ErrInvalid
	}
	rows, err := s.q.ListSteamCatalogEntries(ctx, v2queries.ListSteamCatalogEntriesParams{AfterAppID: after, PageLimit: limit})
	if err != nil {
		return nil, err
	}
	entries := make([]CatalogEntry, 0, len(rows))
	for _, row := range rows {
		entries = append(entries, CatalogEntry{
			AppID: row.AppID, Name: row.Name, LastModified: row.LastModified,
			PriceChangeNumber: row.PriceChangeNumber, ObservedAt: row.ObservedAt,
		})
	}
	return entries, nil
}

func startCatalogRun(ctx context.Context, q *v2queries.Queries, id uuid.UUID, scopes []Scope) error {
	if len(scopes) != 1 {
		return ErrInvalid
	}
	after, err := q.GetSteamCatalogCursor(ctx)
	if err != nil {
		return err
	}
	if err := insertCatalogWork(ctx, q, id, scopes[0], uint32(after)); err != nil {
		return err
	}
	return q.StartCollectionRun(ctx, v2queries.StartCollectionRunParams{ID: id, SourceCount: 1, WorkCount: 1})
}

func insertCatalogWork(ctx context.Context, q *v2queries.Queries, runID uuid.UUID, scope Scope, after uint32) error {
	payload, err := json.Marshal(catalogParams{After: after, Limit: catalogPageSize})
	if err != nil {
		return err
	}
	scopeData, err := json.Marshal(scope)
	if err != nil {
		return err
	}
	return q.InsertSteamCatalogWork(ctx, v2queries.InsertSteamCatalogWorkParams{
		ID: uuid.NewV7(), RunID: runID, ScopeKey: scope.key() + "/" + strconv.FormatUint(uint64(after), 10),
		Scope: scopeData, Params: payload,
	})
}

func readCatalogPage(params, data jsontext.Value) (catalogPage, error) {
	var expected catalogParams
	var page catalogPage
	if json.Unmarshal(params, &expected, json.RejectUnknownMembers(true)) != nil ||
		json.Unmarshal(data, &page, json.RejectUnknownMembers(true)) != nil ||
		page.Request != expected || page.Apps.Kind() != '[' || (page.More && page.Last <= expected.After) {
		return catalogPage{}, ErrInvalid
	}
	return page, nil
}

func recordCatalogPage(ctx context.Context, q *v2queries.Queries, runID uuid.UUID, scope Scope, params jsontext.Value, section collectors.Section) error {
	// The collector normalizer already verified every row, the request echo,
	// the page limit and monotonic frontier against the stored Work parameters.
	page, err := readCatalogPage(params, section.Data)
	if err != nil {
		return err
	}
	next := int64(0)
	if page.More {
		next = int64(page.Last)
	}
	count, err := q.AdvanceSteamCatalogCursor(ctx, v2queries.AdvanceSteamCatalogCursorParams{
		ExpectedAppID: int64(page.Request.After), NextAppID: next,
	})
	if err != nil {
		return err
	}
	if count != 1 {
		return ErrLeaseConflict
	}
	if err := q.UpsertSteamCatalogPage(ctx, v2queries.UpsertSteamCatalogPageParams{Apps: page.Apps, ObservedAt: section.ObservedAt}); err != nil {
		return err
	}
	if !page.More {
		return nil
	}
	count, err = q.AddSteamCatalogPageToRun(ctx, v2queries.AddSteamCatalogPageToRunParams{ID: runID, PageLimit: catalogPagesInRun})
	if err != nil {
		return err
	}
	if count == 0 {
		return q.MarkSteamCatalogContinuation(ctx, runID)
	}
	return insertCatalogWork(ctx, q, runID, scope, page.Last)
}
