package results

import (
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/librecosta/harvest/internal/database/queries"
	"github.com/librecosta/harvest/internal/provider"
)

const (
	eventArticleSection      = "event_article"
	eventInteractionsSection = "event_interactions"
)

type eventCondition struct {
	AnnouncementGID string `json:"announcement_gid"`
	Language        string `json:"language"`
}

func recordSteamEvents(ctx context.Context, q *queries.Queries, effect Effect) error {
	articles, err := provider.SteamEventRecords(effect.SourceKey, effect.Data)
	if err != nil {
		return ErrInvalid
	}
	// A page may be truncated or stop including an article. Each validated
	// item is a complete fact for its own identity, with no omission deletes.
	effect.Partial, effect.Confirm, effect.Sample = false, false, false
	effect.SemanticHash = ""
	for _, item := range articles {
		key, err := json.Marshal(eventCondition{item.AnnouncementGID, item.Language})
		if err != nil {
			return err
		}
		effect.ConditionKey = string(key)
		effect.Section, effect.Data = eventArticleSection, item.Article
		if item.Author == "" && item.Language == "0" {
			effect.Data, err = keepEventAuthor(ctx, q, effect)
			if err != nil {
				return err
			}
		}
		if err := record(ctx, q, "steam", effect); err != nil {
			return err
		}
		if err := recordSteamEventInteractions(ctx, q, effect, item.Interactions); err != nil {
			return err
		}
	}
	return nil
}

func recordSteamEventInteractions(ctx context.Context, q *queries.Queries, effect Effect, counts provider.SteamEventInteractions) error {
	if counts == (provider.SteamEventInteractions{}) {
		return nil
	}
	if counts.Comments == nil || counts.VotesUp == nil || counts.VotesDown == nil {
		raw, err := q.GetCurrentResultData(ctx, queries.GetCurrentResultDataParams{
			Provider: "steam", SourceKey: effect.SourceKey, Section: eventInteractionsSection, ConditionKey: effect.ConditionKey,
		})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if err == nil {
			var previous provider.SteamEventInteractions
			if err := json.Unmarshal(raw, &previous, json.RejectUnknownMembers(true)); err != nil {
				return err
			}
			counts = mergeEventInteractions(previous, counts)
		}
	}
	data, err := json.Marshal(counts)
	if err != nil {
		return err
	}
	effect.Section, effect.Data = eventInteractionsSection, data
	return record(ctx, q, "steam", effect)
}

func mergeEventInteractions(previous, current provider.SteamEventInteractions) provider.SteamEventInteractions {
	if current.Comments == nil {
		current.Comments = previous.Comments
	}
	if current.VotesUp == nil {
		current.VotesUp = previous.VotesUp
	}
	if current.VotesDown == nil {
		current.VotesDown = previous.VotesDown
	}
	return current
}

// Optional News evidence may be absent on a fallback or a later refresh.
func keepEventAuthor(ctx context.Context, q *queries.Queries, e Effect) ([]byte, error) {
	old, err := q.GetCurrentResultData(ctx, queries.GetCurrentResultDataParams{Provider: "steam", SourceKey: e.SourceKey, Section: eventArticleSection, ConditionKey: e.ConditionKey})
	if errors.Is(err, pgx.ErrNoRows) {
		return e.Data, nil
	}
	if err != nil {
		return nil, err
	}
	var byline struct {
		Author jsontext.Value `json:"author"`
	}
	if err = json.Unmarshal(old, &byline); err != nil || len(byline.Author) == 0 {
		return e.Data, err
	}
	var article map[string]jsontext.Value
	if err = json.Unmarshal(e.Data, &article); err != nil {
		return nil, err
	}
	article["author"] = byline.Author
	return json.Marshal(article)
}
