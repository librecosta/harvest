package collection

import (
	"errors"
	"strconv"
	"time"
	_ "time/tzdata"
)

const (
	FixedInterval = "interval"
	LocalClock    = "local_clock"
)

type ScheduleSpec struct {
	Type            string    `json:"type"`
	TimeZone        string    `json:"time_zone"`
	Anchor          time.Time `json:"anchor"`
	IntervalSeconds int       `json:"interval_seconds,omitempty"`
	LocalTime       string    `json:"local_time,omitempty"`
}

type schedule struct {
	ScheduleSpec
	zone         *time.Location
	hour, minute int
}

func newSchedule(spec ScheduleSpec, kind string) (schedule, error) {
	if spec.Anchor.Year() < 2000 || spec.Anchor.Year() > 2100 || spec.Anchor.Nanosecond() != 0 || spec.TimeZone == "" || spec.TimeZone == "Local" {
		return schedule{}, errors.New("invalid schedule anchor or time zone")
	}
	zone, err := time.LoadLocation(spec.TimeZone)
	if err != nil {
		return schedule{}, errors.New("invalid IANA time zone")
	}
	spec.Anchor = spec.Anchor.UTC()
	s := schedule{ScheduleSpec: spec, zone: zone}
	switch spec.Type {
	case FixedInterval:
		if spec.LocalTime != "" || spec.IntervalSeconds < 60 || spec.IntervalSeconds > 90*86400 {
			return schedule{}, errors.New("invalid interval schedule")
		}
	case LocalClock:
		if spec.IntervalSeconds != 0 || len(spec.LocalTime) != 5 || spec.LocalTime[2] != ':' {
			return schedule{}, errors.New("expected local time HH:MM")
		}
		hour, hErr := strconv.Atoi(spec.LocalTime[:2])
		minute, mErr := strconv.Atoi(spec.LocalTime[3:])
		for _, i := range []int{0, 1, 3, 4} {
			if spec.LocalTime[i] < '0' || spec.LocalTime[i] > '9' {
				return schedule{}, errors.New("expected local time HH:MM")
			}
		}
		if hErr != nil || mErr != nil || hour > 23 || minute > 59 {
			return schedule{}, errors.New("expected local time HH:MM")
		}
		s.hour, s.minute = hour, minute
	default:
		return schedule{}, errors.New("unknown schedule type")
	}
	if kind == "steam.players" && (s.Type != FixedInterval || s.IntervalSeconds != 3600 || s.Anchor != s.Anchor.Truncate(time.Hour)) {
		return schedule{}, errors.New("Players requires UTC-aligned hourly windows")
	}
	return s, nil
}

// A repeated wall time uses its first occurrence. A nonexistent wall time skips that day.
func (s schedule) wallSlot(day time.Time) time.Time {
	year, month, date := day.Date()
	wall := time.Date(year, month, date, s.hour, s.minute, 0, 0, time.UTC)
	var first time.Time
	for cursor, stop := wall.Add(-36*time.Hour), wall.Add(36*time.Hour); cursor.Before(stop); {
		local := cursor.In(s.zone)
		_, offset := local.Zone()
		candidate := wall.Add(-time.Duration(offset) * time.Second)
		if at := candidate.In(s.zone); at.Year() == year && at.Month() == month && at.Day() == date && at.Hour() == s.hour && at.Minute() == s.minute && (first.IsZero() || candidate.Before(first)) {
			first = candidate
		}
		_, end := local.ZoneBounds()
		if end.IsZero() || !end.After(cursor) {
			break
		}
		cursor = end
	}
	return first
}

func (s schedule) atOrBefore(now time.Time) time.Time {
	if now.Before(s.Anchor) {
		return time.Time{}
	}
	if s.Type == FixedInterval {
		step := time.Duration(s.IntervalSeconds) * time.Second
		return s.Anchor.Add(now.Sub(s.Anchor) / step * step)
	}
	day := calendarDate(now.In(s.zone))
	firstDay := calendarDate(s.Anchor.In(s.zone))
	for !day.Before(firstDay) {
		if slot := s.wallSlot(day); !slot.IsZero() && !slot.Before(s.Anchor) && !slot.After(now) {
			return slot
		}
		day = day.AddDate(0, 0, -1)
	}
	return time.Time{}
}

func (s schedule) next(after time.Time) time.Time {
	if s.Type == FixedInterval {
		if after.Before(s.Anchor) {
			return s.Anchor
		}
		return s.atOrBefore(after).Add(time.Duration(s.IntervalSeconds) * time.Second)
	}
	day := calendarDate(maxTime(after, s.Anchor).In(s.zone))
	for {
		if slot := s.wallSlot(day); slot.After(after) && !slot.Before(s.Anchor) {
			return slot
		}
		day = day.AddDate(0, 0, 1)
	}
}

func (s schedule) manualEnd(now time.Time) time.Time {
	if s.Type == FixedInterval {
		if now.Before(s.Anchor) {
			// Before the first slot, give the manual Run its own full interval.
			return now.Add(time.Duration(s.IntervalSeconds) * time.Second)
		}
		return s.next(now)
	}
	next, bound := s.next(now), now.Add(25*time.Hour)
	if next.After(bound) {
		return bound
	}
	return next
}

func calendarDate(t time.Time) time.Time {
	year, month, day := t.Date()
	return time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
}

func maxTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}
