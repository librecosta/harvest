package results

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/librecosta/harvest/internal/database/queries"
	"github.com/librecosta/harvest/internal/provider"
)

var (
	ErrAccess           = errors.New("product source cannot read these results")
	ErrSnapshotRequired = errors.New("result snapshot required")
	ErrContentMissing   = errors.New("result content is no longer available")
	ErrInvalid          = errors.New("invalid result request")
)

type Service struct {
	pool *pgxpool.Pool
}

func New(pool *pgxpool.Pool) *Service {
	return &Service{pool: pool}
}

type Entry struct {
	SourceKey    string         `json:"source_key"`
	Section      string         `json:"section"`
	ConditionKey string         `json:"condition_key"`
	ContentHash  string         `json:"content_hash"`
	ObservedAt   time.Time      `json:"observed_at"`
	ReceivedAt   time.Time      `json:"received_at"`
	EgressRegion string         `json:"egress_region"`
	Position     int64          `json:"position"`
	Operation    string         `json:"operation"`
	Partial      bool           `json:"partial,omitempty"`
	Data         jsontext.Value `json:"data,omitempty"`
}

type Effect struct {
	SourceKey    string
	Section      string
	ConditionKey string
	EgressRegion string
	EgressGroup  string
	Data         jsontext.Value
	SemanticHash string // Validated by the Provider before constructing the effect.
	ObservedAt   time.Time
	Confirm      bool
	Sample       bool
	Partial      bool
}

// Record uses the caller's work-completion transaction. The provider head is
// held until commit so no reader can advance past an uncommitted position.
func Record(ctx context.Context, tx pgx.Tx, provider string, effects []Effect) error {
	if len(effects) == 0 {
		return nil
	}
	q := queries.New(tx)
	if _, err := q.LockResultHead(ctx, provider); err != nil {
		return err
	}
	for _, effect := range effects {
		if provider == "steam" && effect.Section == "events" {
			if err := recordSteamEvents(ctx, q, effect); err != nil {
				return err
			}
			continue
		}
		if provider == "web" && effect.Section == "html" {
			merged, err := mergeHTMLEvidence(ctx, q, effect)
			if err != nil {
				return err
			}
			effect = merged
		}
		if err := record(ctx, q, provider, effect); err != nil {
			return err
		}
	}
	return nil
}

func mergeHTMLEvidence(ctx context.Context, q *queries.Queries, effect Effect) (Effect, error) {
	if !provider.WebHTMLBounded(effect.Data) {
		return effect, nil
	}
	previous, err := q.GetCurrentResultData(ctx, queries.GetCurrentResultDataParams{
		Provider: "web", SourceKey: effect.SourceKey, Section: effect.Section, ConditionKey: effect.ConditionKey,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return effect, nil
	}
	if err != nil {
		return effect, err
	}
	data, hash, err := provider.MergeWebHTMLPrefix(effect.Data, previous)
	if err == nil {
		effect.Data, effect.SemanticHash = data, hash
	}
	return effect, err
}

func record(ctx context.Context, q *queries.Queries, provider string, effect Effect) error {
	if effect.SourceKey == "" || effect.Section == "" || effect.ObservedAt.IsZero() ||
		(effect.Data.Kind() != '{' && effect.Data.Kind() != '[') {
		return ErrInvalid
	}
	dataIdentity := effect.SemanticHash
	if dataIdentity == "" || effect.Sample {
		normalized := effect.Data.Clone()
		if normalized.Canonicalize() != nil {
			return ErrInvalid
		}
		sum := sha256.Sum256(normalized)
		dataIdentity = hex.EncodeToString(sum[:])
	}
	// Source identity scopes semantic hashes. A Provider can intentionally
	// exclude attribution or diagnostics, so equal hashes across entities
	// are insufficient to share the retained wire representation.
	sum := sha256.Sum256([]byte(effect.SourceKey + "\x00" + effect.Section + "\x00" + effect.ConditionKey + "\x00" + dataIdentity))
	hash := hex.EncodeToString(sum[:])
	current, err := q.GetCurrentResultIdentity(ctx, queries.GetCurrentResultIdentityParams{
		Provider: provider, SourceKey: effect.SourceKey, Section: effect.Section, ConditionKey: effect.ConditionKey,
	})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	found := err == nil
	canUpdate := !found || !effect.ObservedAt.Before(current.ObservedAt) && (!effect.Partial || current.Partial)
	sameContent := found && hash == current.ContentHash && current.Partial == effect.Partial
	if !effect.Sample && !effect.Partial && !canUpdate {
		return nil
	}
	if sameContent && canUpdate && !effect.Confirm && !effect.Sample {
		return q.SaveCurrentResult(ctx, queries.SaveCurrentResultParams{
			Provider: provider, SourceKey: effect.SourceKey, Section: effect.Section,
			ConditionKey: effect.ConditionKey, ContentHash: hash, ObservedAt: effect.ObservedAt,
			EgressRegion: effect.EgressRegion, EgressGroup: effect.EgressGroup, Position: current.Position, Partial: effect.Partial,
		})
	}
	if !sameContent {
		if err := q.SaveResultContent(ctx, queries.SaveResultContentParams{
			Provider: provider, ContentHash: hash, Data: effect.Data,
		}); err != nil {
			return err
		}
	}
	position, err := q.AdvanceResultHead(ctx, provider)
	if err != nil {
		return err
	}
	operation := "updated"
	switch {
	case effect.Partial:
		operation = "partial"
	case effect.Sample:
		operation = "sample"
	case sameContent:
		operation = "confirmed"
	}
	if canUpdate {
		if err := q.SaveCurrentResult(ctx, queries.SaveCurrentResultParams{
			Provider: provider, SourceKey: effect.SourceKey, Section: effect.Section,
			ConditionKey: effect.ConditionKey, ContentHash: hash, ObservedAt: effect.ObservedAt,
			EgressRegion: effect.EgressRegion, EgressGroup: effect.EgressGroup, Position: position, Partial: effect.Partial,
		}); err != nil {
			return err
		}
	}
	if err := q.AppendResult(ctx, queries.AppendResultParams{
		Provider: provider, Position: position, SourceKey: effect.SourceKey, Section: effect.Section,
		ConditionKey: effect.ConditionKey, Operation: operation, ContentHash: hash,
		ObservedAt: effect.ObservedAt, EgressRegion: effect.EgressRegion,
	}); err != nil {
		return err
	}
	if provider == "web" && effect.Section == "rdap" {
		return q.AppendRDAPAliases(ctx, queries.AppendRDAPAliasesParams{Domain: effect.SourceKey, OriginalPosition: position})
	}
	return nil
}

// Prune removes a bounded prefix and any content freed by that prefix. The
// floor is advanced in the same transaction, including when caught-up readers
// need to distinguish an empty page from a lost cursor.
func (s *Service) Prune(ctx context.Context, provider string, cutoff time.Time) (int, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	q := queries.New(tx)
	if _, err := q.LockResultHead(ctx, provider); err != nil {
		return 0, err
	}
	rows, err := q.PruneResultPrefix(ctx, queries.PruneResultPrefixParams{Provider: provider, Cutoff: cutoff})
	if err != nil || len(rows) == 0 {
		return 0, err
	}
	hashes := make([]string, 0, len(rows))
	var end int64
	for _, row := range rows {
		end = max(end, row.Position)
		hashes = append(hashes, row.ContentHash)
	}
	if err := q.SaveResultRetentionFloor(ctx, queries.SaveResultRetentionFloorParams{
		Provider: provider, ThroughPosition: end,
	}); err != nil {
		return 0, err
	}
	if err := q.DeleteUnreferencedResultContent(ctx, queries.DeleteUnreferencedResultContentParams{
		Provider: provider, Hashes: hashes,
	}); err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return len(rows), nil
}
