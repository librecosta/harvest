package collection

import (
	"context"
	json "encoding/json/v2"
	"errors"
	"slices"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/librecosta/harvest/internal/database/queries"
	"github.com/librecosta/harvest/internal/provider"
)

// Only the in-flight traversal needs a visited set. Head is committed separately
// and never moves until the whole gap has been covered.
type eventWalk struct {
	// After reaching the oldest announcement, verify the head observed on page one.
	Verify string               `json:"verify,omitempty"`
	Window provider.EventWindow `json:"window,omitzero"`
	Front  string               `json:"front,omitempty"`
	Seen   []string             `json:"seen,omitempty"`
}

func eventHistoryStart() provider.EventWindow {
	return provider.EventWindow{History: true, Count: provider.EventPageSize}
}

func saveWalk(ctx context.Context, q *queries.Queries, p queries.HarvestV2SteamEventProgress, w eventWalk) error {
	data, err := json.Marshal(w)
	if err != nil {
		return err
	}
	return q.SaveSteamProgress(ctx, queries.SaveSteamProgressParams{AppID: p.AppID, Language: p.Language, Head: p.Head, Complete: p.Complete, WorkID: p.WorkID, Checkpoint: data})
}

// A resume skips completed siblings. An explicit new walk of a fully
// covered source still checks both languages.
func completedHistoryLanguages(ctx context.Context, q *queries.Queries, app string) (map[string]bool, error) {
	rows, err := q.SteamProgressStatus(ctx, app)
	if err != nil {
		return nil, err
	}
	complete := make(map[string]bool)
	resuming := false
	for _, row := range rows {
		resuming = resuming || row.Unfinished
		complete[row.Language] = row.Complete && !row.Unfinished
	}
	if !resuming {
		return nil, nil
	}
	return complete, nil
}

func beginEventHistory(ctx context.Context, q *queries.Queries, app, lang string, id uuid.UUID) (provider.EventWindow, error) {
	key := queries.EnsureSteamProgressParams{AppID: app, Language: lang}
	if err := q.EnsureSteamProgress(ctx, key); err != nil {
		return provider.EventWindow{}, err
	}
	p, err := q.LockSteamProgress(ctx, queries.LockSteamProgressParams(key))
	if err != nil {
		return provider.EventWindow{}, err
	}
	var w eventWalk
	if err = json.Unmarshal(p.Checkpoint, &w); err != nil {
		return w.Window, err
	}
	if p.WorkID != nil {
		rows, err := q.SteamProgressStatus(ctx, app)
		if err != nil {
			return w.Window, err
		}
		for _, row := range rows {
			if row.Language == lang && row.Active {
				// An active page is shared by the normal work matcher.
				if w.Window.History || w.Verify != "" {
					return w.Window, nil
				}
				return w.Window, ErrConflict
			}
		}
	}
	if !w.Window.History && w.Verify == "" {
		w = eventWalk{Window: eventHistoryStart()}
	}
	p.WorkID = &id
	return w.Window, saveWalk(ctx, q, p, w)
}

type pageEntry struct {
	ID   string `json:"announcement_gid"`
	Post int64  `json:"post_time"`
}

// step consumes a complete page in Steam order. A final recent pass closes
// the gap between the first historical request and its last continuation.
func (w *eventWalk) step(p *queries.HarvestV2SteamEventProgress, items []pageEntry) string {
	anchor := w.Window.Anchor
	if anchor != "" {
		if len(items) == 0 || items[0].ID != anchor {
			return "event_anchor_missing"
		}
		items = items[1:]
	} else if len(items) > 0 {
		w.Front = items[0].ID
	}
	target := p.Head
	if w.Verify != "" {
		target = w.Verify
	}
	reached := len(items) == 0
	for _, item := range items {
		if slices.Contains(w.Seen, item.ID) {
			return "event_cycle"
		}
		w.Seen = append(w.Seen, item.ID)
		if !w.Window.History && item.ID == target {
			reached = true
		}
	}
	if reached {
		if anchor == "" && target != "" && len(items) == 0 {
			return "event_head_missing"
		}
		if w.Window.History && w.Front != "" {
			*w = eventWalk{Verify: w.Front, Window: provider.EventWindow{Count: provider.RecentEvents}}
		} else {
			p.Head = w.Front
			p.Complete = true
			*w = eventWalk{}
		}
		return ""
	}
	last := items[len(items)-1]
	w.Window.Anchor = last.ID
	w.Window.Count = provider.EventPageSize - 1
	w.Window.EndDate = 0
	if last.Post > 0 {
		w.Window.EndDate = last.Post + 1
	}
	return ""
}

func advanceEvents(ctx context.Context, q *queries.Queries, row queries.LockWorkReceiptFenceRow, scope Scope, result provider.Result) (string, error) {
	p, err := q.LockSteamProgress(ctx, queries.LockSteamProgressParams{AppID: row.CanonicalSourceKey, Language: scope.Language})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var w eventWalk
	if err = json.Unmarshal(p.Checkpoint, &w); err != nil {
		return "", err
	}
	if scope.Window.Count == 0 {
		// Recent observations remain useful during a backfill, but cannot certify it.
		if !p.Complete || row.StartedAt.Before(p.UpdatedAt) {
			return "", nil
		}
		if p.WorkID != nil {
			rows, err := q.SteamProgressStatus(ctx, p.AppID)
			if err != nil {
				return "", err
			}
			for _, status := range rows {
				if status.Language == p.Language && status.Active {
					return "", nil
				}
			}
		}
		if w.Window.History || w.Verify != "" {
			return "", nil
		}
		w = eventWalk{}
	} else if p.WorkID == nil || *p.WorkID != row.ID || scope.Window != w.Window {
		return "", nil
	}
	p.WorkID = nil
	if result.State != "succeeded" {
		if result.Code != "source_incomplete" && result.State != "partial" {
			return "", saveWalk(ctx, q, p, w)
		}
		count := w.Window.Count
		if count == 0 {
			count = provider.RecentEvents
		}
		if count <= 1 {
			return "event_page_incomplete", saveWalk(ctx, q, p, w)
		}
		w.Window.Count = count / 2
	} else {
		var page struct {
			Events []pageEntry `json:"events"`
		}
		if len(result.Sections) != 1 || json.Unmarshal(result.Sections[0].Data, &page) != nil {
			return "", ErrInvalid
		}
		next := w
		if reason := next.step(&p, page.Events); reason != "" {
			// A removed anchor or cycle cannot be resumed at the same ID.
			// Leave an explicit backfill interrupted, ready to restart from page one.
			if w.Window.History || w.Verify != "" {
				w = eventWalk{Window: eventHistoryStart()}
			}
			return reason, saveWalk(ctx, q, p, w)
		}
		w = next
	}
	if w.Window.Count != 0 {
		id := uuid.NewV7()
		p.WorkID = &id
		scope.Window = w.Window
		data, err := json.Marshal(scope)
		if err != nil {
			return "", err
		}
		err = q.AddSteamEventPage(ctx, queries.AddSteamEventPageParams{Previous: row.ID, ID: id, ScopeKey: scope.key(), Scope: data})
		if err != nil {
			return "", err
		}
	}
	return "", saveWalk(ctx, q, p, w)
}
