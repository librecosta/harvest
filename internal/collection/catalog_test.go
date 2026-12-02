package collection

import (
	"encoding/json/jsontext"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/librecosta/harvest/internal/collectors"
)

func TestCatalogPlanUsesOneIndependentScope(t *testing.T) {
	spec := PlanSpec{
		Provider: "steam", Kind: steamCatalogKind, Enabled: true,
		Schedule: ScheduleSpec{Type: FixedInterval, TimeZone: "UTC", Anchor: time.Unix(1_800_000_000, 0).UTC(), IntervalSeconds: 3600},
		Scopes:   []Scope{{EgressRegion: "cn"}},
	}
	plan, _, err := spec.validate()
	if err != nil || plan.Scopes[0].EgressRegion != "" || plan.Scopes[0].EgressSet != "INTL" {
		t.Fatalf("independent Catalog scope rejected: %v", err)
	}
	spec.Scopes = append(spec.Scopes, Scope{EgressRegion: "intl"})
	if _, _, err := spec.validate(); err == nil {
		t.Fatal("Catalog accepted multiple parallel cursor owners")
	}
	spec.Scopes = []Scope{{Language: "english", Market: "US"}}
	if _, _, err := spec.validate(); err == nil {
		t.Fatal("Catalog accepted product Storefront scope")
	}
}

func TestCatalogPageValidatesStoredCursorAndFullSteamFields(t *testing.T) {
	now := time.Now().UTC()
	params := jsontext.Value(`{"if_modified_since":0,"last_appid":10,"max_results":64}`)
	req := collectors.Request{Provider: "steam", Kind: steamCatalogKind, Key: "public", Params: params, Scope: collectors.Scope{EgressRegion: "cn"}}
	valid := fmt.Sprintf(`{"request":%s,"apps":[{"appid":20,"name":"A Game","last_modified":%d,"price_change_number":18446744073709551615}],"have_more_results":true,"last_appid":20}`, params, now.Unix()-10)
	result := collectors.Result{State: "succeeded", EgressRegion: "cn", Sections: []collectors.Section{
		{Kind: "catalog", State: "present", Data: jsontext.Value(valid), ObservedAt: now},
	}}
	normalized, err := collectors.Normalize(req, result)
	if err != nil {
		t.Fatal(err)
	}
	page, err := readCatalogPage(params, normalized.Sections[0].Data)
	if err != nil || !page.More || page.Last != 20 || !strings.Contains(string(page.Apps), "18446744073709551615") {
		t.Fatalf("lossy Catalog page %+v (%v)", page, err)
	}
	for label, body := range map[string]string{
		"mismatched request": strings.Replace(valid, `"last_appid":10`, `"last_appid":11`, 1),
		"nonadvancing page":  strings.Replace(valid, `"last_appid":20`, `"last_appid":10`, 1),
		"empty continuation": fmt.Sprintf(`{"request":%s,"apps":[],"have_more_results":true,"last_appid":20}`, params),
	} {
		t.Run(label, func(t *testing.T) {
			result.Sections[0].Data = jsontext.Value(body)
			if _, err := collectors.Normalize(req, result); err == nil {
				t.Fatal("invalid Catalog page accepted")
			}
		})
	}
}
