package collection

import (
	"testing"
	"time"
)

func parseTime(t *testing.T, raw string) time.Time {
	t.Helper()
	d, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestLocalClockDST(t *testing.T) {
	for _, tt := range []struct {
		name, clock, now, prior, next string
	}{
		{"spring skips nonexistent time", "02:30", "2025-03-09T16:00:00Z", "2025-03-08T07:30:00Z", "2025-03-10T06:30:00Z"},
		{"fall picks the first repeated time", "01:30", "2025-11-02T06:00:00Z", "2025-11-02T05:30:00Z", "2025-11-03T06:30:00Z"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s, err := newSchedule(ScheduleSpec{Type: LocalClock, TimeZone: "America/New_York", LocalTime: tt.clock,
				Anchor: parseTime(t, "2025-01-01T00:00:00Z")}, "web.http")
			if err != nil {
				t.Fatal(err)
			}
			now := parseTime(t, tt.now)
			if prior, next := s.atOrBefore(now), s.next(now); !prior.Equal(parseTime(t, tt.prior)) || !next.Equal(parseTime(t, tt.next)) {
				t.Fatalf("slots around %s: got %s and %s, want %s and %s", now, prior, next, tt.prior, tt.next)
			}
		})
	}
}

func TestHourlyPlayersUsesNewestWindow(t *testing.T) {
	spec := ScheduleSpec{Type: FixedInterval, TimeZone: "Asia/Shanghai", IntervalSeconds: 3600,
		Anchor: parseTime(t, "2025-07-01T08:00:00+08:00")}
	s, err := newSchedule(spec, "steam.players")
	if err != nil {
		t.Fatal(err)
	}
	now := parseTime(t, "2025-07-21T09:03:55Z")
	if prior, next := s.atOrBefore(now), s.next(now); !prior.Equal(now.Truncate(time.Hour)) || !next.Equal(now.Truncate(time.Hour).Add(time.Hour)) {
		t.Fatalf("restart must use the current hour, got %s to %s", prior, next)
	}
	spec.Anchor = spec.Anchor.Add(time.Minute)
	if _, err := newSchedule(spec, "steam.players"); err == nil {
		t.Fatal("accepted a nonaligned Players window")
	}
}

func TestManualIntervalBeforeFirstSlotGetsFullWindow(t *testing.T) {
	anchor := parseTime(t, "2025-07-01T00:00:00Z")
	s, err := newSchedule(ScheduleSpec{Type: FixedInterval, TimeZone: "UTC", IntervalSeconds: 60, Anchor: anchor}, "web.http")
	if err != nil {
		t.Fatal(err)
	}
	now := anchor.Add(-250 * time.Millisecond)
	manualEnd := s.manualEnd(now)
	if want := now.Add(time.Minute); !manualEnd.Equal(want) {
		t.Fatalf("manual deadline before first slot is %v, want %v", manualEnd, want)
	}
	if firstSlot := s.next(now); !firstSlot.Equal(anchor) || !firstSlot.Before(manualEnd) {
		t.Fatalf("first scheduled slot must keep its phase while the manual Run is active: %v", firstSlot)
	}
	if established := s.manualEnd(anchor.Add(20 * time.Second)); !established.Equal(anchor.Add(time.Minute)) {
		t.Fatalf("manual Run under an established schedule changed its window: %v", established)
	}
}

func TestExplicitSteamScopes(t *testing.T) {
	input := PlanSpec{Provider: "steam", Kind: "steam.details", Schedule: ScheduleSpec{Type: FixedInterval, TimeZone: "UTC", IntervalSeconds: 86400,
		Anchor: parseTime(t, "2025-07-01T00:00:00Z")}, Scopes: []Scope{{Language: "en", Market: "us"}, {Language: "zh-cn", Market: "cn"}}}
	spec, _, err := input.validate()
	if err != nil || len(spec.Scopes) != 2 || spec.Scopes[0].Language != "english" || spec.Scopes[1].Market != "CN" {
		t.Fatalf("explicit paired scopes were not preserved: %+v (%v)", spec.Scopes, err)
	}
	input.Scopes = append(input.Scopes, Scope{Language: "english", Market: "US"})
	if _, _, err := input.validate(); err == nil {
		t.Fatal("accepted duplicate effective request conditions")
	}
}
