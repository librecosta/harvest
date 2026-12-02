// Package protocol defines the Harvest Center–Worker HTTP contract.
package protocol

import (
	"time"
	"uuid"

	"github.com/librecosta/harvest/internal/collection"
	"github.com/librecosta/harvest/internal/collectors"
	"github.com/librecosta/harvest/internal/egress"
)

const (
	Version       = 2
	HeartbeatPath = "/internal/v2/workers/heartbeat"
	ClaimPath     = "/internal/v2/workers/claim"
	ResultsPath   = "/internal/v2/workers/results"
	MaxSlots      = 32
	MaxResults    = 4
	MaxResultBody = 8 << 20
)

type HeartbeatRequest struct {
	Version int                     `json:"version"`
	BootID  uuid.UUID               `json:"boot_id"`
	Paths   []egress.Advertisement  `json:"paths"`
	Catalog bool                    `json:"catalog"`
	Leases  []collection.LeaseToken `json:"leases"`
}

type HeartbeatResponse struct {
	Version         int                     `json:"version"`
	AuthorizedUntil time.Time               `json:"authorized_until"`
	Leases          []collection.LeaseToken `json:"leases"`
}

type ClaimRequest struct {
	Version int       `json:"version"`
	BootID  uuid.UUID `json:"boot_id"`
	Slots   int       `json:"slots"`
	Catalog bool      `json:"catalog"`
}

type ClaimResponse struct {
	Version          int          `json:"version"`
	Work             []Assignment `json:"work"`
	RetryAfterMillis int          `json:"retry_after_millis"`
}

type Assignment struct {
	Work         collection.Work `json:"work"`
	AllowanceID  uuid.UUID       `json:"allowance_id"`
	Network      egress.Plan     `json:"network"`
	Group        string          `json:"group"`
	Class        string          `json:"class"`
	Requests     int             `json:"requests"`
	ValidFrom    time.Time       `json:"valid_from,omitzero"`
	ValidUntil   time.Time       `json:"valid_until"`
	RequestUntil time.Time       `json:"request_until,omitzero"`
	Policy       Policy          `json:"policy"`
}

type Policy struct {
	Requests        int `json:"requests"`
	WindowSeconds   int `json:"window_seconds"`
	Burst           int `json:"burst"`
	Concurrency     int `json:"concurrency"`
	TimeoutSeconds  int `json:"timeout_seconds"`
	MaxAttempts     int `json:"max_attempts"`
	RetrySeconds    int `json:"retry_seconds"`
	CooldownSeconds int `json:"cooldown_seconds"`
}

type ResultsRequest struct {
	Version int          `json:"version"`
	BootID  uuid.UUID    `json:"boot_id"`
	Results []Submission `json:"results"`
}

type Submission struct {
	Lease               collection.LeaseToken `json:"lease"`
	AllowanceID         uuid.UUID             `json:"allowance_id"`
	Result              collectors.Result     `json:"result"`
	Requests            int                   `json:"requests"`
	RetryAfterSeconds   int                   `json:"retry_after_seconds"`
	LatencyMillis       int64                 `json:"latency_millis"`
	FailureStage        string                `json:"failure_stage,omitempty"`
	Deferred            bool                  `json:"deferred"`
	RequestStarted      time.Time             `json:"request_started_at,omitzero"`
	RequestFinished     time.Time             `json:"request_finished_at,omitzero"`
	RequestWindowClosed bool                  `json:"request_window_closed,omitempty"`
}

// TerminalWithoutRequest permits the RDAP bootstrap map to establish a terminal
// source outcome without paying for a registry request. There is no registry
// to contact when the public bootstrap map lacks the requested suffix.
func TerminalWithoutRequest(class string, result collectors.Result) bool {
	return class == collectors.RDAP && result.State == "failed" && result.Code == egress.ErrRegistryMissing.Error()
}

type Acknowledgement struct {
	WorkID uuid.UUID `json:"work_id"`
	Status string    `json:"status"`
}

type ResultsResponse struct {
	Version  int               `json:"version"`
	Receipts []Acknowledgement `json:"receipts"`
}
