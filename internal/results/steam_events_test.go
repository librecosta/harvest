package results

import (
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"flag"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/librecosta/harvest/internal/config"
	"github.com/librecosta/harvest/internal/database"
	"github.com/librecosta/harvest/internal/database/queries"
	"github.com/librecosta/harvest/internal/provider"
)

func TestSteamEventCountersKeepPriorKnownValues(t *testing.T) {
	zero, seven, nine := 0, 7, 9
	first := provider.SteamEventInteractions{Comments: &seven, VotesUp: &nine}
	current := mergeEventInteractions(first, provider.SteamEventInteractions{Comments: &zero})
	if current.Comments == nil || *current.Comments != 0 || current.VotesUp == nil || *current.VotesUp != 9 || current.VotesDown != nil {
		t.Fatalf("known zero or missing counter changed meaning: %+v", current)
	}
}

var eventResultsConfig = flag.String("v2-config", "", "explicit migrated disposable Harvest V2 Center YAML")

func TestNativeSteamMembershipPageScope(t *testing.T) {
	if *eventResultsConfig == "" {
		t.Skip("requires a dedicated PostgreSQL fixture")
	}
	cfg, err := config.LoadV2Center(*eventResultsConfig)
	if err != nil || cfg.Database.Host != "127.0.0.1" || !strings.HasSuffix(cfg.Database.Name, "_native_test") {
		t.Fatal("expected isolated loopback PostgreSQL", err)
	}
	ctx := t.Context()
	pool, err := database.Open(ctx, cfg.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	owner := uuid.NewV7()
	_, err = pool.Exec(ctx, `INSERT INTO harvest_v2.product_sources(id,product_key,provider,endpoint,credential_ref,enabled,member_version)
		VALUES($1,$2,'steam','http://127.0.0.1/test','fixture',true,2)`, owner, owner.String())
	check(err)
	_, err = pool.Exec(ctx, `INSERT INTO harvest_v2.source_members(product_source_id,canonical_source_key,added_version)
		VALUES($1,'3000000011',1),($1,'3000000012',2)`, owner)
	check(err)
	_, err = pool.Exec(ctx, `WITH content AS (INSERT INTO harvest_v2.result_contents(provider,content_hash,data)
		VALUES('steam',repeat('3',64),'{}') ON CONFLICT DO NOTHING)
		INSERT INTO harvest_v2.current_results(provider,source_key,section,condition_key,content_hash,observed_at,received_at,egress_region,position)
		SELECT 'steam',CASE WHEN n<=1000 THEN '3000000011' ELSE '3000000012' END,'event_article',
		jsonb_build_object('announcement_gid',n)::text,repeat('3',64),now(),now(),'us',1 FROM generate_series(1,1051) n
		ON CONFLICT DO NOTHING`)
	check(err)
	service := New(pool)
	head, err := queries.New(pool).GetResultHead(ctx, "steam")
	check(err)
	resume, err := encodeCursor(cursorState{SourceID: owner, Provider: "steam", MemberVersion: 1, Position: head.Position})
	check(err)
	for _, scoped := range []bool{false, true} {
		start := time.Now()
		token, pages, total := "", 0, 0
		for {
			page, err := service.snapshot(ctx, owner, "steam", token, resume, MaxPageSize, scoped)
			check(err)
			for _, entry := range page.Entries {
				if scoped && entry.SourceKey != "3000000012" {
					t.Fatal("unrelated history scanned")
				}
			}
			pages++
			total += len(page.Entries)
			token = page.NextPage
			if token == "" {
				break
			}
		}
		t.Logf("additions=%t rows=%d pages=%d elapsed=%s", scoped, total, pages, time.Since(start))
		if scoped && total != 51 || !scoped && total != 1051 {
			t.Fatal("incomplete membership coverage")
		}
	}
}

func TestNativeSteamEventResults(t *testing.T) {
	if *eventResultsConfig == "" {
		t.Skip("requires an explicitly migrated disposable PostgreSQL 18 database")
	}
	cfg, err := config.LoadV2Center(*eventResultsConfig)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Database.Host != "127.0.0.1" || !strings.HasSuffix(cfg.Database.Name, "_native_test") {
		t.Fatal("requires a dedicated loopback database ending _native_test")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	pool, err := database.Open(ctx, cfg.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := database.CheckSchema(ctx, pool); err != nil {
		t.Fatal(err)
	}
	app := strconv.FormatUint(2_000_000_000+uint64(time.Now().UnixNano())%1_000_000_000, 10)
	write := func(requested string, upstream eventWire, when time.Time, partial bool) {
		t.Helper()
		req := provider.Request{Provider: "steam", Kind: "steam.events", Key: app, Scope: provider.Conditions{Language: requested}}
		result, err := provider.Collect(ctx, req, upstream)
		if err != nil || result.State != "succeeded" || len(result.Sections) != 1 {
			t.Fatalf("fixture collection failed: %s %v", result.State, err)
		}
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			return Record(ctx, tx, "steam", []Effect{{SourceKey: app, Section: "events", ConditionKey: requested,
				Data: result.Sections[0].Data, ObservedAt: when, EgressRegion: "cn", Partial: partial}})
		}); err != nil {
			t.Fatal(err)
		}
	}
	const announcement = "9007199254740994"
	now := time.Now().UTC()
	body := strings.Repeat("Full long article ", 1024)
	event := func(locale int, body, counters string) eventWire {
		return eventWire(fmt.Sprintf(`{"success":1,"events":[{"appid":%s,"gid":"9007199254740993","published":1,"announcement_body":{"gid":"%s","event_gid":"9007199254740993","language":%d,"headline":"Article","body":%q%s}}]}`,
			app, announcement, locale, body, counters))
	}
	read := func(section string, language string) (hash string, pos int64, payload jsontext.Value) {
		t.Helper()
		err := pool.QueryRow(ctx, `
			SELECT r.content_hash, r.position, c.data FROM harvest_v2.current_results r
			JOIN harvest_v2.result_contents c USING (provider, content_hash)
			WHERE r.provider='steam' AND r.source_key=$1 AND r.section=$2 AND
				r.condition_key::jsonb->>'announcement_gid'=$3 AND r.condition_key::jsonb->>'language'=$4`,
			app, section, announcement, language).Scan(&hash, &pos, &payload)
		if err != nil {
			t.Fatal(err)
		}
		return
	}
	write("english", event(0, body, `,"posttime":1600000000,"commentcount":7,"voteupcount":9`), now, false)
	hash, pos, article := read(eventArticleSection, "0")
	write("schinese", event(0, body, `,"posttime":1600000000,"commentcount":0`), now.Add(time.Second), false)
	updatedHash, updatedPos, updatedArticle := read(eventArticleSection, "0")
	_, metricsPos, metrics := read(eventInteractionsSection, "0")
	if hash != updatedHash || pos != updatedPos || string(article) != string(updatedArticle) ||
		!strings.Contains(string(article), `"Studio"`) || !strings.Contains(string(article), body) || strings.Contains(string(article), "comment_count") {
		t.Fatal("a fallback confirmation or changed interaction rewrote or lost the existing article")
	}
	var counts provider.SteamEventInteractions
	if metricsPos <= pos || json.Unmarshal(metrics, &counts, json.RejectUnknownMembers(true)) != nil ||
		counts.Comments == nil || *counts.Comments != 0 || counts.VotesUp == nil || *counts.VotesUp != 9 {
		t.Fatal("interaction did not preserve zero, known vote count, or its separate content")
	}
	write("english", eventWire(`{"success":1,"events":[]}`), now.Add(2*time.Second), false)
	write("schinese", event(6, "Localized article", ""), now.Add(3*time.Second), true)
	if currentHash, _, _ := read(eventArticleSection, "0"); currentHash != hash {
		t.Fatal("empty page or a partial localized page removed the English article")
	}
	read(eventArticleSection, "6")
	var bodies int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM harvest_v2.result_buffer
		WHERE provider='steam' AND source_key=$1 AND section='event_article'`, app).Scan(&bodies); err != nil || bodies != 2 {
		t.Fatalf("wanted one immutable article per language, got %d and error %v", bodies, err)
	}
}

type eventWire string

func (w eventWire) Do(request *http.Request) (*http.Response, error) {
	if request.URL.Host == "api.steampowered.com" && strings.Contains(string(w), `"commentcount":7`) {
		var page struct {
			Events []struct {
				AppID int64 `json:"appid"`
			} `json:"events"`
		}
		if err := json.Unmarshal([]byte(w), &page); err != nil {
			return nil, err
		}
		w = eventWire(fmt.Sprintf(`{"appnews":{"appid":%[1]d,"newsitems":[{"appid":%[1]d,"feedname":"steam_community_announcements","title":"Article","date":1600000000,"author":"Studio"}]}}`, page.Events[0].AppID))
	}
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader(string(w))), Request: request}, nil
}
