package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strings"
	"syscall"

	"manis/internal/agent"
	"manis/internal/logging"
	"manis/internal/protocol"
)

func main() {
	var (
		server   = flag.String("server", "ws://127.0.0.1:8080/ws", "signaling server WebSocket URL")
		name     = flag.String("name", "", "display name (default: computer name)")
		dataDir  = flag.String("data-dir", agent.DefaultDataDir(), "state, key and log directory")
		fixed    = flag.String("fixed-password", "", "set a fixed unattended password and save its hash")
		auto     = flag.Bool("auto-accept", false, "skip the local consent dialog (unattended mode)")
		fps      = flag.Int("fps", 20, "maximum capture frame rate")
		quality  = flag.Int("quality", 65, "JPEG quality (1-100)")
		maxWidth = flag.Int("max-width", 1920, "downscale captured frames to this width")
		fileRoot = flag.String("file-root", "", "shared folder for file transfer (default: Downloads\\Manis)")
		uiAddr   = flag.String("ui", "127.0.0.1:8787", "local status/configuration UI address")
		noUI     = flag.Bool("no-ui", false, "disable the local UI")
		stun     = flag.String("stun", "", "comma-separated STUN servers (default: built-in public list)")
		secret   = flag.String("register-secret", "", "shared registration secret (must match server)")
		logLevel = flag.String("log-level", "info", "debug, info, warn or error")
		logFile  = flag.String("log-file", "", "log file path (default: <data-dir>\\agent.log)")
		version  = flag.Bool("version", false, "print version and exit")
	)
	flag.Parse()
	if *version {
		fmt.Println(protocol.Version)
		return
	}
	if *logFile == "" {
		*logFile = filepath.Join(*dataDir, "agent.log")
	}
	log, closeLog, err := logging.New(*logLevel, *logFile)
	if err != nil {
		fmt.Fprintln(os.Stderr, "logging:", err)
		os.Exit(1)
	}
	defer closeLog()
	slog.SetDefault(log)

	cfg := agent.Config{
		DataDir: *dataDir, ServerURL: *server, Name: *name, FixedPassword: *fixed,
		AutoAccept: *auto, FPS: *fps, JPEGQuality: *quality, MaxWidth: *maxWidth,
		FileRoot: *fileRoot, UIAddr: *uiAddr, NoUI: *noUI, STUN: splitList(*stun),
		RegisterSecret: *secret, LogLevel: *logLevel, LogFile: *logFile,
	}
	a, err := agent.New(cfg, log)
	if err != nil {
		log.Error("cannot start agent", "err", err)
		os.Exit(1)
	}
	// Return initialization allocations to the OS before going idle.
	debug.FreeOSMemory()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		a.Stop()
	}()
	log.Info("Manis agent starting", "version", protocol.Version, "server", *server)
	if err := a.Run(ctx); err != nil && ctx.Err() == nil {
		log.Error("agent stopped", "err", err)
		os.Exit(1)
	}
}

func splitList(s string) []string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	var out []string
	for _, p := range strings.Split(s, ",") {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}
