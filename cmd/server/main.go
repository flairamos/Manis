package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"manis/internal/logging"
	"manis/internal/protocol"
	"manis/internal/signaling"
)

func main() {
	var (
		addr     = flag.String("addr", ":8080", "HTTP/WebSocket listen address")
		data     = flag.String("data", "manis-server.json", "persistent ID store path (empty to disable)")
		secret   = flag.String("secret", "", "optional shared registration secret")
		tlsCert  = flag.String("tls-cert", "", "TLS certificate file (enables wss/https)")
		tlsKey   = flag.String("tls-key", "", "TLS private key file")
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

	srv, err := signaling.New(signaling.Options{
		RegisterSecret: *secret, DataPath: *data, Log: log,
	})
	if err != nil {
		log.Error("cannot start signaling server", "err", err)
		os.Exit(1)
	}
	httpSrv := &http.Server{
		Addr:              *addr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(sctx)
	}()

	log.Info("Manis signaling server starting", "version", protocol.Version, "addr", *addr, "tls", *tlsCert != "")
	if *tlsCert != "" && *tlsKey != "" {
		err = httpSrv.ListenAndServeTLS(*tlsCert, *tlsKey)
	} else {
		err = httpSrv.ListenAndServe()
	}
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Error("server stopped", "err", err)
		os.Exit(1)
	}
}
