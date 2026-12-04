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

func TestLocalQUICAndPunch(t *testing.T) {
	dir := t.TempDir()
	identity, err := security.LoadOrCreateIdentity(dir)
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))

	agent, agentCands, err := NewSession("test-session", RoleAgent, []string{}, log)
	if err != nil {
		t.Fatal(err)
	}
	defer agent.Close()
	viewer, viewerCands, err := NewSession("test-session", RoleViewer, []string{}, log)
	if err != nil {
		t.Fatal(err)
	}
	defer viewer.Close()

	agentTLS := &tls.Config{
		Certificates: []tls.Certificate{identity.Certificate},
		MinVersion:   tls.VersionTLS13,
		NextProtos:   []string{protocol.ALPN},
	}
	viewerTLS := &tls.Config{
		InsecureSkipVerify:    true,
		MinVersion:            tls.VersionTLS13,
		NextProtos:            []string{protocol.ALPN},
		VerifyPeerCertificate: security.VerifyFingerprint(identity.Fingerprint),
	}
	if err := agent.Listen(agentTLS, &quic.Config{MaxIdleTimeout: 10 * time.Second}); err != nil {
		t.Fatal(err)
	}
	agent.StartPunch(viewerCands)
	viewer.StartPunch(agentCands)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	acceptCh := make(chan *quic.Conn, 1)
	errCh := make(chan error, 1)
	go func() {
		c, err := agent.Accept(ctx)
		if err != nil {
			errCh <- err
			return
		}
		acceptCh <- c
	}()

	conn, err := viewer.Dial(ctx, agentCands, viewerTLS, &quic.Config{MaxIdleTimeout: 10 * time.Second})
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.CloseWithError(0, "done")
	var serverConn *quic.Conn
	select {
	case serverConn = <-acceptCh:
	case err := <-errCh:
		t.Fatalf("accept: %v", err)
	case <-ctx.Done():
		t.Fatal("accept timeout")
	}
	go func() {
		st, err := serverConn.AcceptStream(ctx)
		if err != nil {
			return
		}
		defer st.Close()
		_, _ = io.Copy(st, st)
	}()

	stream, err := conn.OpenStreamSync(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stream.Write([]byte("hello")); err != nil {
		t.Fatal(err)
	}
	if err := stream.Close(); err != nil {
		t.Fatal(err)
	}
	_ = stream.SetReadDeadline(time.Now().Add(5 * time.Second))
	b, err := io.ReadAll(stream)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != "hello" {
		t.Fatalf("got %q", b)
	}
}
