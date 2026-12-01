package results

import (
	"context"
	"encoding/base64"
	json "encoding/json/v2"
	"errors"
	"uuid"

	"github.com/jackc/pgx/v5"

	"github.com/librecosta/harvest/internal/database/v2queries"
)

const MaxPageSize = 50

type Page struct {
	Entries       []Entry `json:"entries"`
	MemberVersion int64   `json:"member_version"`
	Position      int64   `json:"position"`
	Cursor        string  `json:"cursor"`
	NextPage      string  `json:"next_page,omitempty"`
}

type cursorState struct {
	SourceID      uuid.UUID `json:"id"`
	Provider      string    `json:"provider"`
	MemberVersion int64     `json:"members"`
	Position      int64     `json:"position"`
}

type snapshotCursor struct {
	cursorState
	Source    string `json:"source"`
	Section   string `json:"section"`
	Condition string `json:"condition"`
}

func (s *Service) Snapshot(ctx context.Context, sourceID uuid.UUID, provider, pageToken string, limit int32) (Page, error) {
	if limit < 1 || limit > MaxPageSize {
		return Page{}, ErrInvalid
	}
	var cursor snapshotCursor
	if pageToken != "" {
		if len(pageToken) > 5000 {
			return Page{}, ErrInvalid
		}
		raw, err := base64.RawURLEncoding.DecodeString(pageToken)
		if err != nil || json.Unmarshal(raw, &cursor, json.RejectUnknownMembers(true)) != nil ||
			cursor.SourceID != sourceID || cursor.Provider != provider || cursor.Source == "" ||
			cursor.Section == "" || cursor.Position < 0 {
			return Page{}, ErrInvalid
		}
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return Page{}, err
	}
	defer tx.Rollback(ctx)
	q := v2queries.New(tx)
	version, err := access(ctx, q, sourceID, provider)
	if err != nil {
		return Page{}, err
	}
	head, err := q.GetResultHead(ctx, provider)
	if err != nil {
		return Page{}, err
	}
	if pageToken == "" {
		cursor = snapshotCursor{cursorState: cursorState{Provider: provider, SourceID: sourceID, MemberVersion: version, Position: head.Position}}
	} else if cursor.MemberVersion != version || cursor.Position < head.RetainedThrough || cursor.Position > head.Position {
		return Page{}, ErrSnapshotRequired
	}
	rows, err := q.SnapshotResults(ctx, v2queries.SnapshotResultsParams{
		SourceID: sourceID, Provider: provider, PageLimit: limit + 1,
		AfterSource: cursor.Source, AfterSection: cursor.Section, AfterCondition: cursor.Condition,
	})
	if err != nil {
		return Page{}, err
	}
	encoded, err := encodeCursor(cursor.cursorState)
	if err != nil {
		return Page{}, err
	}
	page := Page{Entries: make([]Entry, 0, min(len(rows), int(limit))), MemberVersion: version, Position: cursor.Position, Cursor: encoded}
	if len(rows) > int(limit) {
		rows = rows[:limit]
		last := rows[len(rows)-1]
		cursor.Source, cursor.Section, cursor.Condition = last.SourceKey, last.Section, last.ConditionKey
		body, err := json.Marshal(cursor)
		if err != nil {
			return Page{}, err
		}
		page.NextPage = base64.RawURLEncoding.EncodeToString(body)
	}
	for _, row := range rows {
		page.Entries = append(page.Entries, Entry{
			SourceKey: row.SourceKey, Section: row.Section, ConditionKey: row.ConditionKey,
			ContentHash: row.ContentHash, ObservedAt: row.ObservedAt, ReceivedAt: row.ReceivedAt,
			EgressRegion: row.EgressRegion, Position: row.Position, Operation: "current", Data: row.Data,
		})
	}
	return page, nil
}

func (s *Service) Incremental(ctx context.Context, sourceID uuid.UUID, provider, token string, limit int32) (Page, error) {
	if len(token) > 500 || limit < 1 || limit > MaxPageSize {
		return Page{}, ErrInvalid
	}
	var cursor cursorState
	raw, decodeErr := base64.RawURLEncoding.DecodeString(token)
	if decodeErr != nil || json.Unmarshal(raw, &cursor, json.RejectUnknownMembers(true)) != nil ||
		cursor.Position < 0 || cursor.MemberVersion < 0 || cursor.SourceID == uuid.Nil() {
		return Page{}, ErrInvalid
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return Page{}, err
	}
	defer tx.Rollback(ctx)
	q := v2queries.New(tx)
	version, err := access(ctx, q, sourceID, provider)
	if err != nil {
		return Page{}, err
	}
	head, err := q.GetResultHead(ctx, provider)
	if err != nil {
		return Page{}, err
	}
	if cursor.SourceID != sourceID || cursor.Provider != provider || cursor.MemberVersion != version || cursor.Position < head.RetainedThrough || cursor.Position > head.Position {
		return Page{}, ErrSnapshotRequired
	}
	rows, err := q.IncrementalResults(ctx, v2queries.IncrementalResultsParams{
		SourceID: sourceID, Provider: provider, AfterPosition: cursor.Position, PageLimit: limit + 1,
	})
	if err != nil {
		return Page{}, err
	}
	page := Page{Entries: make([]Entry, 0, min(len(rows), int(limit))), MemberVersion: version, Position: head.Position}
	if len(rows) > int(limit) {
		rows = rows[:limit]
		page.Position = rows[len(rows)-1].Position
	}
	for _, row := range rows {
		page.Entries = append(page.Entries, Entry{
			SourceKey: row.SourceKey, Section: row.Section, ConditionKey: row.ConditionKey,
			ContentHash: row.ContentHash, ObservedAt: row.ObservedAt, ReceivedAt: row.ReceivedAt,
			EgressRegion: row.EgressRegion, Position: row.Position, Operation: row.Operation, Data: row.Data,
		})
	}
	cursor.Position = page.Position
	page.Cursor, err = encodeCursor(cursor)
	return page, err
}

func encodeCursor(cursor cursorState) (string, error) {
	data, err := json.Marshal(cursor)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(data), nil
}

func access(ctx context.Context, q *v2queries.Queries, sourceID uuid.UUID, provider string) (int64, error) {
	if sourceID == uuid.Nil() || (provider != "steam" && provider != "web") {
		return 0, ErrInvalid
	}
	version, err := q.ResultAccess(ctx, v2queries.ResultAccessParams{SourceID: sourceID, Provider: provider})
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrAccess
	}
	return version, err
}
