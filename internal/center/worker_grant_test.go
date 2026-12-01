package center

import (
	"testing"
	"time"

	"github.com/librecosta/harvest/internal/collectors"
	"github.com/librecosta/harvest/internal/network"
)

func TestObservationsMustComeFromAuthorizedGrantWindow(t *testing.T) {
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	grant := network.Grant{ReservedAt: start, ExpiresAt: start.Add(time.Minute)}
	result := collectors.Result{Sections: []collectors.Section{{ObservedAt: start}, {ObservedAt: start.Add(30 * time.Second)}}}
	if !observedWithinGrant(result, grant) {
		t.Fatal("observations in the authorized window rejected")
	}
	result.Sections[1].ObservedAt = grant.ExpiresAt
	if observedWithinGrant(result, grant) {
		t.Fatal("observation crossed the grant expiry into a different budget window")
	}
	result.Sections[1].ObservedAt = start.Add(-time.Nanosecond)
	if observedWithinGrant(result, grant) {
		t.Fatal("observation before grant issue accepted")
	}
}
