package worker

import (
	"bytes"
	"context"
	json "encoding/json/v2"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/librecosta/harvest/internal/center"
	"github.com/librecosta/harvest/internal/collection"
	"github.com/librecosta/harvest/internal/config"
	"github.com/librecosta/harvest/internal/database"
	"github.com/librecosta/harvest/internal/egress"
	"github.com/librecosta/harvest/internal/network"
	"github.com/librecosta/harvest/internal/provider"
	"github.com/librecosta/harvest/internal/registry"
)

var nativeWorkerConfig = flag.String("v2-config", "", "explicit migrated disposable Harvest V2 Center YAML")

func TestNativeV2CenterAndTwoWorkers(t *testing.T) {
	if *nativeWorkerConfig == "" {
		t.Skip("requires a fresh explicitly migrated disposable PostgreSQL 18 database")
	}
	cfg, err := config.LoadV2Center(*nativeWorkerConfig)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Database.Host != "127.0.0.1" || !strings.HasSuffix(cfg.Database.Name, "_native_test") {
		t.Fatal("native test requires a dedicated loopback database ending _native_test")
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	cfg.HTTP.Listen = listener.Addr().String()
	listener.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	pool, err := database.Open(ctx, cfg.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := database.CheckSchema(ctx, pool); err != nil {
		t.Fatal(err)
	}
	var empty bool
	if err := pool.QueryRow(ctx, "SELECT NOT EXISTS (SELECT 1 FROM harvest_v2.product_sources)").Scan(&empty); err != nil || !empty {
		t.Fatalf("native Worker test requires a fresh migrated fixture database, query error: %v", err)
	}
	name := fmt.Sprintf("native-workers-%x", time.Now().UnixNano())
	workers := []config.V2Credential{
		{Name: name + "-a", Token: "native-worker-test-credential-one-0123456789"},
		{Name: name + "-b", Token: "native-worker-test-credential-two-0123456789"},
	}
	cfg.Auth.Workers = workers
	networks := network.New(pool)
	for _, worker := range workers {
		if _, err := networks.SaveWorker(ctx, network.WorkerSpec{ID: worker.Name, MaxSlots: 1, Enabled: true}, 0); err != nil {
			t.Fatal(err)
		}
		if _, err := networks.SaveNode(ctx, network.NodeSpec{Worker: worker.Name, Profile: "direct-cn", PathID: egress.Direct,
			Region: "US", EgressSet: "INTL", EgressGroup: worker.Name, Enabled: true}, 0); err != nil {
			t.Fatal(err)
		}
		if _, err := networks.SavePolicy(ctx, network.PolicySpec{EgressGroup: worker.Name, Class: provider.SteamWebAPI,
			WindowSeconds: 3600, Requests: 7200, Burst: 1, Concurrency: 1, TimeoutSeconds: 2, MaxAttempts: 1, CooldownSeconds: 2,
			Enabled: true}, 0); err != nil {
			t.Fatal(err)
		}
	}
	const upstreamToken = "native-worker-source-fixture-credential-0123456789"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+upstreamToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"app_ids":["440","730"]}`)
	}))
	defer upstream.Close()
	cfg.Auth.SourceKeys = []config.V2Credential{{Name: "native-fixture", Token: upstreamToken, Origin: upstream.URL}}
	serverCtx, stopServer := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- center.Run(serverCtx, cfg, slog.New(slog.DiscardHandler)) }()
	defer func() {
		stopServer()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("native Center stopped: %v", err)
			}
		case <-time.After(12 * time.Second):
			t.Error("native Center did not stop")
		}
	}()
	base := "http://" + cfg.HTTP.Listen
	client := &http.Client{Timeout: time.Second}
	for ctx.Err() == nil {
		res, err := client.Get(base + "/readyz")
		if err == nil {
			res.Body.Close()
			if res.StatusCode == http.StatusNoContent {
				break
			}
		}
		sleepContext(ctx, 50*time.Millisecond)
	}
	if ctx.Err() != nil {
		t.Fatal("native Center did not become ready")
	}
	management := func(method, path string, input, output any, expected int) {
		t.Helper()
		var body []byte
		if input != nil {
			data, err := json.Marshal(input)
			if err != nil {
				t.Fatal(err)
			}
			body = data
		}
		req, err := http.NewRequestWithContext(ctx, method, base+"/internal/v2/management"+path, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+cfg.Auth.Operators[0].Token)
		req.Header.Set("Content-Type", "application/json")
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if res.StatusCode != expected {
			t.Fatalf("native Center %s %s gave %d, expected %d", method, path, res.StatusCode, expected)
		}
		if output != nil {
			if err := json.UnmarshalRead(res.Body, output); err != nil {
				t.Fatal(err)
			}
		}
	}
	management(http.MethodPost, "/product-sources", registry.Registration{ProductKey: name, Provider: "steam",
		Enabled: true, Endpoint: upstream.URL, CredentialRef: "native-fixture"}, nil, http.StatusCreated)
	var plan collection.Plan
	anchor := time.Now().UTC().Truncate(time.Hour).Add(-time.Hour)
	management(http.MethodPost, "/plans", collection.PlanSpec{Provider: "steam", Kind: "steam.players", Enabled: true,
		Schedule: collection.ScheduleSpec{Type: collection.FixedInterval, TimeZone: "UTC", Anchor: anchor, IntervalSeconds: 3600},
		Scopes:   []collection.Scope{{}}}, &plan, http.StatusCreated)
	var run collection.Run
	management(http.MethodPost, "/plans/"+plan.ID.String()+"/run", nil, &run, http.StatusAccepted)
	barrier := t.TempDir()
	for _, w := range workers {
		defer startNativeWorker(t, base, w.Name, w.Token, fixtureName+"_BARRIER="+barrier, fixtureName+"_REGION=us")()
	}
	for run.State != "finished" && sleepContext(ctx, 100*time.Millisecond) {
		management(http.MethodGet, "/runs/"+run.ID.String(), nil, &run, http.StatusOK)
	}
	participants, err := os.ReadDir(barrier)
	if err != nil || len(participants) != 2 || run.State != "finished" || run.SourceCount != 2 || run.CompletedCount != 2 || run.FailedCount != 0 {
		t.Fatalf("native two-Worker Run did not complete both sources: %+v, participants=%d, error=%v", run, len(participants), err)
	}
	var recorded int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM harvest_v2.network_grants
        WHERE class='steam_web_api' AND used=1 AND settled_at IS NOT NULL AND diagnostics->>'http_status'='200'`).Scan(&recorded); err != nil || recorded != 2 {
		t.Fatalf("expected both settled Players requests to retain their HTTP status: count=%d, err=%v", recorded, err)
	}
}
