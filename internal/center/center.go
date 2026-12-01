// Package center runs the Harvest V2 control plane.
package center

import (
	"bytes"
	"context"
	"crypto/sha256"
	json "encoding/json/v2"
	"errors"
	"log/slog"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/valyala/fasthttp"

	"github.com/librecosta/harvest/internal/collection"
	"github.com/librecosta/harvest/internal/config"
	"github.com/librecosta/harvest/internal/database"
	"github.com/librecosta/harvest/internal/network"
	"github.com/librecosta/harvest/internal/protocol"
	"github.com/librecosta/harvest/internal/registry"
	"github.com/librecosta/harvest/internal/results"
)

type api struct {
	pool       *pgxpool.Pool
	registry   *registry.Service
	collection *collection.Service
	results    *results.Service
	operators  map[[32]byte]string
	products   map[[32]byte]string
	workers    map[[32]byte]string
	network    *network.Service
	routeTurn  atomic.Uint64
}

func newAPI(pool *pgxpool.Pool, auth config.V2Auth) *api {
	sourceCredentials := make(map[string]config.V2Credential)
	for _, key := range auth.SourceKeys {
		sourceCredentials[key.Name] = key
	}
	sourceRegistry := registry.New(pool, func(reference, endpoint string) (string, bool) {
		key, exists := sourceCredentials[reference]
		if !exists {
			return "", false
		}
		origin, originErr := url.Parse(key.Origin)
		target, targetErr := url.Parse(endpoint)
		if originErr != nil || targetErr != nil || origin.Scheme != target.Scheme ||
			!strings.EqualFold(origin.Host, target.Host) {
			return "", false
		}
		return key.Token, true
	})
	return &api{
		pool: pool, registry: sourceRegistry, collection: collection.New(pool, sourceRegistry.SyncProvider),
		results: results.New(pool), operators: tokenNames(auth.Operators), products: tokenNames(auth.Products),
		workers: tokenNames(auth.Workers), network: network.New(pool),
	}
}

func tokenNames(credentials []config.V2Credential) map[[32]byte]string {
	names := make(map[[32]byte]string, len(credentials))
	for _, credential := range credentials {
		names[sha256.Sum256([]byte(credential.Token))] = credential.Name
	}
	return names
}

type principalKey struct{}

func authenticate(tokens map[[32]byte]string) fiber.Handler {
	return func(c fiber.Ctx) error {
		raw, valid := strings.CutPrefix(c.Get(fiber.HeaderAuthorization), "Bearer ")
		if !valid || len(raw) < 32 || len(raw) > 512 || strings.ContainsAny(raw, " \t\r\n") {
			return errorResponse(c, 401, "unauthorized")
		}
		name, ok := tokens[sha256.Sum256([]byte(raw))]
		if !ok {
			return errorResponse(c, 401, "unauthorized")
		}
		c.Locals(principalKey{}, name)
		return c.Next()
	}
}

func Run(ctx context.Context, cfg config.V2Center, logger *slog.Logger) error {
	pool, err := database.Open(ctx, cfg.Database)
	if err != nil {
		return err
	}
	defer pool.Close()
	probe, cancel := context.WithTimeout(ctx, 3*time.Second)
	err = database.CheckSchema(probe, pool)
	cancel()
	if err != nil {
		return err
	}
	a := newAPI(pool, cfg.Auth)
	var ready atomic.Bool
	var background sync.WaitGroup
	workCtx, stop := context.WithCancel(ctx)
	defer func() {
		stop()
		background.Wait()
	}()
	app := fiber.New(fiber.Config{
		StrictRouting: true, CaseSensitive: true,
		BodyLimit: 64 << 10, ReadTimeout: 5 * time.Second, WriteTimeout: 15 * time.Second, IdleTimeout: 15 * time.Second,
		JSONEncoder: func(value any) ([]byte, error) { return json.Marshal(value) },
		ErrorHandler: func(c fiber.Ctx, err error) error {
			var httpErr *fiber.Error
			if errors.As(err, &httpErr) {
				return errorResponse(c, httpErr.Code, "request_rejected")
			}
			return errorResponse(c, 500, "internal_error")
		},
	})
	app.Server().HeaderReceived = func(h *fasthttp.RequestHeader) fasthttp.RequestConfig {
		if h.IsPost() && bytes.Equal(h.RequestURI(), []byte(protocol.ResultsPath)) {
			return fasthttp.RequestConfig{MaxRequestBodySize: protocol.MaxResultBody}
		}
		return fasthttp.RequestConfig{}
	}
	app.Use(func(c fiber.Ctx) error {
		request, cancel := context.WithTimeout(workCtx, 12*time.Second)
		defer cancel()
		c.SetContext(request)
		c.Set(fiber.HeaderCacheControl, "no-store")
		return c.Next()
	})
	a.register(app, func(ctx context.Context) bool {
		if !ready.Load() {
			return false
		}
		ctx, cancel := context.WithTimeout(ctx, config.ProbeTimeout)
		defer cancel()
		return database.CheckSchema(ctx, pool) == nil && ready.Load()
	})
	app.Hooks().OnListen(func(fiber.ListenData) error {
		ready.Store(true)
		background.Go(func() { a.schedule(workCtx, logger) })
		background.Go(func() { a.prune(workCtx, logger) })
		return nil
	})
	app.Hooks().OnPreShutdown(func() error {
		ready.Store(false)
		stop()
		return nil
	})
	err = app.Listen(cfg.HTTP.Listen, fiber.ListenConfig{
		GracefulContext: ctx, ShutdownTimeout: config.ShutdownTimeout, DisableStartupMessage: true,
	})
	if err != nil && ctx.Err() == nil {
		return errors.New("Harvest V2 HTTP listener failed")
	}
	return nil
}

func (a *api) schedule(ctx context.Context, logger *slog.Logger) {
	ticks := time.NewTicker(time.Second)
	defer ticks.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticks.C:
			cycle, cancel := context.WithTimeout(ctx, 30*time.Second)
			err := a.collection.Tick(cycle)
			cancel()
			if err != nil && ctx.Err() == nil {
				logger.Warn("Harvest V2 scheduling cycle failed")
			}
		}
	}
}
