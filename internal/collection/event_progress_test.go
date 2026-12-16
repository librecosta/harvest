package collection

import (
	json "encoding/json/v2"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/librecosta/harvest/internal/config"
	"github.com/librecosta/harvest/internal/database"
	"github.com/librecosta/harvest/internal/database/queries"
	"github.com/librecosta/harvest/internal/provider"
)

func eventEntries(ids ...string) []pageEntry {
	out := make([]pageEntry, len(ids))
	for i, id := range ids {
		out[i] = pageEntry{ID: id, Post: int64(100 + i)}
	}
	return out
}

func TestHistoryAndConcurrentArrivals(t *testing.T) {
	var p queries.HarvestV2SteamEventProgress
	w := eventWalk{Window: eventHistoryStart()}
	if w.step(&p, eventEntries("10", "20", "9")) != "" || w.Window.Anchor != "9" || w.Window.Count != 15 || p.Complete {
		t.Fatal("short page was not continued in upstream order")
	}
	// Simulate a restart with only the stored checkpoint.
	raw, err := json.Marshal(w)
	w = eventWalk{}
	if err != nil || json.Unmarshal(raw, &w) != nil || w.step(&p, eventEntries("9")) != "" || p.Complete || w.Verify != "10" {
		t.Fatal("history did not schedule head verification")
	}
	if w.step(&p, eventEntries("16", "15", "14", "13")) != "" || p.Head != "" || w.Window.Anchor != "13" {
		t.Fatal("missed new announcements during backfill")
	}
	if w.step(&p, eventEntries("13", "12", "11", "10")) != "" || p.Head != "16" || !p.Complete || w.Window.Count != 0 {
		t.Fatal("head not confirmed")
	}
	if w.step(&p, eventEntries("22", "21", "20", "19")) != "" || w.Window.Anchor != "19" || p.Head != "16" {
		t.Fatal("unrelated known ID is not the old head")
	}
	if w.step(&p, eventEntries("19", "18", "17", "15")) != "" || p.Head != "16" {
		t.Fatal("removed head advanced prematurely")
	}
	if w.step(&p, eventEntries("15")) != "" || p.Head != "22" {
		t.Fatal("terminal anchor must close a missing-head gap")
	}
}

func TestEventTraversalRejectsBrokenChains(t *testing.T) {
	for _, bad := range [][]pageEntry{nil, eventEntries("4", "2"), eventEntries("3", "3"), eventEntries("3", "5")} {
		var p queries.HarvestV2SteamEventProgress
		w := eventWalk{Window: eventHistoryStart()}
		w.step(&p, eventEntries("5", "4", "3"))
		if w.step(&p, bad) == "" || p.Complete || p.Head != "" {
			t.Fatalf("accepted broken continuation %v", bad)
		}
	}
	var p queries.HarvestV2SteamEventProgress
	w := eventWalk{Window: eventHistoryStart()}
	if w.step(&p, nil) != "" || !p.Complete || p.Head != "" {
		t.Fatal("explicit empty first page")
	}
	a := Scope{Language: "english", Window: eventHistoryStart()}
	b := a
	b.Window.Anchor = "100"
	b.Window.Count = provider.EventPageSize - 1
	c := b
	c.Window.Anchor = "101"
	if a.key() == b.key() || b.key() == c.key() {
		t.Fatal("different pages share a work identity")
	}
}

func TestNativeEventCheckpoint(t *testing.T) {
	if *partialNativeConfig == "" {
		t.Skip("requires migrated disposable PostgreSQL")
	}
	cfg, err := config.LoadV2Center(*partialNativeConfig)
	if err != nil || cfg.Database.Host != "127.0.0.1" || !strings.HasSuffix(cfg.Database.Name, "_native_test") {
		t.Fatal("expected disposable loopback database")
	}
	ctx := t.Context()
	pool, err := database.Open(ctx, cfg.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	q := queries.New(tx)
	run, id := uuid.NewV7(), uuid.NewV7()
	_, err = tx.Exec(ctx, `INSERT INTO harvest_v2.collection_runs(id,provider,kind,execution,scopes,window_start,window_end,state,work_count)
 VALUES($1,'steam','steam.events','manual','[{}]',now(),now()+interval '1 hour','running',1)`, run)
	if err != nil {
		t.Fatal(err)
	}
	_, err = tx.Exec(ctx, `INSERT INTO harvest_v2.run_items(id,run_id,canonical_source_key,scope_key,scope) VALUES($1,$2,'730','initial','{}')`, id, run)
	if err != nil {
		t.Fatal(err)
	}
	scope := Scope{Language: "english"}
	scope.Window, err = beginEventHistory(ctx, q, "730", scope.Language, id)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	row := queries.LockWorkReceiptFenceRow{CanonicalSourceKey: "730", ID: id, StartedAt: &now}
	check := func(result provider.Result, want string) queries.HarvestV2SteamEventProgress {
		t.Helper()
		reason, err := advanceEvents(ctx, q, row, scope, result)
		if err != nil || reason != want {
			t.Fatalf("checkpoint: %s %v", reason, err)
		}
		progress, err := q.LockSteamProgress(ctx, queries.LockSteamProgressParams{AppID: "730", Language: "english"})
		if err != nil || progress.Complete || progress.Head != "" {
			t.Fatal("premature completion", err)
		}
		return progress
	}
	success := provider.Result{State: "succeeded", Sections: []provider.Section{{Data: []byte(`{"events":[{"announcement_gid":"50"},{"announcement_gid":"40"}]}`)}}}
	next := check(success, "")
	if next.WorkID == nil || *next.WorkID == id {
		t.Fatal("missing continuation")
	}
	if *check(success, "").WorkID != *next.WorkID {
		t.Fatal("duplicate advanced checkpoint")
	}
	var w eventWalk
	for _, count := range []int{15, 7, 3, 1} {
		if json.Unmarshal(next.Checkpoint, &w) != nil || w.Window.Anchor != "40" || w.Window.Count != count {
			t.Fatalf("bad continuation %+v", w)
		}
		row.ID, scope.Window = *next.WorkID, w.Window
		if count == 1 {
			next = check(provider.Result{State: "failed", Code: "source_incomplete"}, "event_page_incomplete")
		} else if count == 7 {
			next = check(provider.Result{State: "partial", Code: "incomplete"}, "")
		} else {
			next = check(provider.Result{State: "failed", Code: "source_incomplete"}, "")
		}
	}
	if next.WorkID != nil {
		t.Fatal("infinite shrinking")
	}
	resumed, err := beginEventHistory(ctx, q, "730", "english", uuid.NewV7())
	if err != nil || resumed != w.Window {
		t.Fatal("failed to resume the exact page", err)
	}

	// A queued continuation can expire without sending a request. The next
	// explicit walk must use that page, including its reduced window.
	progress, err := q.LockSteamProgress(ctx, queries.LockSteamProgressParams{AppID: "730", Language: "english"})
	if err != nil || progress.WorkID == nil {
		t.Fatal("missing resumed work", err)
	}
	_, err = tx.Exec(ctx, `INSERT INTO harvest_v2.run_items(id,run_id,canonical_source_key,scope_key,scope)
		VALUES($1,$2,'730','waiting','{}')`, *progress.WorkID, run)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(ctx, `UPDATE harvest_v2.collection_runs SET window_start=now()-interval '25 hours',
		window_end=now()-interval '1 hour' WHERE id=$1`, run); err != nil {
		t.Fatal(err)
	}
	if err = q.ExpireCollectionWork(ctx, run); err != nil {
		t.Fatal(err)
	}
	resumed, err = beginEventHistory(ctx, q, "730", "english", uuid.NewV7())
	if err != nil || resumed != w.Window {
		t.Fatal("queue expiry reset the history checkpoint", err)
	}
	if _, err = tx.Exec(ctx, `INSERT INTO harvest_v2.steam_event_progress(app_id,language,complete,head)
		VALUES('730','schinese',true,'51')`); err != nil {
		t.Fatal(err)
	}
	covered, err := completedHistoryLanguages(ctx, q, "730")
	if err != nil || !covered["schinese"] || covered["english"] {
		t.Fatal("resuming history would replay completed languages", err)
	}
}

func TestHistoryUsesBothLanguagesAndPriceDefaultsToHK(t *testing.T) {
	for _, kind := range []string{"steam.events", "steam.price"} {
		scopes, err := normalizedRequestScopes(kind, defaultScopes(kind))
		if err != nil {
			t.Fatal(err)
		}
		if kind == "steam.events" && (len(scopes) != 2 || scopes[0].Language == scopes[1].Language) {
			t.Fatal(scopes)
		}
		if kind == "steam.price" && (len(scopes) != 1 || scopes[0].Market != "HK" || scopes[0].Language != "schinese" || scopes[0].EgressSet != "INTL") {
			t.Fatal(scopes)
		}
	}
	if _, err := (Scope{Language: "english", Market: "US"}).normalized("steam.price"); err == nil {
		t.Fatal("accepted duplicate US task")
	}
}
