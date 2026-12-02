package collectors

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"time"
	"uuid"

	"github.com/librecosta/harvest/internal/provider"
)

var assetKinds = [...]string{"icon", "manifest"}

// runAssets derives one eligible icon and one eligible manifest from bounded
// same-origin homepage discovery. The icon may fall back to /favicon.ico;
// there is no conventional path for a manifest.
func runAssets(task provider.Task, html jsontext.Value, execute func(operation, provider.Task) (Result, error)) (Result, error) {
	if len(html) == 0 {
		httpOp := operations["web.http"]
		httpTask := task
		httpTask.Offer, httpTask.Params = httpOp.Offer, jsontext.Value("{}")
		home, err := execute(httpOp, httpTask)
		if err != nil {
			return Result{}, err
		}
		switch home.Code {
		case "network_quota_deferred", "network_budget_exhausted", "upstream_throttled", "upstream_auth":
			return unavailableAssets(home.Code), nil
		}
		for _, s := range home.Sections {
			if s.Kind == "html" && s.State == "present" {
				html = s.Data
				break
			}
		}
	}
	op := operations["web.assets"]
	out := Result{Sections: make([]Section, 0, len(assetKinds))}
	for _, kind := range assetKinds {
		t := assetTask(task, kind, html)
		if kind == "manifest" && t.WebPath == "" {
			out.Sections = append(out.Sections, assetSection(kind, "unavailable", "candidate_unavailable"))
			continue
		}
		res, err := execute(op, t)
		if err != nil {
			return Result{}, err
		}
		section := res.Sections[0]
		delete(section.Dimensions, "selection")
		out.Sections = append(out.Sections, section)
	}
	setAssetStatus(&out)
	return normalizeAssets(op, task, out)
}

func assetTask(task provider.Task, kind string, html jsontext.Value) provider.Task {
	params := provider.AssetParams{Kind: kind}
	for index := range 5 {
		params.Index = index
		path, sizes := provider.ApprovedAssetPath(task.ExternalKey, params, html)
		if path != "" {
			task.WebPath, task.AssetSizes = path, sizes
			break
		}
	}
	if task.WebPath != "" || kind == "manifest" {
		// The provider's internal marker selects the discovered-path parser.
		// V2 never exposes the marker or accepts it as request input.
		marker := uuid.NewV7()
		params.ObservationID = &marker
	} else {
		params.Index = 0
	}
	task.Params, _ = json.Marshal(params)
	return task
}

func unavailableAssets(evidence string) Result {
	out := Result{State: "failed", Code: evidence}
	for _, kind := range assetKinds {
		out.Sections = append(out.Sections, assetSection(kind, "unavailable", evidence))
	}
	return out
}

func assetSection(kind, state, evidence string) Section {
	return Section{Kind: "assets", Dimensions: map[string]string{"asset": kind}, State: state,
		Evidence: evidence, ObservedAt: time.Now().UTC()}
}

func setAssetStatus(out *Result) {
	valid := 0
	out.Code = ""
	for _, s := range out.Sections {
		if s.State == "present" {
			valid++
		} else if out.Code == "" || s.Evidence == "network_quota_deferred" {
			out.Code = s.Evidence
		}
	}
	switch valid {
	case len(assetKinds):
		out.State = "succeeded"
	case 0:
		out.State = "failed"
	default:
		out.State = "partial"
	}
}

func normalizeAssets(op operation, task provider.Task, result Result) (Result, error) {
	if len(result.Sections) == 0 && result.State == "failed" && result.Code == "request_window_closed" {
		return result, nil
	}
	if len(result.Sections) != len(assetKinds) {
		return Result{}, ErrResult
	}
	sections := make([]Section, 0, len(assetKinds))
	for i, kind := range assetKinds {
		s := result.Sections[i]
		if s.Kind != "assets" || len(s.Dimensions) != 1 || s.Dimensions["asset"] != kind ||
			s.ObservedAt.Year() < 1970 || s.ObservedAt.After(time.Now().Add(2*time.Minute)) {
			return Result{}, ErrResult
		}
		t := assetTask(task, kind, nil)
		scope := op.Observation.Scopes(t)[0]
		if _, err := normalizeSection(op.Observation, t, scope, &s); err != nil {
			return Result{}, err
		}
		sections = append(sections, s)
	}
	out := Result{Sections: sections, EgressRegion: result.EgressRegion}
	setAssetStatus(&out)
	if out.State != result.State || out.Code != result.Code || out.State != "succeeded" && out.Code == "" {
		return Result{}, ErrResult
	}
	return out, nil
}
