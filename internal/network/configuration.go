package network

import (
	"context"
	"errors"
	"strings"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/librecosta/harvest/internal/database/v2queries"
	"github.com/librecosta/harvest/internal/egress"
)

var (
	ErrInvalid     = errors.New("invalid network configuration or request")
	ErrConflict    = errors.New("network revision, ownership or usage conflict")
	ErrUnavailable = errors.New("network worker, path or policy is unavailable")
	ErrBudget      = errors.New("network request budget or capacity is unavailable")
)

const (
	maxSlots    = 64
	maxRequests = 128
	maxQuota    = 1_000_000_000
)

type Service struct {
	pool *pgxpool.Pool
	q    *v2queries.Queries
}

func New(pool *pgxpool.Pool) *Service {
	return &Service{pool: pool, q: v2queries.New(pool)}
}

type WorkerSpec struct {
	ID       string `json:"id"`
	MaxSlots int    `json:"max_slots"`
	Enabled  bool   `json:"enabled"`
}

type Worker struct {
	WorkerSpec
	Revision    int64      `json:"revision"`
	OnlineUntil *time.Time `json:"online_until,omitempty"`
}

type NodeSpec struct {
	ID          uuid.UUID `json:"id"`
	Worker      string    `json:"worker"`
	Profile     string    `json:"profile"`
	PathID      string    `json:"path_id"`
	Region      string    `json:"region"`
	EgressSet   string    `json:"egress_set,omitempty"`
	EgressGroup string    `json:"egress_group"`
	Enabled     bool      `json:"enabled"`
}

type Node struct {
	NodeSpec
	Revision int64 `json:"revision"`
}

type ReadyNode struct {
	Node
	Advertisement egress.Advertisement `json:"advertisement"`
}

// PolicySpec limits one upstream request class on a physical egress group.
// Windows use a fixed UTC epoch; local pacing smooths uses within a window.
type PolicySpec struct {
	EgressGroup     string `json:"egress_group"`
	Class           string `json:"class"`
	WindowSeconds   int    `json:"window_seconds"`
	Requests        int    `json:"requests"`
	Burst           int    `json:"burst"`
	Concurrency     int    `json:"concurrency"`
	TimeoutSeconds  int    `json:"timeout_seconds"`
	MaxAttempts     int    `json:"max_attempts"`
	RetrySeconds    int    `json:"retry_seconds"`
	CooldownSeconds int    `json:"cooldown_seconds"`
	Account         string `json:"account,omitempty"`
	Enabled         bool   `json:"enabled"`
}

type Policy struct {
	PolicySpec
	Revision      int64      `json:"revision"`
	CooldownUntil *time.Time `json:"cooldown_until,omitempty"`
}

// AccountSpec applies only to a real shared account or upstream limit.
// A nonzero daily limit resets at UTC midnight. Rates use fixed UTC windows.
type AccountSpec struct {
	ID            string `json:"id"`
	WindowSeconds int    `json:"window_seconds"`
	Requests      int    `json:"requests"`
	DailyLimit    int    `json:"daily_limit"`
	Enabled       bool   `json:"enabled"`
}

type Account struct {
	AccountSpec
	Revision      int64      `json:"revision"`
	CooldownUntil *time.Time `json:"cooldown_until,omitempty"`
}

type Configuration struct {
	Workers  []Worker  `json:"workers"`
	Nodes    []Node    `json:"nodes"`
	Policies []Policy  `json:"policies"`
	Accounts []Account `json:"accounts"`
}

func label(input string) bool {
	if len(input) == 0 || len(input) > 80 {
		return false
	}
	for _, c := range input {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.') {
			return false
		}
	}
	return true
}

func regionCode(input string) bool {
	return len(input) <= 24 && label(input) && !strings.Contains(input, ".") && !strings.EqualFold(input, "INTL") && !strings.EqualFold(input, "AUTO")
}

func validClass(class string) bool {
	switch class {
	case "steam_storefront", "steam_web_api", "web_http", "dns_resolver", "rdap":
		return true
	default:
		return false
	}
}

func classify(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrConflict
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch pgErr.Code {
		case "23505":
			return ErrConflict
		case "23503", "23514":
			return ErrInvalid
		}
	}
	return err
}

func workerModel(row v2queries.HarvestV2NetworkWorker) Worker {
	return Worker{WorkerSpec: WorkerSpec{ID: row.ID, MaxSlots: int(row.MaxSlots), Enabled: row.Enabled},
		Revision: row.Revision, OnlineUntil: row.OnlineUntil}
}

func nodeModel(row v2queries.HarvestV2NetworkNode) Node {
	return Node{NodeSpec: NodeSpec{ID: row.ID, Worker: row.WorkerID, Profile: row.Profile, PathID: row.PathID,
		Region: row.Region, EgressSet: row.EgressSet, EgressGroup: row.EgressGroup, Enabled: row.Enabled}, Revision: row.Revision}
}

func policyModel(row v2queries.HarvestV2NetworkPolicy) Policy {
	policy := Policy{PolicySpec: PolicySpec{EgressGroup: row.EgressGroup, Class: row.Class,
		WindowSeconds: int(row.WindowSeconds), Requests: int(row.Requests), Burst: int(row.Burst), Concurrency: int(row.Concurrency),
		TimeoutSeconds: int(row.TimeoutSeconds), MaxAttempts: int(row.MaxAttempts), RetrySeconds: int(row.RetrySeconds),
		CooldownSeconds: int(row.CooldownSeconds), Enabled: row.Enabled}, Revision: row.Revision, CooldownUntil: row.CooldownUntil}
	if row.AccountID != nil {
		policy.Account = *row.AccountID
	}
	return policy
}

func accountModel(row v2queries.HarvestV2NetworkAccount) Account {
	return Account{AccountSpec: AccountSpec{ID: row.ID, WindowSeconds: int(row.WindowSeconds), Requests: int(row.Requests),
		DailyLimit: int(row.DailyLimit), Enabled: row.Enabled}, Revision: row.Revision, CooldownUntil: row.CooldownUntil}
}

func (s *Service) SaveWorker(ctx context.Context, spec WorkerSpec, expected int64) (Worker, error) {
	if !label(spec.ID) || spec.MaxSlots < 1 || spec.MaxSlots > maxSlots || expected < 0 {
		return Worker{}, ErrInvalid
	}
	if expected == 0 {
		row, err := s.q.CreateNetworkWorker(ctx, v2queries.CreateNetworkWorkerParams{ID: spec.ID, MaxSlots: int32(spec.MaxSlots), Enabled: spec.Enabled})
		return workerModel(row), classify(err)
	}
	row, err := s.q.UpdateNetworkWorker(ctx, v2queries.UpdateNetworkWorkerParams{ID: spec.ID, MaxSlots: int32(spec.MaxSlots), Enabled: spec.Enabled, Revision: expected})
	return workerModel(row), classify(err)
}

func (s *Service) SaveNode(ctx context.Context, spec NodeSpec, expected int64) (Node, error) {
	if !label(spec.Worker) || !label(spec.Profile) || !label(spec.PathID) || !label(spec.EgressGroup) || !regionCode(spec.Region) ||
		expected < 0 || expected > 0 && spec.ID == uuid.Nil() {
		return Node{}, ErrInvalid
	}
	region := strings.ToUpper(spec.Region)
	spec.EgressSet = strings.ToUpper(spec.EgressSet)
	if spec.EgressSet == "" && region == "CN" {
		spec.EgressSet = "CN"
	}
	if region == "INTL" || region == "AUTO" ||
		spec.EgressSet != "" && spec.EgressSet != "CN" && spec.EgressSet != "INTL" ||
		spec.EgressSet == "CN" && region != "CN" || spec.EgressSet == "INTL" && region == "CN" {
		return Node{}, ErrInvalid
	}
	if expected == 0 {
		if spec.ID == uuid.Nil() {
			spec.ID = uuid.NewV7()
		}
		row, err := s.q.CreateNetworkNode(ctx, v2queries.CreateNetworkNodeParams{ID: spec.ID, WorkerID: spec.Worker, Profile: spec.Profile,
			PathID: spec.PathID, Region: region, EgressSet: spec.EgressSet, EgressGroup: spec.EgressGroup, Enabled: spec.Enabled})
		return nodeModel(row), classify(err)
	}
	row, err := s.q.UpdateNetworkNode(ctx, v2queries.UpdateNetworkNodeParams{ID: spec.ID, WorkerID: spec.Worker, Profile: spec.Profile,
		PathID: spec.PathID, Region: region, EgressSet: spec.EgressSet, EgressGroup: spec.EgressGroup, Enabled: spec.Enabled, Revision: expected})
	return nodeModel(row), classify(err)
}

func (s *Service) SavePolicy(ctx context.Context, spec PolicySpec, expected int64) (Policy, error) {
	if !label(spec.EgressGroup) || !validClass(spec.Class) || !validRate(spec.WindowSeconds, spec.Requests) || spec.Requests == 0 ||
		spec.Burst < 1 || spec.Burst > spec.Requests || spec.Concurrency < 1 || spec.Concurrency > maxSlots ||
		spec.TimeoutSeconds < 1 || spec.TimeoutSeconds > 120 || spec.MaxAttempts < 1 || spec.MaxAttempts > 5 ||
		spec.RetrySeconds < 0 || spec.RetrySeconds > 300 || spec.CooldownSeconds < 1 || spec.CooldownSeconds > 86400 ||
		expected < 0 || spec.Account != "" && !label(spec.Account) {
		return Policy{}, ErrInvalid
	}
	var account *string
	if spec.Account != "" {
		account = &spec.Account
	}
	if expected == 0 {
		row, err := s.q.CreateNetworkPolicy(ctx, v2queries.CreateNetworkPolicyParams{EgressGroup: spec.EgressGroup, Class: spec.Class,
			WindowSeconds: int32(spec.WindowSeconds), Requests: int32(spec.Requests), Burst: int32(spec.Burst), Concurrency: int32(spec.Concurrency),
			TimeoutSeconds: int32(spec.TimeoutSeconds), MaxAttempts: int32(spec.MaxAttempts), RetrySeconds: int32(spec.RetrySeconds),
			CooldownSeconds: int32(spec.CooldownSeconds), AccountID: account, Enabled: spec.Enabled})
		return policyModel(row), classify(err)
	}
	row, err := s.q.UpdateNetworkPolicy(ctx, v2queries.UpdateNetworkPolicyParams{EgressGroup: spec.EgressGroup, Class: spec.Class,
		WindowSeconds: int32(spec.WindowSeconds), Requests: int32(spec.Requests), Burst: int32(spec.Burst), Concurrency: int32(spec.Concurrency),
		TimeoutSeconds: int32(spec.TimeoutSeconds), MaxAttempts: int32(spec.MaxAttempts), RetrySeconds: int32(spec.RetrySeconds),
		CooldownSeconds: int32(spec.CooldownSeconds), AccountID: account, Enabled: spec.Enabled, Revision: expected})
	return policyModel(row), classify(err)
}

func validRate(seconds, requests int) bool {
	return seconds == 0 && requests == 0 || seconds >= 1 && seconds <= 86400 && requests > 0 && requests <= maxQuota
}

func (s *Service) SaveAccount(ctx context.Context, spec AccountSpec, expected int64) (Account, error) {
	if !label(spec.ID) || !validRate(spec.WindowSeconds, spec.Requests) || spec.DailyLimit < 0 || spec.DailyLimit > maxQuota ||
		spec.Requests == 0 && spec.DailyLimit == 0 || expected < 0 {
		return Account{}, ErrInvalid
	}
	if expected == 0 {
		row, err := s.q.CreateNetworkAccount(ctx, v2queries.CreateNetworkAccountParams{ID: spec.ID, WindowSeconds: int32(spec.WindowSeconds),
			Requests: int32(spec.Requests), DailyLimit: int32(spec.DailyLimit), Enabled: spec.Enabled})
		return accountModel(row), classify(err)
	}
	row, err := s.q.UpdateNetworkAccount(ctx, v2queries.UpdateNetworkAccountParams{ID: spec.ID, WindowSeconds: int32(spec.WindowSeconds),
		Requests: int32(spec.Requests), DailyLimit: int32(spec.DailyLimit), Enabled: spec.Enabled, Revision: expected})
	return accountModel(row), classify(err)
}

func (s *Service) Configuration(ctx context.Context) (Configuration, error) {
	cfg := Configuration{Workers: []Worker{}, Nodes: []Node{}, Policies: []Policy{}, Accounts: []Account{}}
	err := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		workers, err := q.ListNetworkWorkers(ctx)
		if err != nil {
			return err
		}
		for _, worker := range workers {
			cfg.Workers = append(cfg.Workers, workerModel(worker))
		}
		nodes, err := q.ListNetworkNodes(ctx)
		if err != nil {
			return err
		}
		for _, node := range nodes {
			cfg.Nodes = append(cfg.Nodes, nodeModel(node))
		}
		policies, err := q.ListNetworkPolicies(ctx)
		if err != nil {
			return err
		}
		for _, policy := range policies {
			cfg.Policies = append(cfg.Policies, policyModel(policy))
		}
		accounts, err := q.ListNetworkAccounts(ctx)
		if err != nil {
			return err
		}
		for _, account := range accounts {
			cfg.Accounts = append(cfg.Accounts, accountModel(account))
		}
		return nil
	})
	return cfg, err
}
