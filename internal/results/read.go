package results

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"uuid"

	"github.com/jackc/pgx/v5"

	"github.com/librecosta/harvest/internal/database/queries"
)

const MaxPageSize = 50

type Page struct {
	AdditionsSince   int64   `json:"additions_since,omitempty"`
	CollectionActive bool    `json:"collection_active,omitempty"`
	Entries          []Entry `json:"entries"`
	MemberVersion    int64   `json:"member_version"`
	Position         int64   `json:"position"`
	Cursor           string  `json:"cursor"`
	NextPage         string  `json:"next_page,omitempty"`
	HeadPosition     int64   `json:"head_position"`
	ResumeCursor     string  `json:"resume_cursor,omitempty"`
	ResumePosition   int64   `json:"resume_position,omitempty"`
	RetainedThrough  int64   `json:"retained_through,omitempty"`
}

type SnapshotRequired struct {
	Reason          string
	RetainedThrough int64
	CurrentPosition int64
}

func (e *SnapshotRequired) Error() string { return ErrSnapshotRequired.Error() }
func (e *SnapshotRequired) Unwrap() error { return ErrSnapshotRequired }

func checkCursor(cursor cursorState, sourceID uuid.UUID, provider string, version, floor, head int64) error {
	var reason string
	switch {
	case cursor.SourceID != sourceID || cursor.Provider != provider:
		reason = "registration_changed"
	case cursor.Position < floor:
		reason = "history_expired"
	case cursor.Position > head:
		reason = "position_invalid"
	case cursor.MemberVersion != version:
		reason = "membership_changed"
	default:
		return nil
	}
	return &SnapshotRequired{Reason: reason, RetainedThrough: floor, CurrentPosition: head}
}

type Content struct {
	ContentHash string         `json:"content_hash"`
	Data        jsontext.Value `json:"data"`
}

// RecoverContent returns a body for a confirmed result identified by its exact
// source, section, condition and hash while it remains current or in retention.
func (s *Service) RecoverContent(ctx context.Context, sourceID uuid.UUID, provider, key, section, condition, hash string) (Content, error) {
	if len(key) == 0 || len(key) > 1024 || len(section) == 0 || len(section) > 64 ||
		len(condition) > 2048 || len(hash) != 64 {
		return Content{}, ErrInvalid
	}
	var digest [32]byte
	if _, err := hex.Decode(digest[:], []byte(hash)); err != nil {
		return Content{}, ErrInvalid
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return Content{}, err
	}
	defer tx.Rollback(ctx)
	q := queries.New(tx)
	if _, err := access(ctx, q, sourceID, provider); err != nil {
		return Content{}, err
	}
	data, err := q.RecoverResultContent(ctx, queries.RecoverResultContentParams{SourceID: sourceID, Provider: provider,
		SourceKey: key, Section: section, ConditionKey: condition, ContentHash: hash})
	if errors.Is(err, pgx.ErrNoRows) {
		return Content{}, ErrContentMissing
	}
	return Content{ContentHash: hash, Data: data}, err
}

type cursorState struct {
	SourceID      uuid.UUID `json:"id"`
	Provider      string    `json:"provider"`
	MemberVersion int64     `json:"members"`
	Position      int64     `json:"position"`
}

type snapshotCursor struct {
	cursorState
	AdditionsSince int64  `json:"additions_since,omitempty"`
	Source         string `json:"source"`
	Section        string `json:"section"`
	Condition      string `json:"condition"`
}

func (s *Service) Snapshot(ctx context.Context, sourceID uuid.UUID, provider, pageToken, resume string, limit int32) (Page, error) {
	return s.snapshot(ctx, sourceID, provider, pageToken, resume, limit, false)
}

func (s *Service) SteamSnapshot(ctx context.Context, sourceID uuid.UUID, pageToken, resume string, limit int32) (Page, error) {
	return s.snapshot(ctx, sourceID, "steam", pageToken, resume, limit, true)
}

func (s *Service) snapshot(ctx context.Context, sourceID uuid.UUID, provider, pageToken, resume string, limit int32, additions bool) (Page, error) {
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
	q := queries.New(tx)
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
	} else if err := checkCursor(cursor.cursorState, sourceID, provider, version, head.RetainedThrough, head.Position); err != nil {
		return Page{}, err
	}
	encoded, err := encodeCursor(cursor.cursorState)
	if err != nil {
		return Page{}, err
	}
	page := Page{MemberVersion: version, Position: cursor.Position, Cursor: encoded, HeadPosition: head.Position}
	// Reissue only the historical boundary. Page tokens and ordinary delta
	// cursors still require an exact membership match. Every read is filtered
	// by the live registration, including newly authorized and removed keys.
	if resume != "" {
		prior, err := decodeCursor(resume)
		if err != nil {
			return Page{}, err
		}
		if prior.SourceID != sourceID || prior.Provider != provider || prior.Position > cursor.Position {
			return Page{}, checkCursor(prior, sourceID, provider, version, head.RetainedThrough, cursor.Position)
		}
		if prior.MemberVersion > version {
			return Page{}, ErrInvalid
		}
		// A retained, committed baseline needs only the newly authorized
		// sources. Any removal or gap requires the ordinary full snapshot.
		if additions && prior.Position >= head.RetainedThrough && prior.MemberVersion > 0 && prior.MemberVersion < version {
			ok, err := q.SteamAdditionsOnly(ctx, queries.SteamAdditionsOnlyParams{SourceID: sourceID, PriorVersion: prior.MemberVersion})
			if err != nil {
				return Page{}, err
			}
			if ok && (pageToken == "" || cursor.AdditionsSince == prior.MemberVersion) {
				page.AdditionsSince = prior.MemberVersion
			}
		}
		prior.MemberVersion = version
		prior.Position = max(prior.Position, head.RetainedThrough)
		page.ResumePosition = prior.Position
		page.RetainedThrough = head.RetainedThrough
		page.ResumeCursor, err = encodeCursor(prior)
		if err != nil {
			return Page{}, err
		}
	}
	if pageToken != "" && cursor.AdditionsSince != page.AdditionsSince {
		return Page{}, &SnapshotRequired{Reason: "membership_changed", RetainedThrough: head.RetainedThrough, CurrentPosition: head.Position}
	}
	cursor.AdditionsSince = page.AdditionsSince
	rows, err := q.SnapshotResults(ctx, queries.SnapshotResultsParams{
		AdditionsSince: page.AdditionsSince,
		SourceID:       sourceID, Provider: provider, PageLimit: limit + 1,
		AfterSource: cursor.Source, AfterSection: cursor.Section, AfterCondition: cursor.Condition,
	})
	if err != nil {
		return Page{}, err
	}
	page.Entries = make([]Entry, 0, min(len(rows), int(limit)))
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
			EgressRegion: row.EgressRegion, Position: row.Position, Operation: "current", Partial: row.Partial, Data: row.Data,
		})
	}
	return page, nil
}

func (s *Service) Incremental(ctx context.Context, sourceID uuid.UUID, provider, token string, limit int32) (Page, error) {
	if limit < 1 || limit > MaxPageSize {
		return Page{}, ErrInvalid
	}
	cursor, err := decodeCursor(token)
	if err != nil {
		return Page{}, err
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return Page{}, err
	}
	defer tx.Rollback(ctx)
	q := queries.New(tx)
	version, err := access(ctx, q, sourceID, provider)
	if err != nil {
		return Page{}, err
	}
	head, err := q.GetResultHead(ctx, provider)
	if err != nil {
		return Page{}, err
	}
	if err := checkCursor(cursor, sourceID, provider, version, head.RetainedThrough, head.Position); err != nil {
		return Page{}, err
	}
	rows, err := q.IncrementalResults(ctx, queries.IncrementalResultsParams{
		SourceID: sourceID, Provider: provider, AfterPosition: cursor.Position, PageLimit: limit + 1,
	})
	if err != nil {
		return Page{}, err
	}
	page := Page{Entries: make([]Entry, 0, min(len(rows), int(limit))), MemberVersion: version, Position: head.Position, HeadPosition: head.Position}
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
	if provider == "steam" && page.Position == head.Position {
		page.CollectionActive, err = q.SteamCollectionActive(ctx, sourceID)
		if err != nil {
			return Page{}, err
		}
	}
	page.Cursor, err = encodeCursor(cursor)
	return page, err
}

func decodeCursor(token string) (cursorState, error) {
	var cursor cursorState
	if len(token) > 500 {
		return cursor, ErrInvalid
	}
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil || json.Unmarshal(raw, &cursor, json.RejectUnknownMembers(true)) != nil || cursor.Position < 0 || cursor.MemberVersion < 0 || cursor.SourceID == uuid.Nil() {
		return cursor, ErrInvalid
	}
	return cursor, nil
}

func encodeCursor(cursor cursorState) (string, error) {
	data, err := json.Marshal(cursor)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(data), nil
}

func access(ctx context.Context, q *queries.Queries, sourceID uuid.UUID, provider string) (int64, error) {
	if sourceID == uuid.Nil() || (provider != "steam" && provider != "web") {
		return 0, ErrInvalid
	}
	version, err := q.ResultAccess(ctx, queries.ResultAccessParams{SourceID: sourceID, Provider: provider})
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrAccess
	}
	return version, err
}
