package command

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/librecosta/harvest/internal/center"
	"github.com/librecosta/harvest/internal/config"
	"github.com/librecosta/harvest/internal/database"
	"github.com/librecosta/harvest/internal/localrun"
	"github.com/librecosta/harvest/internal/worker"
)

func Run(args []string, logger *slog.Logger) error {
	// pgx parses libpq environment settings before the explicit endpoint.
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(strings.ToUpper(key), "PG") {
			if err := os.Unsetenv(key); err != nil {
				return errors.New("cannot clear ambient PostgreSQL settings")
			}
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	root := rootCommand(logger)
	root.SetArgs(args)
	return root.ExecuteContext(ctx)
}

const (
	centerConfig    = "conf/center.yaml"
	workerConfig    = "conf/worker.yaml"
	migrationConfig = "conf/migrate.yaml"
)

func rootCommand(logger *slog.Logger) *cobra.Command {
	root := &cobra.Command{
		Use: "harvest", Short: "Harvest data acquisition engine",
		SilenceErrors: true, SilenceUsage: true,
		CompletionOptions: cobra.CompletionOptions{DisableDefaultCmd: true},
	}
	var path string
	root.PersistentFlags().StringVar(&path, "config", "", "YAML configuration path (defaults to conf/center.yaml, conf/worker.yaml or conf/migrate.yaml)")
	var local, workerProbe bool
	serve := &cobra.Command{
		Use: "serve", Short: "Run the Harvest Center", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := config.LoadV2Center(cmp.Or(path, centerConfig))
			if err != nil {
				return err
			}
			cfg.Runtime.Apply()
			ctx, cancel := context.WithCancel(cmd.Context())
			defer cancel()
			if local {
				cleanup, err := localrun.Start(cancel)
				if err != nil {
					return err
				}
				defer cleanup()
			}
			return center.Run(ctx, cfg, logger)
		},
	}
	serve.Flags().BoolVar(&local, "local", false, "enable this checkout's authenticated stop command")
	workerCommand := &cobra.Command{
		Use: "worker", Short: "Run a Harvest Worker", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := config.LoadV2Worker(cmp.Or(path, workerConfig))
			if err != nil {
				return err
			}
			cfg.Runtime.Apply()
			return worker.Run(cmd.Context(), cfg, logger)
		},
	}
	health := &cobra.Command{
		Use: "healthcheck", Short: "Check process readiness", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if workerProbe {
				cfg, err := config.LoadV2Worker(cmp.Or(path, workerConfig))
				if err != nil {
					return err
				}
				return worker.Probe(cmd.Context(), cfg)
			}
			cfg, err := config.LoadV2Center(cmp.Or(path, centerConfig))
			if err != nil {
				return err
			}
			return probeCenter(cmd.Context(), cfg.HTTP.ProbeAddress())
		},
	}
	health.Flags().BoolVar(&workerProbe, "worker", false, "probe a Worker listener")
	migrate := &cobra.Command{
		Use: "migrate [status|up]", Short: "Inspect or apply the embedded Goose migrations",
		Args: cobra.ExactArgs(1), ValidArgs: []string{"status", "up"},
		RunE: func(cmd *cobra.Command, args []string) error {
			if args[0] != "status" && args[0] != "up" {
				return errors.New("migrate requires status or up")
			}
			db, err := config.LoadMigration(cmp.Or(path, migrationConfig))
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), 2*time.Minute)
			defer cancel()
			return database.Migrate(ctx, db, args[0], cmd.OutOrStdout())
		},
	}
	stop := &cobra.Command{
		Use: "stop", Short: "Stop this checkout's foreground Center", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			stopped, err := localrun.Stop()
			if err != nil {
				return err
			}
			if stopped {
				_, err = fmt.Fprintln(cmd.OutOrStdout(), "Requested graceful shutdown.")
			} else {
				_, err = fmt.Fprintln(cmd.OutOrStdout(), "No local Harvest Center in this checkout.")
			}
			return err
		},
	}
	root.AddCommand(serve, workerCommand, health, migrate, stop)
	return root
}

func probeCenter(ctx context.Context, address string) error {
	client := &http.Client{Timeout: config.ProbeTimeout, Transport: &http.Transport{DisableKeepAlives: true}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+address+"/readyz", nil)
	if err != nil {
		return errors.New("invalid Center probe address")
	}
	resp, err := client.Do(req)
	if err != nil {
		return errors.New("Center is unavailable")
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		return errors.New("Center is not ready")
	}
	return nil
}
