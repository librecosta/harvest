package network

import (
	"context"
	json "encoding/json/v2"
	"errors"
	"strings"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/librecosta/harvest/internal/database/v2queries"
	"github.com/librecosta/harvest/internal/egress"
)

const SessionTTL = time.Minute

type Heartbeat struct {
	Worker          Worker        `json:"worker"`
	Boot            uuid.UUID     `json:"boot"`
	AuthorizedUntil time.Time     `json:"authorized_until"`
	AvailableSlots  int           `json:"available_slots"`
	Nodes           []ReadyNode   `json:"nodes"`
	Policies        []Policy      `json:"policies"`
	Leases          []ActiveLease `json:"leases"`
}

type ActiveLease struct {
	ID         uuid.UUID `json:"id"`
	WorkID     uuid.UUID `json:"work_id"`
	LeaseID    uuid.UUID `json:"lease_id"`
	Generation int64     `json:"generation"`
}

func (s *Service) Heartbeat(ctx context.Context, worker string, boot uuid.UUID, paths []egress.Advertisement) (Heartbeat, error) {
	normalized, err := normalizeAdvertisements(paths)
	if err != nil {
		return Heartbeat{}, err
	}
	return s.workerView(ctx, worker, boot, &normalized)
}

// Current reads the worker's existing authority without extending its deadline.
func (s *Service) Current(ctx context.Context, worker string, boot uuid.UUID) (Heartbeat, error) {
	return s.workerView(ctx, worker, boot, nil)
}

func (s *Service) workerView(ctx context.Context, worker string, boot uuid.UUID, refresh *[]egress.Advertisement) (Heartbeat, error) {
	if !label(worker) || boot == uuid.Nil() {
		return Heartbeat{}, ErrInvalid
	}
	var heartbeat Heartbeat
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		row, err := q.LockNetworkWorker(ctx, worker)
		if errors.Is(err, pgx.ErrNoRows) || err == nil && !row.Enabled {
			return ErrUnavailable
		}
		if err != nil {
			return err
		}
		now, err := q.CollectionClock(ctx)
		if err != nil {
			return err
		}
		live := row.OnlineUntil != nil && row.OnlineUntil.After(now)
		if live && *row.BootID != boot {
			return ErrConflict
		}
		if refresh != nil {
			data, err := json.Marshal(*refresh)
			if err != nil {
				return err
			}
			expires := now.Add(SessionTTL)
			row, err = q.SaveNetworkHeartbeat(ctx, v2queries.SaveNetworkHeartbeatParams{ID: worker, BootID: &boot, OnlineUntil: &expires, Advertisements: data})
			if err != nil {
				return err
			}
		} else if !live {
			return ErrUnavailable
		}
		heartbeat, err = readWorkerView(ctx, q, row, now, refresh != nil)
		return err
	})
	return heartbeat, err
}

func readWorkerView(ctx context.Context, q *v2queries.Queries, row v2queries.HarvestV2NetworkWorker, now time.Time, refresh bool) (Heartbeat, error) {
	view := Heartbeat{Worker: workerModel(row), Boot: *row.BootID, AuthorizedUntil: *row.OnlineUntil,
		Nodes: []ReadyNode{}, Policies: []Policy{}, Leases: []ActiveLease{}}
	used, err := q.NetworkWorkerSlots(ctx, v2queries.NetworkWorkerSlotsParams{WorkerID: row.ID, AsOf: now})
	if err != nil {
		return Heartbeat{}, err
	}
	view.AvailableSlots = max(0, int(int64(row.MaxSlots)-used))
	var paths []egress.Advertisement
	if err := json.Unmarshal(row.Advertisements, &paths); err != nil {
		return Heartbeat{}, err
	}
	nodes, err := q.ListWorkerNetworkNodes(ctx, row.ID)
	if err != nil {
		return Heartbeat{}, err
	}
	groups := make([]string, 0, len(nodes))
	owned := make(map[string]bool)
	ready := make(map[uuid.UUID]struct{})
	for _, dbNode := range nodes {
		path, ok := readyPath(paths, dbNode, now)
		if !ok {
			continue
		}
		allowed, checked := owned[dbNode.EgressGroup]
		if !checked {
			allowed, err = ownGroup(ctx, q, row, dbNode.EgressGroup, now, refresh)
			if err != nil {
				return Heartbeat{}, err
			}
			owned[dbNode.EgressGroup] = allowed
			if allowed {
				groups = append(groups, dbNode.EgressGroup)
			}
		}
		if allowed {
			ready[dbNode.ID] = struct{}{}
			view.Nodes = append(view.Nodes, ReadyNode{Node: nodeModel(dbNode), Advertisement: path})
		}
	}
	policies, err := q.ListWorkerNetworkPolicies(ctx, groups)
	if err != nil {
		return Heartbeat{}, err
	}
	for _, policy := range policies {
		view.Policies = append(view.Policies, policyModel(policy))
	}
	grants, err := q.ListActiveWorkerNetworkGrants(ctx, v2queries.ListActiveWorkerNetworkGrantsParams{WorkerID: row.ID, BootID: *row.BootID})
	if err != nil {
		return Heartbeat{}, err
	}
	for _, grant := range grants {
		if _, ok := ready[grant.NodeID]; ok {
			view.Leases = append(view.Leases, ActiveLease{ID: grant.ID, WorkID: grant.WorkID, LeaseID: grant.LeaseID, Generation: grant.Generation})
		}
	}
	return view, nil
}

func ownGroup(ctx context.Context, q *v2queries.Queries, worker v2queries.HarvestV2NetworkWorker, group string, now time.Time, refresh bool) (bool, error) {
	var row v2queries.HarvestV2NetworkGroupLease
	var err error
	if refresh {
		row, err = q.AcquireNetworkGroup(ctx, v2queries.AcquireNetworkGroupParams{EgressGroup: group, WorkerID: worker.ID, BootID: *worker.BootID, ExpiresAt: *worker.OnlineUntil})
	} else {
		row, err = q.LockNetworkGroup(ctx, group)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return row.WorkerID == worker.ID && row.BootID == *worker.BootID && row.ExpiresAt.After(now), nil
}

func normalizeAdvertisements(advertisements []egress.Advertisement) ([]egress.Advertisement, error) {
	if len(advertisements) > 128 {
		return nil, ErrInvalid
	}
	normalized := make([]egress.Advertisement, 0, len(advertisements))
	seen := make(map[[2]string]struct{}, len(advertisements))
	for _, ad := range advertisements {
		if !label(ad.Profile) || !label(ad.ID) || !regionCode(ad.Region) || !egress.Mode(ad.Mode) ||
			ad.Kind != egress.Direct && !egress.ProxyKind(ad.Kind) || ad.Kind == egress.Direct && (ad.ID != egress.Direct || ad.Mode == egress.RequireProxy) ||
			ad.Capacity < 0 || ad.Capacity > maxSlots || ad.InFlight < 0 || ad.InFlight > ad.Capacity {
			return nil, ErrInvalid
		}
		switch ad.State {
		case "healthy", "degraded", "cooldown", "disabled":
		default:
			return nil, ErrInvalid
		}
		key := [2]string{ad.Profile, ad.ID}
		if _, exists := seen[key]; exists {
			return nil, ErrInvalid
		}
		seen[key] = struct{}{}
		ad.Region = strings.ToLower(ad.Region)
		normalized = append(normalized, ad)
	}
	return normalized, nil
}

func readyPath(paths []egress.Advertisement, node v2queries.HarvestV2NetworkNode, now time.Time) (egress.Advertisement, bool) {
	for _, ad := range paths {
		if ad.Profile == node.Profile && ad.ID == node.PathID && strings.EqualFold(ad.Region, node.Region) && ad.Capacity > 0 &&
			(ad.State == "healthy" || ad.State == "degraded") && !ad.CooldownUntil.After(now) {
			return ad, true
		}
	}
	return egress.Advertisement{}, false
}
