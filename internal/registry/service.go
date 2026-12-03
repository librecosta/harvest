// Package registry owns product-source registration and complete Provider inventories.
package registry

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	q "github.com/librecosta/harvest/internal/database/queries"
	"github.com/librecosta/harvest/internal/provider"
)

var (
	ErrInvalid  = errors.New("invalid product source")
	ErrConflict = errors.New("product source conflict")
	ErrNotFound = errors.New("product source not found")
)

type Registration struct {
	ProductKey    string `json:"product_key"`
	Region        string `json:"region"`
	Provider      string `json:"provider"`
	Endpoint      string `json:"endpoint"`
	CredentialRef string `json:"credential_ref"`
	Enabled       bool   `json:"enabled"`
}

// Update replaces mutable configuration at an expected revision. Identity is immutable.
type Update struct {
	Endpoint      string `json:"endpoint"`
	CredentialRef string `json:"credential_ref"`
	Enabled       bool   `json:"enabled"`
}

type Source struct {
	ID uuid.UUID `json:"id"`
	Registration
	RevokedAt      *time.Time `json:"revoked_at,omitempty"`
	Revision       int64      `json:"revision"`
	MemberVersion  int64      `json:"member_version"`
	MemberCount    int32      `json:"member_count"`
	LastSuccessAt  *time.Time `json:"last_success_at,omitempty"`
	LastSyncAt     *time.Time `json:"last_sync_at,omitempty"`
	LastSyncResult string     `json:"last_sync_result"`
}

type Service struct {
	pool        *pgxpool.Pool
	db          *q.Queries
	credentials func(reference, endpoint string) (string, bool)
	client      snapshotClient
	mu          sync.Mutex
	flights     map[string]*providerSync
}

type providerSync struct {
	done    chan struct{}
	cancel  context.CancelFunc
	waiters int
	err     error
}

// New accepts a local credential resolver. Only references are persisted or returned by management methods.
func New(pool *pgxpool.Pool, credentials func(reference, endpoint string) (string, bool)) *Service {
	return &Service{pool: pool, db: q.New(pool), credentials: credentials, client: newSnapshotClient(), flights: make(map[string]*providerSync)}
}

func supportedProvider(name string) bool { return name == "steam" || name == "web" }

func sourceView(r q.HarvestV2ProductSource) Source {
	return Source{
		ID: r.ID,
		Registration: Registration{
			ProductKey: r.ProductKey, Region: r.Region, Provider: r.Provider,
			Endpoint: r.Endpoint, CredentialRef: r.CredentialRef, Enabled: r.Enabled,
		},
		RevokedAt: r.RevokedAt, Revision: r.Revision, MemberVersion: r.MemberVersion, MemberCount: r.MemberCount,
		LastSuccessAt: r.LastSuccessAt, LastSyncAt: r.LastSyncAt, LastSyncResult: r.LastSyncResult,
	}
}

// Register creates a new source for a product, region, and Provider. A revoked identity can be re-registered with a new ID.
func (s *Service) Register(ctx context.Context, in Registration) (Source, error) {
	if !provider.Identifier(in.ProductKey) || (in.Region != "cn" && in.Region != "intl") || !supportedProvider(in.Provider) ||
		!provider.Identifier(in.CredentialRef) || !validEndpoint(in.Endpoint) {
		return Source{}, ErrInvalid
	}
	r, err := s.db.InsertProductSource(ctx, q.InsertProductSourceParams{
		ID: uuid.NewV7(), ProductKey: in.ProductKey, Region: in.Region, Provider: in.Provider,
		Endpoint: in.Endpoint, CredentialRef: in.CredentialRef, Enabled: in.Enabled,
	})
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "product_sources_current_identity_idx" {
		return Source{}, ErrConflict
	}
	return sourceView(r), err
}

// List returns registration configuration and the last sync outcome, including paused and revoked sources.
func (s *Service) List(ctx context.Context) ([]Source, error) {
	rows, err := s.db.ListProductSources(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Source, len(rows))
	for i, row := range rows {
		out[i] = sourceView(row)
	}
	return out, nil
}

func (s *Service) Update(ctx context.Context, id uuid.UUID, revision int64, in Update) (Source, error) {
	if id == uuid.Nil() || revision < 1 || !provider.Identifier(in.CredentialRef) || !validEndpoint(in.Endpoint) {
		return Source{}, ErrInvalid
	}
	r, err := s.db.UpdateProductSource(ctx, q.UpdateProductSourceParams{
		ID: id, Revision: revision, Endpoint: in.Endpoint, CredentialRef: in.CredentialRef, Enabled: in.Enabled,
	})
	return s.mutationResult(ctx, id, r, err)
}

// Revoke permanently disables the registration. Shared current results and retained membership history remain intact.
func (s *Service) Revoke(ctx context.Context, id uuid.UUID, revision int64) (Source, error) {
	if id == uuid.Nil() || revision < 1 {
		return Source{}, ErrInvalid
	}
	r, err := s.db.RevokeProductSource(ctx, q.RevokeProductSourceParams{ID: id, Revision: revision})
	return s.mutationResult(ctx, id, r, err)
}

func (s *Service) mutationResult(ctx context.Context, id uuid.UUID, r q.HarvestV2ProductSource, err error) (Source, error) {
	if !errors.Is(err, pgx.ErrNoRows) {
		return sourceView(r), err
	}
	if _, err := s.db.GetProductSource(ctx, id); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Source{}, ErrNotFound
		}
		return Source{}, err
	}
	return Source{}, ErrConflict
}

// SyncProvider shares one in-process sync among concurrently preparing plans.
// A product response failure is recorded against that source and keeps its last good members.
// A database or context failure is returned to the preparing caller.
func (s *Service) SyncProvider(ctx context.Context, name string) error {
	if !supportedProvider(name) {
		return ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	flight := s.flights[name]
	if flight == nil {
		work, cancel := context.WithCancel(context.WithoutCancel(ctx))
		flight = &providerSync{done: make(chan struct{}), cancel: cancel}
		s.flights[name] = flight
		go s.runSync(work, name, flight)
	}
	flight.waiters++
	s.mu.Unlock()

	select {
	case <-flight.done:
		return flight.err
	case <-ctx.Done():
		s.mu.Lock()
		flight.waiters--
		if flight.waiters == 0 && s.flights[name] == flight {
			delete(s.flights, name)
			flight.cancel()
		}
		s.mu.Unlock()
		return ctx.Err()
	}
}

func (s *Service) runSync(ctx context.Context, name string, flight *providerSync) {
	defer flight.cancel()
	flight.err = s.sync(ctx, name)
	s.mu.Lock()
	if s.flights[name] == flight {
		delete(s.flights, name)
	}
	close(flight.done)
	s.mu.Unlock()
}

func (s *Service) sync(ctx context.Context, name string) error {
	rows, err := s.db.ListActiveProductSources(ctx, name)
	if err != nil {
		return err
	}
	for _, source := range rows {
		if _, err := s.syncRegistration(ctx, source); err != nil && !errors.Is(err, errSyncSuperseded) {
			return fmt.Errorf("record product source %s sync: %w", source.ID, err)
		}
	}
	return nil
}

var (
	ErrSourceSync     = errors.New("product inventory sync failed")
	errSyncSuperseded = errors.New("product inventory sync superseded")
)

func (s *Service) SyncSource(ctx context.Context, id uuid.UUID) error {
	for range 3 {
		source, err := s.db.GetProductSource(ctx, id)
		if err != nil {
			return err
		}
		if !source.Enabled || source.RevokedAt != nil {
			return ErrNotFound
		}
		outcome, err := s.syncRegistration(ctx, source)
		if errors.Is(err, errSyncSuperseded) {
			continue
		}
		if err != nil {
			return err
		}
		if outcome != syncOK {
			return fmt.Errorf("%w: %s", ErrSourceSync, outcome)
		}
		return nil
	}
	return ErrSourceSync
}

func (s *Service) syncRegistration(ctx context.Context, source q.HarvestV2ProductSource) (string, error) {
	keys, outcome := s.fetch(ctx, source)
	if err := ctx.Err(); err != nil {
		return outcome, err
	}
	if outcome == syncOK {
		return outcome, s.replaceMembers(ctx, source, keys)
	}
	return outcome, s.db.RecordProductSourceSyncFailure(ctx, q.RecordProductSourceSyncFailureParams{
		ID: source.ID, Revision: source.Revision, SyncVersion: source.SyncVersion, Result: outcome,
	})
}

func (s *Service) fetch(ctx context.Context, source q.HarvestV2ProductSource) ([]string, string) {
	if s.credentials == nil {
		return nil, syncCredentialUnavailable
	}
	credential, ok := s.credentials(source.CredentialRef, source.Endpoint)
	if !ok || !validCredential(credential) {
		return nil, syncCredentialUnavailable
	}
	return s.client.snapshot(ctx, source.Provider, source.Endpoint, credential)
}

func (s *Service) replaceMembers(ctx context.Context, source q.HarvestV2ProductSource, keys []string) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		db := s.db.WithTx(tx)
		current, err := db.LockProductSourceForSync(ctx, source.ID)
		if errors.Is(err, pgx.ErrNoRows) {
			return errSyncSuperseded
		}
		if err != nil {
			return err
		}
		if current.Revision != source.Revision || current.SyncVersion != source.SyncVersion {
			return errSyncSuperseded
		}
		if source.Provider == "web" {
			// RDAP fanout and its result positions must see a complete membership.
			if _, err := db.LockResultHead(ctx, source.Provider); err != nil {
				return err
			}
		}
		removed, err := db.RemoveMissingSourceMembers(ctx, q.RemoveMissingSourceMembersParams{SourceID: source.ID, Keys: keys})
		if err != nil {
			return err
		}
		dns, rdap := make([]string, len(keys)), make([]string, len(keys))
		if source.Provider == "web" {
			for i, key := range keys {
				dns[i], rdap[i] = provider.WebDomainKeys(key)
			}
		}
		added, err := db.AddSourceMembers(ctx, q.AddSourceMembersParams{SourceID: source.ID, Keys: keys, DnsKeys: dns, RdapKeys: rdap})
		if err != nil {
			return err
		}
		var versionDelta int64
		if removed != 0 || added != 0 {
			versionDelta = 1
		}
		return db.RecordProductSourceSyncSuccess(ctx, q.RecordProductSourceSyncSuccessParams{
			ID: source.ID, MemberVersionDelta: versionDelta, MemberCount: int32(len(keys)),
		})
	})
}
