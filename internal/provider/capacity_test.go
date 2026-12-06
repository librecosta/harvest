package provider

import (
	"testing"

	"github.com/librecosta/harvest/internal/egress"
)

func TestCompiledRequestBoundsForPlanDemand(t *testing.T) {
	for kind, expected := range map[string]int{"steam.details": 1, "steam.events": 2, "steam.players": 1, "web.http": 3 * (1 + egress.MaxWebRedirects), "web.dns": 8, "unknown": 0} {
		if got := MaxRequestsForKind(kind); got != expected {
			t.Errorf("%s requires up to %d requests, got %d", kind, expected, got)
		}
	}
	if MaxRequests(Request{Kind: "steam.players"}) != 0 {
		t.Fatal("strict per-Work bounds accepted a missing source identity")
	}
}
