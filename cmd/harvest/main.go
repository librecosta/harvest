package main

import (
	"log/slog"
	"os"

	"github.com/librecosta/harvest/internal/command"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	if err := command.Run(os.Args[1:], logger); err != nil {
		logger.Error("command failed", "reason", err.Error())
		os.Exit(1)
	}
}
