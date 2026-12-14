package collection

import (
	"errors"
	"fmt"
	"strings"
	"time"
	"uuid"

	"github.com/librecosta/harvest/internal/provider"
)

var (
	ErrInvalid  = errors.New("invalid collection configuration")
	ErrConflict = errors.New("collection revision or identity conflict")
	ErrNotFound = errors.New("collection plan or run not found")
)

// Scope records the actual request conditions that distinguish work within a plan.
type Scope struct {
	Language     string               `json:"language,omitempty"`
	Market       string               `json:"market,omitempty"`
	EgressRegion string               `json:"egress_region,omitempty"`
	EgressSet    string               `json:"egress_set,omitempty"`
	Resolver     string               `json:"resolver,omitempty"`
	Window       provider.EventWindow `json:"window,omitzero"`
}

func (s Scope) key() string {
	key := strings.Join([]string{s.Language, s.Market, s.EgressRegion, s.Resolver}, "/")
	if s.EgressSet != "" {
		key += "/" + s.EgressSet
	}
	if s.Window.Count > 0 {
		key += fmt.Sprintf("/%t/%s/%d/%d", s.Window.History, s.Window.Anchor, s.Window.Count, s.Window.EndDate)
	}
	return key
}

func (s Scope) normalized(kind string) (Scope, error) {
	if s.Window != (provider.EventWindow{}) {
		return Scope{}, ErrInvalid
	}
	s.Language = strings.ToLower(s.Language)
	s.Market = strings.ToUpper(s.Market)
	s.EgressRegion = strings.ToUpper(s.EgressRegion)
	s.EgressSet = strings.ToUpper(s.EgressSet)
	if strings.HasPrefix(kind, "steam.") {
		s.EgressRegion, s.EgressSet = "", "INTL"
	}
	if s.EgressSet != "" && s.EgressSet != "CN" && s.EgressSet != "INTL" ||
		s.EgressSet != "" && s.EgressRegion != "" || s.EgressRegion == "INTL" || s.EgressRegion == "AUTO" {
		return Scope{}, errors.New("invalid egress scope")
	}
	if s.EgressRegion != "" && !validRegion(s.EgressRegion) {
		return Scope{}, errors.New("invalid egress region")
	}
	switch s.Language {
	case "en", "en-us":
		s.Language = "english"
	case "zh-cn", "zh-hans":
		s.Language = "schinese"
	}
	language := s.Language == "english" || s.Language == "schinese"
	market := s.Market == "CN" || s.Market == "US" || s.Market == "HK"
	switch kind {
	case "steam.price":
		if s.Language != "schinese" || provider.SteamPriceCurrency(s.Market) == "" || s.Resolver != "" {
			return Scope{}, errors.New("Steam price requires schinese and a supported price-only market")
		}
	case "steam.details", "steam.assets":
		if !language || !market || s.Resolver != "" {
			return Scope{}, errors.New("Steam details and assets require one language and market per scope")
		}
	case "steam.events":
		if !language || s.Market != "" || s.Resolver != "" {
			return Scope{}, errors.New("Steam events scope requires one language")
		}
	case "web.dns":
		if s.Resolver == "" {
			s.Resolver = "google-public-dns"
		}
		if s.Language != "" || s.Market != "" || s.Resolver != "google-public-dns" {
			return Scope{}, errors.New("unsupported DNS scope")
		}
	default:
		if s.Language != "" || s.Market != "" || s.Resolver != "" {
			return Scope{}, errors.New("collection kind does not support those request conditions")
		}
	}
	return s, nil
}

func validRegion(region string) bool {
	if len(region) > 24 || region == "" {
		return false
	}
	for _, c := range region {
		if !(c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

type PlanSpec struct {
	Provider string       `json:"provider"`
	Kind     string       `json:"kind"`
	Enabled  bool         `json:"enabled"`
	Schedule ScheduleSpec `json:"schedule"`
	Scopes   []Scope      `json:"scopes"`
}

func (p PlanSpec) validate() (PlanSpec, schedule, error) {
	switch p.Kind {
	case "steam.price", "steam.details", "steam.assets", "steam.events", "steam.players",
		"web.http", "web.dns", "web.tls", "web.rdap":
		if !strings.HasPrefix(p.Kind, p.Provider+".") {
			return PlanSpec{}, schedule{}, ErrInvalid
		}
	default:
		return PlanSpec{}, schedule{}, ErrInvalid
	}
	s, err := newSchedule(p.Schedule, p.Kind)
	if err != nil {
		return PlanSpec{}, schedule{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if len(p.Scopes) == 0 || len(p.Scopes) > 16 || p.Kind == "steam.players" && len(p.Scopes) != 1 {
		return PlanSpec{}, schedule{}, fmt.Errorf("%w: unsupported scope count", ErrInvalid)
	}
	seen := make(map[string]struct{}, len(p.Scopes))
	scopes := make([]Scope, 0, len(p.Scopes))
	for _, raw := range p.Scopes {
		scope, err := raw.normalized(p.Kind)
		if err != nil {
			return PlanSpec{}, schedule{}, fmt.Errorf("%w: %v", ErrInvalid, err)
		}
		if _, exists := seen[scope.key()]; exists {
			return PlanSpec{}, schedule{}, fmt.Errorf("%w: duplicate scope", ErrInvalid)
		}
		seen[scope.key()] = struct{}{}
		scopes = append(scopes, scope)
	}
	p.Schedule, p.Scopes = s.ScheduleSpec, scopes
	return p, s, nil
}

type Plan struct {
	ID           uuid.UUID  `json:"id"`
	Revision     int64      `json:"revision"`
	NextSlotAt   time.Time  `json:"next_slot_at"`
	LastMissedAt *time.Time `json:"last_missed_at,omitempty"`
	UpdatedAt    time.Time  `json:"updated_at"`
	PlanSpec
}

type Run struct {
	ID             uuid.UUID  `json:"id"`
	PlanID         *uuid.UUID `json:"plan_id,omitempty"`
	Provider       string     `json:"provider"`
	Kind           string     `json:"kind"`
	PlanRevision   *int64     `json:"plan_revision,omitempty"`
	Execution      string     `json:"execution"`
	Scopes         []Scope    `json:"scopes"`
	SlotAt         *time.Time `json:"slot_at,omitempty"`
	WindowStart    time.Time  `json:"window_start"`
	WindowEnd      time.Time  `json:"window_end"`
	State          string     `json:"state"`
	Result         *string    `json:"result,omitempty"`
	SourceCount    int64      `json:"source_count"`
	WorkCount      int64      `json:"work_count"`
	CompletedCount int64      `json:"completed_count"`
	PartialCount   int64      `json:"partial_count"`
	FailedCount    int64      `json:"failed_count"`
	ExpiredCount   int64      `json:"expired_count"`
	CancelledCount int64      `json:"cancelled_count"`
	CreatedAt      time.Time  `json:"created_at"`
	PreparedAt     *time.Time `json:"prepared_at,omitempty"`
	FinishedAt     *time.Time `json:"finished_at,omitempty"`
}

type LeaseToken struct {
	ID              uuid.UUID `json:"id"`
	LeaseID         uuid.UUID `json:"lease_id"`
	LeaseGeneration int64     `json:"lease_generation"`
}

type Work struct {
	LeaseToken
	RunID              uuid.UUID `json:"run_id"`
	Provider           string    `json:"provider"`
	Kind               string    `json:"kind"`
	CanonicalSourceKey string    `json:"canonical_source_key"`
	Scope              Scope     `json:"scope"`

	WindowStart time.Time `json:"window_start"`
	WindowEnd   time.Time `json:"window_end"`
	LeaseUntil  time.Time `json:"lease_until"`
}
