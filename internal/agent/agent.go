// Package agent implements the controlled (agent) side of Manis.
package agent

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sync"
	"time"

	"github.com/quic-go/quic-go"
	"manis/internal/banner"
	"manis/internal/protocol"
	"manis/internal/security"
	"manis/internal/signaling"
)

// Agent is the controlled endpoint.
type Agent struct {
	cfg Config
	log *slog.Logger

	mu         sync.Mutex
	state      persistedState
	statePath  string
	identity   *security.Identity
	temp       string
	id         string
	online     bool
	connecting bool
	signaling  *signaling.Client
	session    *agentSession

	limiter *loginLimiter
	stop    chan struct{}
	once    sync.Once
}

// Run connects to the signaling server and serves until ctx is cancelled.
func (a *Agent) Run(ctx context.Context) error {
	if !a.cfg.NoUI {
		go func() {
			if err := a.serveUI(ctx); err != nil {
				a.log.Warn("agent UI stopped", "err", err)
			}
		}()
	}
	backoff := time.Second
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-a.stop:
			return nil
		default:
		}
		err := a.connectAndServe(ctx)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		a.mu.Lock()
		a.online = false
		a.mu.Unlock()
		if err != nil {
			a.log.Warn("signaling disconnected", "err", err, "retry_in", backoff)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-a.stop:
			return nil
		case <-time.After(backoff):
		}
		if backoff < 20*time.Second {
			backoff *= 2
		}
	}
}

// Stop shuts the agent down.
func (a *Agent) Stop() {
	a.once.Do(func() {
		close(a.stop)
		a.mu.Lock()
		cl := a.signaling
		s := a.session
		a.mu.Unlock()
		if cl != nil {
			cl.Close()
		}
		if s != nil {
			s.close("agent stopped")
		}
		banner.Close()
	})
}

func (a *Agent) connectAndServe(ctx context.Context) error {
	dialCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cl, err := signaling.Dial(dialCtx, a.cfg.ServerURL, a.log)
	if err != nil {
		return fmt.Errorf("connect signaling: %w", err)
	}
	cl.OnMessage = func(msg *protocol.SignalMessage) { a.handleSignal(ctx, cl, msg) }
	cl.OnClose = func() {
		a.mu.Lock()
		if a.signaling == cl {
			a.online = false
		}
		a.mu.Unlock()
	}
	a.mu.Lock()
	a.signaling = cl
	a.mu.Unlock()

	a.mu.Lock()
	deviceID, agentName := a.state.DeviceID, a.state.Name
	a.mu.Unlock()
	if err := cl.Send(protocol.SignalMessage{
		Type: protocol.MsgRegisterAgent, DeviceID: deviceID,
		Name: agentName, Version: protocol.Version,
		CertFingerprint: a.identity.Fingerprint,
		RegisterSecret:  a.cfg.RegisterSecret,
	}); err != nil {
		cl.Close()
		return err
	}
	cl.Run()
	return errors.New("signaling connection closed")
}

func (a *Agent) handleSignal(ctx context.Context, cl *signaling.Client, msg *protocol.SignalMessage) {
	switch msg.Type {
	case protocol.MsgRegistered:
		a.mu.Lock()
		a.id = msg.ID
		a.online = true
		a.mu.Unlock()
		a.log.Info("registered with signaling server", "id", msg.ID)
	case protocol.MsgConnectReq:
		go a.handleConnectRequest(ctx, cl, msg)
	case protocol.MsgCandidates:
		a.mu.Lock()
		s := a.session
		a.mu.Unlock()
		if s != nil && s.id == msg.SessionID {
			s.deliverCandidates(msg.Candidates)
		}
	case protocol.MsgSessionEnd:
		a.mu.Lock()
		s := a.session
		a.mu.Unlock()
		if s != nil && s.id == msg.SessionID {
			// The direct QUIC connection is the source of truth.  A signaling
			// blip must not tear down a working P2P session.
			if s.alive() {
				a.log.Warn("ignoring session_end: P2P connection is still alive",
					"session", s.id, "reason", msg.Reason)
				return
			}
			s.close("peer ended session")
		}
	case protocol.MsgError:
		a.log.Warn("signaling error", "code", msg.Code, "message", msg.Message)
	}
}

func (a *Agent) handleConnectRequest(ctx context.Context, cl *signaling.Client, msg *protocol.SignalMessage) {
	a.mu.Lock()
	busy := a.session != nil || a.connecting
	if !busy {
		a.connecting = true
	}
	a.mu.Unlock()
	if busy {
		_ = cl.Send(protocol.SignalMessage{
			Type: protocol.MsgDecision, SessionID: msg.SessionID,
			Accepted: false, Reason: "device is busy with another session",
		})
		return
	}
	// Tell the viewer to start gathering candidates immediately.  Both ends
	// then query STUN concurrently instead of serially.
	a.mu.Lock()
	agentName := a.state.Name
	a.mu.Unlock()
	if err := cl.Send(protocol.SignalMessage{
		Type: protocol.MsgDecision, SessionID: msg.SessionID, Accepted: true,
		AgentName: agentName, AgentFingerprint: a.identity.Fingerprint,
	}); err != nil {
		a.mu.Lock()
		a.connecting = false
		a.mu.Unlock()
		return
	}

	s, candidates, err := a.newSession(msg.SessionID, msg.ViewerName)
	if err != nil {
		a.log.Warn("cannot start session", "err", err)
		a.mu.Lock()
		a.connecting = false
		a.mu.Unlock()
		_ = cl.Send(protocol.SignalMessage{
			Type: protocol.MsgSessionEnd, SessionID: msg.SessionID,
			Reason: "could not prepare P2P transport",
		})
		return
	}

	a.mu.Lock()
	if a.session != nil {
		a.mu.Unlock()
		a.connecting = false
		s.close("busy")
		_ = cl.Send(protocol.SignalMessage{
			Type: protocol.MsgSessionEnd, SessionID: msg.SessionID,
			Reason: "device is busy with another session",
		})
		return
	}
	a.session = s
	a.connecting = false
	a.mu.Unlock()

	if err := cl.Send(protocol.SignalMessage{
		Type: protocol.MsgCandidates, SessionID: msg.SessionID, From: "agent", Candidates: candidates,
	}); err != nil {
		s.close("signaling send failed")
		a.clearSession(s, "signaling send failed")
		return
	}
	a.log.Info("session accepted", "session", msg.SessionID, "viewer", msg.ViewerName, "candidates", len(candidates))
	go s.run(ctx)
}

func (a *Agent) clearSession(s *agentSession, reason string) {
	a.mu.Lock()
	if a.session == s {
		a.session = nil
	}
	a.connecting = false
	cl := a.signaling
	a.mu.Unlock()
	if cl != nil {
		_ = cl.Send(protocol.SignalMessage{Type: protocol.MsgSessionEnd, SessionID: s.id, Reason: reason})
	}
	// Let the session goroutines and QUIC transport release their buffers,
	// then return the heap to the OS so an idle agent stays small.
	go func() {
		time.Sleep(2 * time.Second)
		debug.FreeOSMemory()
	}()
}

func (a *Agent) disconnectCurrent() {
	a.mu.Lock()
	s := a.session
	a.mu.Unlock()
	if s != nil {
		s.close("disconnected by local user")
	}
}

func (a *Agent) tlsConfig() *tls.Config {
	return &tls.Config{
		Certificates: []tls.Certificate{a.identity.Certificate},
		MinVersion:   tls.VersionTLS13,
		NextProtos:   []string{protocol.ALPN},
	}
}

func quicConfig() *quic.Config {
	return &quic.Config{
		MaxIdleTimeout:                 2 * time.Minute,
		KeepAlivePeriod:                15 * time.Second,
		HandshakeIdleTimeout:           12 * time.Second,
		InitialStreamReceiveWindow:     1 << 20,
		MaxStreamReceiveWindow:         8 << 20,
		InitialConnectionReceiveWindow: 2 << 20,
		MaxConnectionReceiveWindow:     32 << 20,
	}
}
