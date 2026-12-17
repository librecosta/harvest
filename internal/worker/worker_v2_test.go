package worker

import (
	"bytes"
	"context"
	json "encoding/json/v2"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"uuid"

	"github.com/librecosta/harvest/internal/collection"
	"github.com/librecosta/harvest/internal/config"
	"github.com/librecosta/harvest/internal/egress"
	"github.com/librecosta/harvest/internal/protocol"
	"github.com/librecosta/harvest/internal/provider"
)

func TestAssignmentDeadlineWithClockSkew(t *testing.T) {
	received := time.Now()
	reserved := received.Add(2 * time.Second)
	a := protocol.Assignment{
		Work:      collection.Work{LeaseUntil: reserved.Add(time.Minute), WindowEnd: reserved.Add(time.Minute)},
		ValidFrom: reserved, ValidUntil: reserved.Add(6 * time.Second),
	}
	if got, want := assignmentDeadline(received, a), received.Add(6*time.Second-authorizationMargin); !got.Equal(want) {
		t.Fatalf("deadline = %s, want %s", got, want)
	}
	a.ValidFrom = time.Time{}
	if got, want := assignmentDeadline(received, a), a.ValidUntil.Add(-authorizationMargin); !got.Equal(want) {
		t.Fatalf("deadline without reservation start = %s, want %s", got, want)
	}
}

func TestAdmissionCutoffDoesNotCancelAnActiveRequest(t *testing.T) {
	profile := egress.ProfileConfig{Name: "direct-cn", Mode: egress.Direct, DirectRegion: "cn"}
	cfg := config.V2Worker{Concurrency: 1, Egress: egress.Config{Profiles: []egress.ProfileConfig{profile}}}
	pool := egress.NewPool(cfg.Egress)
	defer pool.Close()
	route := pool.Advertise(1)[0]
	claim := protocol.Assignment{Group: "fixture", Class: provider.WebHTTP, Requests: 2,
		Network: egress.Plan{Paths: []egress.Advertisement{route}},
		Policy:  protocol.Policy{Requests: 120, WindowSeconds: 60, Burst: 2, Concurrency: 1, TimeoutSeconds: 120, MaxAttempts: 2}}
	trip := provider.RoundTrip{Class: claim.Class, PathID: route.ID, Method: http.MethodGet, Target: "https://example.org"}
	now := time.Now()
	claim.RequestUntil = now.Add(500 * time.Millisecond)
	claim.ValidUntil = now.Add(150 * time.Second)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	execute := func(ctx context.Context, _ provider.Request, options provider.NetworkOptions) (provider.Result, error) {
		finish, err := options.Admit(ctx, trip)
		if err != nil {
			t.Fatalf("first request could not start: %v", err)
		}
		if !sleepContext(ctx, time.Until(claim.RequestUntil.Add(20*time.Millisecond))) {
			t.Fatal("admitted request was cancelled at the quota cutoff")
		}
		finish(provider.Usage{Outcome: "success", Latency: 520 * time.Millisecond})
		if _, err := options.Admit(ctx, trip); !errors.Is(err, egress.ErrDeferred) {
			t.Fatalf("second request unexpectedly admitted: %v", err)
		}
		return provider.Result{State: "partial", Code: "network_quota_deferred", EgressRegion: "cn"}, nil
	}
	r := newRuntime(cfg, slog.New(slog.DiscardHandler), pool, execute)
	r.authorizedUntil = now.Add(time.Minute)
	key := rateKey{claim.Group, claim.Class}
	r.rates.setup(key, claim.Policy)
	r.rates.groups[key].tokens = 1
	out, ok := r.collect(ctx, provider.Request{}, claim)
	if !ok || out.Deferred || !out.RequestWindowClosed || out.Requests != 1 || !out.RequestStarted.Before(claim.RequestUntil) ||
		!out.RequestFinished.After(claim.RequestUntil) || out.FailureStage != "" {
		t.Fatalf("incorrect cross-window accounting: %+v", out)
	}
	r.execute = func(ctx context.Context, _ provider.Request, options provider.NetworkOptions) (provider.Result, error) {
		if _, err := options.Admit(ctx, trip); !errors.Is(err, egress.ErrDeferred) {
			t.Fatalf("expired start window unexpectedly admitted: %v", err)
		}
		return provider.Result{}, nil
	}
	out, ok = r.collect(ctx, provider.Request{}, claim)
	if !ok || !out.Deferred || !out.RequestWindowClosed || out.Requests != 0 || !out.RequestStarted.IsZero() {
		t.Fatalf("waiting consumed an attempt: %+v", out)
	}
}

const fixtureName = "HARVEST_V2_TEST_WORKER"

func TestRDAPMissingRegistryDoesNotWaitForQuota(t *testing.T) {
	usage := &usageTotals{}
	assignment := protocol.Assignment{Class: provider.RDAP}
	result := provider.Result{State: "failed", Code: egress.ErrRegistryMissing.Error(), EgressRegion: "CN"}
	terminal := usage.submission(assignment, result)
	if terminal.Deferred || terminal.Requests != 0 || terminal.Result.Code != result.Code {
		t.Fatalf("no-request terminal outcome: %+v", terminal)
	}
	result.Code = "network_quota_deferred"
	waiting := usage.submission(assignment, result)
	if !waiting.Deferred || waiting.Requests != 0 || waiting.Result.State != "" {
		t.Fatalf("quota waiting must stay deferred: %+v", waiting)
	}
}

func TestTwoNativeWorkersRetryReceiptsWithoutReplay(t *testing.T) {
	type processState struct {
		boot, work uuid.UUID
		first      []byte
	}
	states := map[string]*processState{
		strings.Repeat("a", 32): {},
		strings.Repeat("b", 32): {},
	}
	var mu sync.Mutex
	confirmed := make(chan uuid.UUID, len(states))
	center := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		state := states[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]
		if state == nil {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		now := time.Now()
		switch r.URL.Path {
		case protocol.HeartbeatPath:
			var input protocol.HeartbeatRequest
			if !decodeFixture(t, r, &input) || input.Version != protocol.Version || input.BootID == uuid.Nil() || len(input.Paths) != 1 {
				http.Error(w, "invalid heartbeat", http.StatusBadRequest)
				return
			}
			state.boot = input.BootID
			want, _ := json.Marshal(protocol.HeartbeatResponse{Version: protocol.Version, AuthorizedUntil: now.Add(10 * time.Second), Leases: input.Leases})
			_, _ = w.Write(want)
		case protocol.ClaimPath:
			var input protocol.ClaimRequest
			if !decodeFixture(t, r, &input) || input.Version != protocol.Version || input.BootID != state.boot || input.Slots != 1 {
				http.Error(w, "invalid claim", http.StatusBadRequest)
				return
			}
			out := protocol.ClaimResponse{Version: protocol.Version, RetryAfterMillis: 50}
			if state.work == uuid.Nil() {
				a := fixtureAssignment(now)
				state.work, out.Work = a.Work.ID, []protocol.Assignment{a}
			}
			body, _ := json.Marshal(out)
			_, _ = w.Write(body)
		case protocol.ResultsPath:
			body, err := io.ReadAll(r.Body)
			var input protocol.ResultsRequest
			if err != nil || json.Unmarshal(body, &input) != nil || input.Version != protocol.Version ||
				input.BootID != state.boot || len(input.Results) != 1 {
				http.Error(w, "invalid result", http.StatusBadRequest)
				return
			}
			got := input.Results[0]
			if got.Lease.ID != state.work || got.HTTPStatus != http.StatusOK || got.Requests != 1 || got.Deferred || got.Result.State != "succeeded" ||
				len(got.Result.Sections) != 1 || !bytes.Contains(got.Result.Sections[0].Data, []byte(`"player_count":0`)) {
				t.Errorf("invalid result at Center: %+v", got)
				http.Error(w, "invalid observation", http.StatusBadRequest)
				return
			}
			if state.first == nil {
				state.first = body
				http.Error(w, "lost receipt", http.StatusServiceUnavailable)
				return
			}
			if !bytes.Equal(body, state.first) {
				t.Error("result receipt retry changed the submitted bytes")
				http.Error(w, "changed result", http.StatusConflict)
				return
			}
			out, _ := json.Marshal(protocol.ResultsResponse{Version: protocol.Version,
				Receipts: []protocol.Acknowledgement{{WorkID: state.work, Status: "accepted"}}})
			_, _ = w.Write(out)
			confirmed <- state.boot
		default:
			t.Error("unexpected worker control route")
			http.NotFound(w, r)
		}
	}))
	defer center.Close()
	first := startNativeWorker(t, center.URL, "first", strings.Repeat("a", 32))
	second := startNativeWorker(t, center.URL, "second", strings.Repeat("b", 32))
	defer first()
	defer second()

	ids := make(map[uuid.UUID]struct{})
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	for range 2 {
		select {
		case id := <-confirmed:
			ids[id] = struct{}{}
		case <-ctx.Done():
			t.Fatal("native Workers did not complete both immutable submissions")
		}
	}
	if len(ids) != 2 {
		t.Fatalf("expected distinct boot IDs for the two processes: %v", ids)
	}
}

func TestResultDeliveryPreservesAccountingAndFencing(t *testing.T) {
	now := time.Now().UTC()
	a := fixtureAssignment(now)
	sub := protocol.Submission{
		Lease: a.Work.LeaseToken, AllowanceID: a.AllowanceID, Requests: 1, LatencyMillis: 12,
		RequestStarted: now.Add(-12 * time.Millisecond), RequestFinished: now, RetryAfterSeconds: 30,
		Result: provider.Result{State: "succeeded", EgressRegion: "cn",
			Sections: []provider.Section{{Kind: "players", Data: []byte(`{"fixture":"private-payload"}`)}}},
	}
	for _, tc := range []struct {
		name, failure, report string
		status                int
		receipt               string
	}{
		{"gateway limit", "http_rejected", "result_too_large", 413, ""},
		{"invalid request", "http_rejected", "result_rejected", 400, ""},
		{"unprocessable content", "http_rejected", "result_rejected", 422, ""},
		{"invalid result", "invalid_result", "result_rejected", 200, "invalid"},
		{"stale lease", "lease_conflict", "", 200, "conflict"},
		{"unauthorized", "http_rejected", "", 401, ""},
		{"lost receipt then rejection", "transport", "", 413, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var bodies [][]byte
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				body, err := io.ReadAll(req.Body)
				if err != nil || req.URL.Path != protocol.ResultsPath {
					t.Error("invalid result request")
				}
				bodies = append(bodies, body)
				if tc.failure == "transport" && len(bodies) == 1 {
					panic(http.ErrAbortHandler)
				}
				w.WriteHeader(tc.status)
				if tc.receipt != "" {
					_ = json.MarshalWrite(w, protocol.ResultsResponse{Version: protocol.Version,
						Receipts: []protocol.Acknowledgement{{WorkID: a.Work.ID, Status: tc.receipt}}})
				}
			}))
			var logs bytes.Buffer
			client := newWorkerClient(config.V2WorkerCenter{URL: server.URL, Token: "fixture-credential"})
			r := runtime{api: client, boot: uuid.NewV7(), log: slog.New(slog.NewJSONHandler(&logs, nil))}
			r.submit(t.Context(), a, sub)
			server.Close()
			mu.Lock()
			defer mu.Unlock()
			want := 1
			if tc.report != "" || tc.failure == "transport" {
				want = 2
			}
			if len(bodies) != want {
				t.Fatalf("got %d submissions, want %d", len(bodies), want)
			}
			if tc.failure == "transport" && !bytes.Equal(bodies[0], bodies[1]) {
				t.Fatal("uncertain delivery changed the result")
			}
			if tc.report != "" {
				failed := sub
				failed.Result = provider.Result{State: "failed", Code: tc.report, EgressRegion: "cn"}
				expected, err := json.Marshal(protocol.ResultsRequest{Version: protocol.Version, BootID: r.boot, Results: []protocol.Submission{failed}})
				if err != nil || !bytes.Equal(bodies[1], expected) {
					t.Fatal("failure report changed the lease, usage or other submission metadata")
				}
			}
			log := logs.String()
			if !strings.Contains(log, tc.failure) || !strings.Contains(log, a.AllowanceID.String()) ||
				!strings.Contains(log, a.Work.ID.String()) || !strings.Contains(log, "body_bytes") ||
				!strings.Contains(log, "http_status") || strings.Contains(log, "private-payload") || strings.Contains(log, client.token) {
				t.Fatal("missing or unsafe result diagnostics")
			}
		})
	}
}

func fixtureAssignment(now time.Time) protocol.Assignment {
	region := "cn"
	return protocol.Assignment{
		Work: collection.Work{LeaseToken: collection.LeaseToken{ID: uuid.NewV7(), LeaseID: uuid.NewV7(), LeaseGeneration: 1},
			RunID: uuid.NewV7(), Provider: "steam", Kind: "steam.players", CanonicalSourceKey: "440",
			Scope: collection.Scope{EgressRegion: region}, WindowStart: now.Add(-time.Minute),
			WindowEnd: now.Add(time.Minute), LeaseUntil: now.Add(8 * time.Second)},
		AllowanceID: uuid.NewV7(),
		Network: egress.Plan{Profile: "direct-cn", Mode: egress.Direct, Paths: []egress.Advertisement{{
			Profile: "direct-cn", Mode: egress.Direct, ID: "direct", Kind: "direct", Region: region, State: "healthy", Capacity: 1,
		}}},
		Group: "cn", Class: provider.SteamWebAPI, Requests: 2, ValidUntil: now.Add(6 * time.Second),
		Policy: protocol.Policy{Requests: 100, WindowSeconds: 1, Burst: 1, Concurrency: 1,
			TimeoutSeconds: 1, MaxAttempts: 2, CooldownSeconds: 8},
	}
}

func decodeFixture(t *testing.T, r *http.Request, out any) bool {
	t.Helper()
	if err := json.UnmarshalRead(r.Body, out, json.RejectUnknownMembers(true)); err != nil {
		t.Errorf("invalid worker request: %v", err)
		return false
	}
	return true
}

func startNativeWorker(t *testing.T, centerURL, name, token string, extraEnv ...string) func() {
	t.Helper()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(binary, "-test.run", "^TestWorkerProcessHelper$")
	cmd.Env = append(os.Environ(), fixtureName+"=1", fixtureName+"_URL="+centerURL,
		fixtureName+"_NAME="+name, fixtureName+"_TOKEN="+token)
	cmd.Env = append(cmd.Env, extraEnv...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	var reports bytes.Buffer
	cmd.Stdout, cmd.Stderr = &reports, &reports
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	return func() {
		_ = stdin.Close()
		exit := make(chan error, 1)
		go func() { exit <- cmd.Wait() }()
		select {
		case err := <-exit:
			if err != nil {
				t.Errorf("native Worker %s exited: %v %s", name, err, reports.String())
			}
		case <-time.After(5 * time.Second):
			_ = cmd.Process.Kill()
			<-exit
			t.Errorf("native Worker %s could not stop cleanly", name)
		}
	}
}

func TestWorkerProcessHelper(t *testing.T) {
	if os.Getenv(fixtureName) != "1" {
		return
	}
	region := os.Getenv(fixtureName + "_REGION")
	if region == "" {
		region = "cn"
	}
	cfg := config.V2Worker{Name: os.Getenv(fixtureName + "_NAME"), Concurrency: 1,
		Center: config.V2WorkerCenter{URL: os.Getenv(fixtureName + "_URL"), Token: os.Getenv(fixtureName + "_TOKEN")},
		Egress: egress.Config{Profiles: []egress.ProfileConfig{{Name: "direct-cn", Mode: egress.Direct, DirectRegion: region}}}}
	pool := egress.NewPool(cfg.Egress)
	defer pool.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		_, _ = io.Copy(io.Discard, os.Stdin)
		cancel()
	}()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	execute := func(ctx context.Context, req provider.Request, options provider.NetworkOptions) (provider.Result, error) {
		count++
		if count != 1 {
			t.Error("confirmed work was re-executed")
		}
		if barrier := os.Getenv(fixtureName + "_BARRIER"); barrier != "" {
			if err := os.WriteFile(filepath.Join(barrier, cfg.Name), nil, 0600); err != nil {
				return provider.Result{}, err
			}
			for {
				entries, err := os.ReadDir(barrier)
				if err != nil {
					return provider.Result{}, err
				}
				if len(entries) == 2 {
					break
				}
				if !sleepContext(ctx, 50*time.Millisecond) {
					return provider.Result{}, ctx.Err()
				}
			}
		}
		finish, err := options.Admit(ctx, provider.RoundTrip{Class: provider.SteamWebAPI, PathID: "direct", Method: http.MethodGet, Target: req.Key})
		if err != nil {
			return provider.Result{}, err
		}
		finish(provider.Usage{Outcome: "success", HTTPStatus: http.StatusOK, Latency: time.Millisecond})
		result, err := provider.Collect(ctx, req, playersFixture{})
		result.EgressRegion = options.Plan.Paths[0].Region
		return result, err
	}
	r := newRuntime(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), pool, execute)
	defer r.api.http.CloseIdleConnections()
	if err := r.run(ctx, listener); err != nil {
		t.Fatal(err)
	}
}

type playersFixture struct{}

func (playersFixture) Do(r *http.Request) (*http.Response, error) {
	app := r.URL.Query().Get("appid")
	if r.URL.Host != "api.steampowered.com" || (app != "440" && app != "730") {
		return nil, egress.ErrPolicy
	}
	return &http.Response{StatusCode: http.StatusOK, Request: r,
		Header: http.Header{"Content-Type": {"application/json"}},
		Body:   io.NopCloser(strings.NewReader(`{"response":{"result":1,"player_count":0}}`))}, nil
}

func TestWorkerLocalLimitsRespectCooldown(t *testing.T) {
	rate := newLocalRates()
	state := filepath.Join(t.TempDir(), "worker-cooldowns.json")
	if err := rate.loadStore(state, "local-test"); err != nil {
		t.Fatal(err)
	}
	key := rateKey{group: "test", class: provider.SteamStorefront}
	policy := protocol.Policy{Requests: 100, WindowSeconds: 1, Burst: 1, Concurrency: 1}
	rate.setup(key, policy)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	done, err := rate.reserve(ctx, key, "example.com")
	if err != nil {
		t.Fatal(err)
	}
	saturated, stop := context.WithTimeout(ctx, 50*time.Millisecond)
	defer stop()
	if _, err := rate.reserve(saturated, key, "example.com"); !errors.Is(err, egress.ErrDeferred) {
		t.Fatalf("inflight host and group did not block the next request, error %v", err)
	}
	done(provider.Usage{Outcome: "throttled", RetryAfter: 10 * time.Second})
	if _, err := rate.reserve(ctx, key, "different.example.com"); !errors.Is(err, egress.ErrDeferred) {
		t.Fatalf("Retry-After did not block the group on another destination, error %v", err)
	}
	restarted := newLocalRates()
	if err := restarted.loadStore(state, "local-test"); err != nil {
		t.Fatal(err)
	}
	restarted.setup(key, policy)
	if _, err := restarted.reserve(ctx, key, "different.example.com"); !errors.Is(err, egress.ErrDeferred) {
		t.Fatalf("Worker restart lost active cooldown, error %v", err)
	}
}

func TestPlayersFailureDiagnostic(t *testing.T) {
	var work protocol.Assignment
	work.Work.Kind = "steam.players"
	for _, usage := range []provider.Usage{{HTTPStatus: 404}, {HTTPStatus: 429, Outcome: "throttled"}, {FailureStage: "connection"}} {
		totals := &usageTotals{}
		totals.countIfAvailable(1)
		totals.complete(provider.SteamWebAPI, work.Policy, usage)
		got := totals.submission(work, provider.Result{State: "failed"})
		if got.HTTPStatus != usage.HTTPStatus || got.FailureStage != usage.FailureStage || got.Requests != 1 {
			t.Fatalf("incorrect diagnostic after %+v: %+v", usage, got)
		}
	}
}

func TestWebRefusalsOnlyAffectCurrentWork(t *testing.T) {
	rate := newLocalRates()
	key := rateKey{group: "test", class: provider.WebHTTP}
	policy := protocol.Policy{Requests: 1000, WindowSeconds: 1, Burst: 2, Concurrency: 1, CooldownSeconds: 60}
	rate.setup(key, policy)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()

	for _, usage := range []provider.Usage{{Outcome: "denied"}, {Outcome: "throttled", RetryAfter: 10 * time.Second}} {
		totals := &usageTotals{}
		done, err := rate.reserve(ctx, key, "blocked.example.com")
		if err != nil {
			t.Fatal(err)
		}
		done(usage)
		totals.complete(key.class, policy, usage)
		if totals.available(2) != (usage.Outcome == "denied") || totals.retryAfter != usage.RetryAfter {
			t.Fatalf("incorrect Work retry state after %s", usage.Outcome)
		}
		other, err := rate.reserve(ctx, key, "other.example.com")
		if err != nil {
			t.Fatalf("%s blocked another website: %v", usage.Outcome, err)
		}
		other(provider.Usage{})
	}

	robots := (&usageTotals{}).submission(protocol.Assignment{Class: provider.WebHTTP},
		provider.Result{State: "failed", Code: "robots_blocked"})
	if robots.Deferred || robots.Requests != 0 || robots.Result.Code != "robots_blocked" {
		t.Fatal("cached Robots refusal must complete without a network request")
	}
}

func TestWorkerAuthorizationCancelsRevokedAndExpiredLeases(t *testing.T) {
	pool := egress.NewPool(egress.Config{})
	defer pool.Close()
	r := newRuntime(config.V2Worker{}, slog.New(slog.DiscardHandler), pool, nil)
	defer r.revoke()
	now := time.Now()
	old, oldCancel := context.WithCancel(t.Context())
	fresh, freshCancel := context.WithCancel(t.Context())
	defer oldCancel()
	defer freshCancel()
	oldWork := &activeWork{assignment: fixtureAssignment(now), cancel: oldCancel}
	newWork := &activeWork{assignment: fixtureAssignment(now), cancel: freshCancel}
	r.active[oldWork.assignment.Work.ID] = oldWork
	r.active[newWork.assignment.Work.ID] = newWork

	// The newer Work arrived while the heartbeat was in flight and was
	// therefore absent from its request as well as its response.
	r.acceptHeartbeat(protocol.HeartbeatResponse{Version: protocol.Version, AuthorizedUntil: now.Add(300 * time.Millisecond)},
		map[collection.LeaseToken]*activeWork{oldWork.assignment.Work.LeaseToken: oldWork})
	if old.Err() == nil || fresh.Err() != nil {
		t.Fatal("worker did not cancel exactly the reported revoked Work")
	}
	select {
	case <-fresh.Done():
		if r.ready() {
			t.Fatal("worker remained ready after authorization expiry")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("worker executed past its authorization cutoff")
	}
}

func TestWorkerPreservesObservationsAtGrantCutoff(t *testing.T) {
	cfg := config.V2Worker{Concurrency: 1, Egress: egress.Config{Profiles: []egress.ProfileConfig{
		{Name: "direct-cn", Mode: egress.Direct, DirectRegion: "cn"},
	}}}
	pool := egress.NewPool(cfg.Egress)
	defer pool.Close()
	execute := func(ctx context.Context, req provider.Request, options provider.NetworkOptions) (provider.Result, error) {
		complete, err := options.Admit(ctx, provider.RoundTrip{Class: provider.SteamWebAPI, PathID: egress.Direct})
		if err != nil {
			return provider.Result{}, err
		}
		complete(provider.Usage{Outcome: "success"})
		result, err := provider.Collect(ctx, req, playersFixture{})
		result.EgressRegion = "cn"
		<-ctx.Done()
		return result, err
	}
	r := newRuntime(cfg, slog.New(slog.DiscardHandler), pool, execute)
	now := time.Now()
	r.authorizedUntil = now.Add(time.Minute)
	assignment := fixtureAssignment(now)
	r.rates.setup(rateKey{assignment.Group, assignment.Class}, assignment.Policy)
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	result, ok := r.collect(ctx, provider.Request{Provider: "steam", Kind: "steam.players", Key: "440"}, assignment)
	if !ok || result.Result.State != "succeeded" || result.Requests != 1 {
		t.Fatalf("grant cutoff discarded a completed operation: %+v", result)
	}
}
