package signaling

import (
	"log/slog"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"manis/internal/protocol"
)

func TestSignalingRelay(t *testing.T) {
	srv, err := New(Options{DataPath: t.TempDir() + "/ids.json", Log: slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	url := "ws" + strings.TrimPrefix(ts.URL, "http") + protocol.SignalPath

	agent := dial(t, url)
	defer agent.Close()
	viewer := dial(t, url)
	defer viewer.Close()

	send(t, agent, protocol.SignalMessage{
		Type: protocol.MsgRegisterAgent, DeviceID: "dev-1", Name: "agent",
		CertFingerprint: "fingerprint", Version: "test",
	})
	reg := read(t, agent)
	if reg.Type != protocol.MsgRegistered || len(reg.ID) != 9 {
		t.Fatalf("unexpected registration: %+v", reg)
	}

	send(t, viewer, protocol.SignalMessage{Type: protocol.MsgConnect, TargetID: reg.ID, ViewerName: "viewer"})
	req := read(t, agent)
	if req.Type != protocol.MsgConnectReq || req.SessionID == "" {
		t.Fatalf("unexpected request: %+v", req)
	}
	pending := read(t, viewer)
	if pending.Type != protocol.MsgConnectPending {
		t.Fatalf("unexpected pending: %+v", pending)
	}
	sid := req.SessionID

	send(t, agent, protocol.SignalMessage{
		Type: protocol.MsgDecision, SessionID: sid, Accepted: true,
		AgentName: "agent", AgentFingerprint: "fingerprint",
	})
	res := read(t, viewer)
	if res.Type != protocol.MsgConnectResult || !res.Accepted || res.AgentFingerprint != "fingerprint" {
		t.Fatalf("unexpected result: %+v", res)
	}

	send(t, viewer, protocol.SignalMessage{
		Type: protocol.MsgCandidates, SessionID: sid, From: "viewer",
		Candidates: []protocol.Candidate{{Kind: "host", IP: "127.0.0.1", Port: 1111}},
	})
	got := read(t, agent)
	if got.Type != protocol.MsgCandidates || len(got.Candidates) != 1 || got.Candidates[0].Port != 1111 {
		t.Fatalf("unexpected viewer candidates: %+v", got)
	}
	send(t, agent, protocol.SignalMessage{
		Type: protocol.MsgCandidates, SessionID: sid, From: "agent",
		Candidates: []protocol.Candidate{{Kind: "srflx", IP: "203.0.113.1", Port: 2222}},
	})
	got = read(t, viewer)
	if got.Type != protocol.MsgCandidates || len(got.Candidates) != 1 || got.Candidates[0].Port != 2222 {
		t.Fatalf("unexpected agent candidates: %+v", got)
	}
}

func dial(t *testing.T, url string) *websocket.Conn {
	t.Helper()
	c, _, err := websocket.DefaultDialer.Dial(url, nil)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func send(t *testing.T, c *websocket.Conn, msg protocol.SignalMessage) {
	t.Helper()
	if err := c.WriteJSON(msg); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, c *websocket.Conn) protocol.SignalMessage {
	t.Helper()
	_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
	var msg protocol.SignalMessage
	if err := c.ReadJSON(&msg); err != nil {
		t.Fatal(err)
	}
	return msg
}
