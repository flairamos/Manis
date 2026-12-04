package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"runtime/debug"
	"strings"
	"syscall"

	"manis/internal/logging"
	"manis/internal/protocol"
	"manis/internal/viewer"
)

func main() {
	var (
		server   = flag.String("server", "ws://127.0.0.1:8080/ws", "default signaling server WebSocket URL")
		listen   = flag.String("listen", "127.0.0.1:8788", "local web UI address")
		noOpen   = flag.Bool("no-open", false, "do not open the browser automatically")
		stun     = flag.String("stun", "", "comma-separated STUN servers (default: built-in public list)")
		logLevel = flag.String("log-level", "info", "debug, info, warn or error")
		logFile  = flag.String("log-file", "", "log file path (empty: stderr only)")
		version  = flag.Bool("version", false, "print version and exit")
	)
	flag.Parse()
	if *version {
		fmt.Println(protocol.Version)
		return
	}
	log, closeLog, err := logging.New(*logLevel, *logFile)
	if err != nil {
		fmt.Fprintln(os.Stderr, "logging:", err)
		os.Exit(1)
	}
	defer closeLog()
	slog.SetDefault(log)

	v, err := viewer.New(viewer.Config{
		ServerURL: *server, Listen: *listen, STUN: splitList(*stun), NoOpen: *noOpen,
	}, log)
	if err != nil {
		log.Error("cannot start viewer", "err", err)
		os.Exit(1)
	}
	debug.FreeOSMemory()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := v.Run(ctx); err != nil && ctx.Err() == nil {
		log.Error("viewer stopped", "err", err)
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
