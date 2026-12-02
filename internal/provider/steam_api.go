package provider

import (
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"

	"github.com/librecosta/harvest/internal/egress"
)

type steamPlayersSample struct {
	steamSource
	Count  *int64 `json:"player_count"`
	Result int    `json:"result"`
}

func acquireSteamPlayers(ctx context.Context, t SourceRequest, network egress.Client) Result {
	sdk, err := newSteamClient(ctx, network, steamPlayersLimit)
	if err != nil {
		return steamFailed(t, "policy_denied", "players")
	}
	defer sdk.Close()
	body, err := sdk.API.SteamUserStats.GetNumberOfCurrentPlayersRaw(ctx, steamAppID(t))
	if err != nil {
		return steamFailed(t, steamError(err), "players")
	}
	// The SDK owns the request. Its typed integer collapses null, missing
	// and explicit zero, so check presence in the bounded response here.
	var raw struct {
		Response struct {
			Result int     `json:"result"`
			Count  *int64  `json:"player_count"`
			AppID  *uint32 `json:"appid"`
		} `json:"response"`
	}
	if json.Unmarshal(body, &raw) != nil || raw.Response.Count == nil || *raw.Response.Count < 0 ||
		raw.Response.AppID != nil && *raw.Response.AppID != steamAppID(t) {
		return steamFailed(t, "source_invalid", "players")
	}
	if raw.Response.Result != 1 {
		return steamFailed(t, "steam_unavailable", "players")
	}
	return steamResult("", steamSegment(t, "players", "", steamPlayersSample{steamProvenance(t), raw.Response.Count, raw.Response.Result}))
}

func normalizeSteamPlayers(t SourceRequest, _ SectionScope, state string, data jsontext.Value) (jsontext.Value, jsontext.Value, error) {
	v, err := ResultObject[steamPlayersSample](data)
	valid := err == nil && state == "present" && v.steamSource == steamProvenance(t) && v.Result == 1 && v.Count != nil && *v.Count >= 0
	return webData(valid, v, nil)
}
