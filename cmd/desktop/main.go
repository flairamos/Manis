package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"manis/internal/desktop"
	"manis/internal/logging"
	"manis/internal/protocol"
)

func main() {
	var (
		logLevel = flag.String("log-level", "info", "debug, info, warn or error")
		version  = flag.Bool("version", false, "print version and exit")
	)
	flag.Parse()
	if *version {
		fmt.Println(protocol.Version)
		return
	}
	dir, err := os.UserConfigDir()
	if err != nil || dir == "" {
		dir = "."
	}
	logPath := filepath.Join(dir, "Manis", "desktop.log")
	log, closeLog, err := logging.NewFile(*logLevel, logPath)
	if err != nil {
		// A GUI build has no console; write the failure next to the log path.
		_ = os.WriteFile(filepath.Join(dir, "Manis", "desktop-error.txt"), []byte(err.Error()), 0o600)
		return
	}
	defer closeLog()
	slog.SetDefault(log)
	log.Info("Manis desktop starting", "version", protocol.Version)

	app, err := desktop.New(log)
	if err != nil {
		log.Error("cannot start desktop app", "err", err)
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := app.Run(ctx); err != nil {
		log.Error("desktop app stopped", "err", err)
	}
}
