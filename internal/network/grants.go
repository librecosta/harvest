package network

import (
	"context"
	json "encoding/json/v2"
	"errors"
	"math"
	"strings"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/librecosta/harvest/internal/collectors"
	"github.com/librecosta/harvest/internal/database/v2queries"
	"github.com/librecosta/harvest/internal/egress"
)

type ReserveInput struct {
	ID         uuid.UUID
	WorkID     uuid.UUID
	LeaseID    uuid.UUID
	Generation int64
	Worker     string
	Boot       uuid.UUID
	NodeID     uuid.UUID
	Class      string
	Requests   int
	Slots      int
	ExpiresAt  time.Time
}

type Grant struct {
	ID                uuid.UUID            `json:"id"`
	WorkID            uuid.UUID            `json:"work_id"`
	LeaseID           uuid.UUID            `json:"lease_id"`
	Generation        int64                `json:"generation"`
	Worker            string               `json:"worker"`
	Boot              uuid.UUID            `json:"boot"`
	NodeID            uuid.UUID            `json:"node_id"`
	Region            string               `json:"region"`
	EgressSet         string               `json:"egress_set,omitempty"`
	EgressGroup       string               `json:"egress_group"`
	Class             string               `json:"class"`
	Requests          int                  `json:"requests"`
	Slots             int                  `json:"slots"`
	Policy            Policy               `json:"policy"`
	Advertisement     egress.Advertisement `json:"advertisement"`
	ReservedAt        time.Time            `json:"reserved_at"`
	ExpiresAt         time.Time            `json:"expires_at"`
	RequestUntil      time.Time            `json:"request_until"`
	SettledAt         *time.Time           `json:"settled_at,omitempty"`
	Used              *int32               `json:"used,omitempty"`
	Unused            *int32               `json:"unused,omitempty"`
	RetryAfterSeconds *int32               `json:"retry_after_seconds,omitempty"`
	LatencyMillis     *int64               `json:"latency_millis,omitempty"`
}

func grantModel(row v2queries.HarvestV2NetworkGrant) (Grant, error) {
	grant := Grant{ID: row.ID, WorkID: row.WorkID, LeaseID: row.LeaseID, Generation: row.Generation,
		Worker: row.WorkerID, Boot: row.BootID, NodeID: row.NodeID, Region: row.Region, EgressSet: row.EgressSet, EgressGroup: row.EgressGroup,
		Class: row.Class, Requests: int(row.Requests), Slots: int(row.Slots), ReservedAt: row.ReservedAt, ExpiresAt: row.ExpiresAt,
		SettledAt: row.SettledAt, Used: row.Used, Unused: row.Unused, RetryAfterSeconds: row.RetryAfterSeconds, LatencyMillis: row.LatencyMillis}
	err := errors.Join(json.Unmarshal(row.Policy, &grant.Policy), json.Unmarshal(row.Advertisement, &grant.Advertisement))
	grant.RequestUntil = row.ExpiresAt
	if row.RequestUntil != nil {
		grant.RequestUntil = *row.RequestUntil
	}
	return grant, err
}

// Reserve books a small grant under the Work and policy locks in the caller's claim transaction.
func (s *Service) Reserve(ctx context.Context, tx pgx.Tx, input ReserveInput) (Grant, error) {
	if tx == nil || input.ID == uuid.Nil() || input.WorkID == uuid.Nil() || input.LeaseID == uuid.Nil() || input.Generation < 1 ||
		!label(input.Worker) || input.Boot == uuid.Nil() || input.NodeID == uuid.Nil() || !validClass(input.Class) ||
		input.Requests < 1 || input.Requests > maxRequests || input.Slots < 1 || input.Slots > maxSlots {
		return Grant{}, ErrInvalid
	}
	q := s.q.WithTx(tx)
	work, err := q.LockWorkReceiptFence(ctx, input.WorkID)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !grantMatchesWork(input, work) {
		return Grant{}, ErrConflict
	}
	if err != nil {
		return Grant{}, err
	}
	worker, err := q.LockNetworkWorker(ctx, input.Worker)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && (!worker.Enabled || worker.BootID == nil || *worker.BootID != input.Boot) {
		return Grant{}, ErrUnavailable
	}
	if err != nil {
		return Grant{}, err
	}
	node, err := q.LockNetworkNode(ctx, input.NodeID)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && (!node.Enabled || node.WorkerID != input.Worker) {
		return Grant{}, ErrUnavailable
	}
	if err != nil {
		return Grant{}, err
	}
	var scope struct {
		Region string `json:"egress_region"`
		Set    string `json:"egress_set"`
	}
	if err := json.Unmarshal(work.Scope, &scope); err != nil {
		return Grant{}, err
	}
	if work.Provider == "steam" {
		scope.Region, scope.Set = "", "INTL"
	}
	if scope.Region != "" && !strings.EqualFold(scope.Region, node.Region) || scope.Set != "" && scope.Set != node.EgressSet {
		return Grant{}, ErrUnavailable
	}
	group, err := q.LockNetworkGroup(ctx, node.EgressGroup)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && (group.WorkerID != input.Worker || group.BootID != input.Boot) {
		return Grant{}, ErrUnavailable
	}
	if err != nil {
		return Grant{}, err
	}
	policy, err := q.LockNetworkPolicy(ctx, v2queries.LockNetworkPolicyParams{EgressGroup: node.EgressGroup, Class: input.Class})
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !policy.Enabled {
		return Grant{}, ErrUnavailable
	}
	if err != nil {
		return Grant{}, err
	}
	var account v2queries.HarvestV2NetworkAccount
	if policy.AccountID != nil {
		account, err = q.LockNetworkAccount(ctx, *policy.AccountID)
		if errors.Is(err, pgx.ErrNoRows) || err == nil && !account.Enabled {
			return Grant{}, ErrUnavailable
		}
		if err != nil {
			return Grant{}, err
		}
	}
	now, err := q.CollectionClock(ctx)
	if err != nil {
		return Grant{}, err
	}
	var advertisements []egress.Advertisement
	if err := json.Unmarshal(worker.Advertisements, &advertisements); err != nil {
		return Grant{}, err
	}
	ad, ready := readyPath(advertisements, node, now)
	if !ready || !group.ExpiresAt.After(now) || !worker.OnlineUntil.After(now) {
		return Grant{}, ErrUnavailable
	}
	if cooling(policy.CooldownUntil, now) || cooling(account.CooldownUntil, now) {
		return Grant{}, ErrBudget
	}
	start, end := fixedWindow(now, policy.WindowSeconds)
	// Book starts against the current quota windows, while active slots and
	// observations stay fenced by the Work deadline and live heartbeats.
	expires := earlier(work.WindowEnd, *work.LeaseUntil, input.ExpiresAt)
	requestUntil := earlier(end, expires)
	if err := verifySlots(ctx, q, input, worker, node, ad, now); err != nil {
		return Grant{}, err
	}
	groupUsed, err := q.NetworkGroupUsage(ctx, v2queries.NetworkGroupUsageParams{EgressGroup: node.EgressGroup, Class: input.Class,
		AsOf: now, WindowStart: start})
	if err != nil {
		return Grant{}, err
	}
	if groupUsed.Booked+int64(input.Requests) > int64(policy.Requests) || groupUsed.Active+int64(input.Slots) > int64(policy.Concurrency) {
		return Grant{}, ErrBudget
	}
	if policy.AccountID != nil {
		requestUntil, err = accountLimit(ctx, q, account, now, requestUntil, input.Requests)
		if err != nil {
			return Grant{}, err
		}
	}
	if !requestUntil.After(now) || expires.Sub(now) < time.Second {
		return Grant{}, ErrUnavailable
	}
	if err := q.InitWorkAttemptLimit(ctx, v2queries.InitWorkAttemptLimitParams{ID: work.ID, AttemptLimit: &policy.MaxAttempts}); err != nil {
		return Grant{}, err
	}
	policyJSON, err := json.Marshal(policyModel(policy))
	if err != nil {
		return Grant{}, err
	}
	adJSON, err := json.Marshal(ad)
	if err != nil {
		return Grant{}, err
	}
	row, err := q.CreateNetworkGrant(ctx, v2queries.CreateNetworkGrantParams{ID: input.ID, WorkID: input.WorkID, LeaseID: input.LeaseID,
		Generation: input.Generation, WorkerID: input.Worker, BootID: input.Boot, NodeID: node.ID, Region: node.Region, EgressSet: node.EgressSet,
		EgressGroup: node.EgressGroup, Class: input.Class, AccountID: policy.AccountID, Requests: int32(input.Requests), Slots: int32(input.Slots),
		Policy: policyJSON, Advertisement: adJSON, ReservedAt: now, ExpiresAt: expires, RequestUntil: &requestUntil})
	if err != nil {
		return Grant{}, classify(err)
	}
	return grantModel(row)
}

func grantMatchesWork(input ReserveInput, work v2queries.LockWorkReceiptFenceRow) bool {
	return work.State == "leased" && work.LeaseValid && work.LeaseID != nil && *work.LeaseID == input.LeaseID &&
		work.LeaseOwner != nil && *work.LeaseOwner == input.Worker && work.LeaseGeneration == input.Generation &&
		collectors.Class(work.Kind) == input.Class
}

func verifySlots(ctx context.Context, q *v2queries.Queries, input ReserveInput, worker v2queries.HarvestV2NetworkWorker,
	node v2queries.HarvestV2NetworkNode, path egress.Advertisement, now time.Time) error {
	workerUsed, err := q.NetworkWorkerSlots(ctx, v2queries.NetworkWorkerSlotsParams{WorkerID: worker.ID, AsOf: now})
	if err != nil {
		return err
	}
	if workerUsed+int64(input.Slots) > int64(worker.MaxSlots) {
		return ErrBudget
	}
	nodeUsed, err := q.NetworkNodeSlots(ctx, v2queries.NetworkNodeSlotsParams{NodeID: node.ID, AsOf: now})
	if err != nil {
		return err
	}
	if int64(input.Slots) > advertisedSlots(path, nodeUsed) {
		return ErrBudget
	}
	return nil
}

func advertisedSlots(path egress.Advertisement, active int64) int64 {
	capacity := int64(path.Capacity)
	if path.State == "degraded" {
		capacity = 1
	}
	return max(0, capacity-max(active, int64(path.InFlight)))
}

func accountLimit(ctx context.Context, q *v2queries.Queries, account v2queries.HarvestV2NetworkAccount, now, expires time.Time, demand int) (time.Time, error) {
	for _, window := range []struct{ seconds, limit int32 }{{account.WindowSeconds, account.Requests}, {86400, account.DailyLimit}} {
		if window.limit == 0 {
			continue
		}
		start, end := fixedWindow(now, window.seconds)
		used, err := q.NetworkAccountUsage(ctx, v2queries.NetworkAccountUsageParams{AccountID: &account.ID, WindowStart: start})
		if err != nil {
			return time.Time{}, err
		}
		if used+int64(demand) > int64(window.limit) {
			return time.Time{}, ErrBudget
		}
		expires = earlier(expires, end)
	}
	return expires, nil
}

func earlier(first time.Time, other ...time.Time) time.Time {
	for _, candidate := range other {
		if !candidate.IsZero() && candidate.Before(first) {
			first = candidate
		}
	}
	return first
}

func fixedWindow(now time.Time, seconds int32) (time.Time, time.Time) {
	period := int64(seconds)
	start := time.Unix(now.Unix()/period*period, 0).UTC()
	return start, start.Add(time.Duration(period) * time.Second)
}

func cooling(until *time.Time, now time.Time) bool { return until != nil && until.After(now) }

// AuthorizeGrant returns the originally admitted exit and Work fence, including
// after expiry, so a durable result receipt can be replayed by the same process.
func (s *Service) AuthorizeGrant(ctx context.Context, tx pgx.Tx, worker string, boot, id uuid.UUID) (Grant, error) {
	if !label(worker) || boot == uuid.Nil() || id == uuid.Nil() {
		return Grant{}, ErrInvalid
	}
	q := s.q
	if tx != nil {
		q = q.WithTx(tx)
	}
	row, err := q.GetNetworkGrant(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && (row.WorkerID != worker || row.BootID != boot) {
		return Grant{}, ErrConflict
	}
	if err != nil {
		return Grant{}, err
	}
	return grantModel(row)
}

type SettleInput struct {
	ID                uuid.UUID `json:"id"`
	Worker            string    `json:"-"`
	Boot              uuid.UUID `json:"-"`
	Used              int       `json:"used"`
	Unused            int       `json:"unused,omitempty"`
	RetryAfterSeconds int       `json:"retry_after_seconds,omitempty"`
	LatencyMillis     int64     `json:"latency_millis,omitempty"`
	Diagnostics       []byte    `json:"-"`
}

// Settle permanently closes a grant. An explicit unused count is refundable
// only after the caller's worker has stopped consuming the grant locally.
func (s *Service) Settle(ctx context.Context, tx pgx.Tx, input SettleInput) (Grant, error) {
	if tx == nil || !label(input.Worker) || input.Boot == uuid.Nil() || input.ID == uuid.Nil() ||
		input.Used < 0 || input.Used > maxRequests || input.Unused < 0 || input.Unused > maxRequests ||
		input.RetryAfterSeconds < 0 || input.RetryAfterSeconds > math.MaxInt32 || input.RetryAfterSeconds > 0 && input.Used == 0 ||
		input.LatencyMillis < 0 || input.LatencyMillis > int64(input.Used)*120000 {
		return Grant{}, ErrInvalid
	}
	q := s.q.WithTx(tx)
	row, err := q.LockNetworkGrant(ctx, input.ID)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && (row.WorkerID != input.Worker || row.BootID != input.Boot) {
		return Grant{}, ErrConflict
	}
	if err != nil {
		return Grant{}, err
	}
	used, unused, retry := int32(input.Used), int32(input.Unused), int32(input.RetryAfterSeconds)
	if row.SettledAt != nil {
		if *row.Used != used || *row.Unused != unused || *row.RetryAfterSeconds != retry || *row.LatencyMillis != input.LatencyMillis {
			return Grant{}, ErrConflict
		}
		return grantModel(row)
	}
	if used+unused > row.Requests {
		return Grant{}, ErrInvalid
	}
	if retry > 0 {
		if err := applyCooldown(ctx, q, row, time.Duration(retry)*time.Second); err != nil {
			return Grant{}, err
		}
	}
	diagnostics := input.Diagnostics
	if len(diagnostics) == 0 {
		diagnostics = []byte("{}")
	}
	row, err = q.FinishNetworkGrant(ctx, v2queries.FinishNetworkGrantParams{ID: row.ID, Used: &used, Unused: &unused,
		RetryAfterSeconds: &retry, LatencyMillis: &input.LatencyMillis, Diagnostics: diagnostics})
	if err != nil {
		return Grant{}, err
	}
	return grantModel(row)
}

// RecentLatency returns zero when no measured requests are available.
func (s *Service) RecentLatency(ctx context.Context, group, class string, after time.Time) (time.Duration, error) {
	if !label(group) || !validClass(class) || after.IsZero() {
		return 0, ErrInvalid
	}
	millis, err := s.q.NetworkAverageLatency(ctx, v2queries.NetworkAverageLatencyParams{EgressGroup: group, Class: class, After: after})
	return time.Duration(millis) * time.Millisecond, err
}

func applyCooldown(ctx context.Context, q *v2queries.Queries, row v2queries.HarvestV2NetworkGrant, retry time.Duration) error {
	policy, err := q.LockNetworkPolicy(ctx, v2queries.LockNetworkPolicyParams{EgressGroup: row.EgressGroup, Class: row.Class})
	if err != nil {
		return err
	}
	now, err := q.CollectionClock(ctx)
	if err != nil {
		return err
	}
	until := now.Add(max(retry, time.Duration(policy.CooldownSeconds)*time.Second))
	if err := q.ApplyNetworkPolicyCooldown(ctx, v2queries.ApplyNetworkPolicyCooldownParams{EgressGroup: row.EgressGroup, Class: row.Class, Until: until}); err != nil {
		return err
	}
	if row.AccountID != nil {
		return q.ApplyNetworkAccountCooldown(ctx, v2queries.ApplyNetworkAccountCooldownParams{ID: *row.AccountID, Until: until})
	}
	return nil
}
