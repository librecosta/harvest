package command

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/spf13/cobra"

	"github.com/librecosta/harvest/internal/center"
	"github.com/librecosta/harvest/internal/config"
	"github.com/librecosta/harvest/internal/database"
)

func v2Command(path *string, logger *slog.Logger) *cobra.Command {
	root := &cobra.Command{Use: "v2", Short: "Work with the Harvest V2 development runtime"}
	root.AddCommand(&cobra.Command{
		Use: "serve", Short: "Run the Harvest V2 Center", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := config.LoadV2Center(*path)
			if err != nil {
				return err
			}
			return center.Run(cmd.Context(), cfg, logger)
		},
	})
	root.AddCommand(&cobra.Command{
		Use: "migrate [status|up]", Short: "Inspect or apply Harvest V2 Goose migrations",
		Args: cobra.ExactArgs(1), ValidArgs: []string{"status", "up"},
		RunE: func(cmd *cobra.Command, args []string) error {
			if args[0] != "status" && args[0] != "up" {
				return errors.New("v2 migrate requires status or up")
			}
			cfg, err := config.LoadV2Center(*path)
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), 2*time.Minute)
			defer cancel()
			return database.MigrateV2(ctx, cfg.Database, args[0], cmd.OutOrStdout())
		},
	})
	return root
}
