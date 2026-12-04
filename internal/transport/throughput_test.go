package transport

import (
	"context"
	"crypto/tls"
	"io"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/quic-go/quic-go"
	"manis/internal/protocol"
	"manis/internal/security"
)

func TestLocalThroughput(t *testing.T) {
	if testing.Short() {
		t.Skip("short")
	}
	dir := t.TempDir()
	identity, err := security.LoadOrCreateIdentity(dir)
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
	agent, ac, err := NewSession("throughput", RoleAgent, []string{}, log)
	if err != nil {
		t.Fatal(err)
	}
	defer agent.Close()
	viewer, vc, err := NewSession("throughput", RoleViewer, []string{}, log)
	if err != nil {
		t.Fatal(err)
	}
	defer viewer.Close()
	agentTLS := &tls.Config{Certificates: []tls.Certificate{identity.Certificate}, MinVersion: tls.VersionTLS13, NextProtos: []string{protocol.ALPN}}
	viewerTLS := &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS13, NextProtos: []string{protocol.ALPN}, VerifyPeerCertificate: security.VerifyFingerprint(identity.Fingerprint)}
	if err := agent.Listen(agentTLS, &quic.Config{MaxIdleTimeout: 30 * time.Second}); err != nil {
		t.Fatal(err)
	}
	agent.StartPunch(vc)
	viewer.StartPunch(ac)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	acceptCh := make(chan *quic.Conn, 1)
	go func() {
		c, err := agent.Accept(ctx)
		if err == nil {
			acceptCh <- c
		}
	}()
	conn, err := viewer.Dial(ctx, ac, viewerTLS, &quic.Config{MaxIdleTimeout: 30 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseWithError(0, "done")
	serverConn := <-acceptCh
	const size = 64 << 20
	go func() {
		st, err := serverConn.AcceptStream(ctx)
		if err != nil {
			return
		}
		defer st.Close()
		_, _ = io.CopyN(io.Discard, st, size)
	}()
	st, err := conn.OpenStreamSync(ctx)
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 128<<10)
	start := time.Now()
	for sent := 0; sent < size; sent += len(buf) {
		if _, err := st.Write(buf); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	elapsed := time.Since(start)
	t.Logf("64 MiB in %s (%.2f MiB/s)", elapsed, 64/elapsed.Seconds())
}
