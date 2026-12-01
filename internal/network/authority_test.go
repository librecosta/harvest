package network

import (
	json "encoding/json/v2"
	"testing"
	"time"
	"uuid"

	"github.com/librecosta/harvest/internal/database/v2queries"
	"github.com/librecosta/harvest/internal/egress"
)

func TestFixedWindowStartsAtUTCEpochBoundary(t *testing.T) {
	now := time.Date(2026, 12, 1, 8, 2, 3, 4, time.FixedZone("+08", 8*3600))
	start, end := fixedWindow(now, 300)
	if start.Format(time.RFC3339) != "2026-12-01T00:00:00Z" || end.Format(time.RFC3339) != "2026-12-01T00:05:00Z" {
		t.Fatalf("wrong fixed window: %v - %v", start, end)
	}
	dayStart, dayEnd := fixedWindow(now, 86400)
	if !dayStart.Equal(start) || dayEnd.Format(time.RFC3339) != "2026-12-02T00:00:00Z" {
		t.Fatalf("wrong UTC daily budget window: %v - %v", dayStart, dayEnd)
	}
	if got := earlier(dayEnd, time.Time{}, end, now.Add(time.Minute)); !got.Equal(now.Add(time.Minute)) {
		t.Fatalf("grant outlives the earliest deadline: %v", got)
	}
}

func TestAssignedPathMustMatchAllAdvertisedConditions(t *testing.T) {
	ad := egress.Advertisement{Profile: "regional", ID: egress.Direct, Mode: egress.PreferProxy, Kind: egress.Direct,
		Region: "HK", State: "healthy", Capacity: 2}
	node := v2queries.HarvestV2NetworkNode{Profile: ad.Profile, PathID: ad.ID, Region: "HK"}
	paths, err := normalizeAdvertisements([]egress.Advertisement{ad})
	if err != nil || len(paths) != 1 || paths[0].Region != "hk" {
		t.Fatalf("path not normalized: %+v, %v", paths, err)
	}
	if _, ok := readyPath(paths, node, time.Now()); !ok {
		t.Fatal("configured path was not eligible")
	}
	node.Region = "CN"
	if _, ok := readyPath(paths, node, time.Now()); ok {
		t.Fatal("matched a path from another region")
	}
	if _, err := normalizeAdvertisements([]egress.Advertisement{ad, ad}); err == nil {
		t.Fatal("accepted two advertisements for a single path")
	}
	ad.Mode = egress.RequireProxy
	if _, err := normalizeAdvertisements([]egress.Advertisement{ad}); err == nil {
		t.Fatal("accepted a direct path as a proxy-required path")
	}
}

func TestGrantBindsWorkFenceAndActualRequestClass(t *testing.T) {
	id, worker := uuid.NewV7(), "worker-cn"
	input := ReserveInput{LeaseID: id, Generation: 3, Worker: worker, Class: "steam_web_api"}
	row := v2queries.LockWorkReceiptFenceRow{LeaseID: &id, LeaseGeneration: 3, LeaseOwner: &worker,
		State: "leased", LeaseValid: true, Kind: "steam.players"}
	if !grantMatchesWork(input, row) {
		t.Fatal("current Work fence was rejected")
	}
	row.Kind = "steam.events"
	if grantMatchesWork(input, row) {
		t.Fatal("issued a Web API grant for Storefront Work")
	}
	row.Kind, row.LeaseGeneration = "steam.players", 4
	if grantMatchesWork(input, row) {
		t.Fatal("issued a grant for a stale generation")
	}
}

func TestPolicySnapshotPreservesRevisionAndWireLimits(t *testing.T) {
	var decoded struct {
		Revision      int64 `json:"revision"`
		Requests      int   `json:"requests"`
		WindowSeconds int   `json:"window_seconds"`
	}
	encoded, err := json.Marshal(Policy{PolicySpec: PolicySpec{Requests: 5, WindowSeconds: 300}, Revision: 7})
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(encoded, &decoded); err != nil || decoded.Revision != 7 || decoded.Requests != 5 || decoded.WindowSeconds != 300 {
		t.Fatalf("wrong policy snapshot: %s, %v", encoded, err)
	}
}

func TestCapacitySharesWorkerSlotsAcrossEgressGroups(t *testing.T) {
	paths := []estimatedPath{
		{worker: "same", capacity: EgressCapacity{Group: "burst", AvailableSlots: 2, RecentLatency: time.Second,
			Limit: CapacityLimit{Requests: 60, Window: time.Minute}}},
		{worker: "same", capacity: EgressCapacity{Group: "steady", AvailableSlots: 2, RecentLatency: 2 * time.Second,
			Limit: CapacityLimit{Requests: 60, Window: time.Minute}}},
	}
	allocated := allocateWorkerSlots(paths, map[string]int64{"same": 2})
	if len(allocated) != 2 || allocated[0].AvailableSlots != 1 || allocated[1].AvailableSlots != 1 {
		t.Fatalf("one physical worker acquired too many slots or saturated one route: %+v", allocated)
	}
}
