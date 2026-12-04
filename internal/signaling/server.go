// Package signaling implements the WebSocket rendezvous server.  It allocates
// stable 9-digit IDs, relays connection requests and exchanges UDP candidates.
// It never sees passwords or screen data.
package signaling

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"manis/internal/protocol"
)

// Options configures the signaling server.
type Options struct {
	RegisterSecret string
	DataPath       string
	Log            *slog.Logger
}

// Server is the signaling service.
type Server struct {
	secret string
	log    *slog.Logger

	mu       sync.Mutex
	agents   map[string]*wsClient
	devices  map[string]string
	clients  map[*wsClient]bool
	sessions map[string]*session
	store    string
	rate     map[string]*rateEntry
}

type session struct {
	id               string
	agent            *wsClient
	viewer           *wsClient
	agentName        string
	viewerName       string
	agentFingerprint string
	agentCandidates  []protocol.Candidate
	viewerCandidates []protocol.Candidate
	accepted         bool
	created          time.Time
}

type rateEntry struct {
	window time.Time
	count  int
}

// Client is one WebSocket connection.
type wsClient struct {
	conn   *websocket.Conn
	send   chan []byte
	closed chan struct{}
	once   sync.Once
	srv    *Server

	id          string
	deviceID    string
	role        string // "agent" or "viewer"
	remote      string
	name        string
	fingerprint string
}

// New creates a signaling server and loads its ID store.
func New(opt Options) (*Server, error) {
	if opt.Log == nil {
		opt.Log = slog.Default()
	}
	s := &Server{
		secret:   opt.RegisterSecret,
		log:      opt.Log,
		agents:   make(map[string]*wsClient),
		devices:  make(map[string]string),
		clients:  make(map[*wsClient]bool),
		sessions: make(map[string]*session),
		store:    opt.DataPath,
		rate:     make(map[string]*rateEntry),
	}
	if err := s.load(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc(protocol.SignalPath, s.handleWS)
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		agents := len(s.agents)
		sessions := len(s.sessions)
		s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok": true, "agents": agents, "sessions": sessions, "version": protocol.Version,
		})
	})
	return mux
}

var upgrader = websocket.Upgrader{
	ReadBufferSize:  32 << 10,
	WriteBufferSize: 32 << 10,
	CheckOrigin:     func(r *http.Request) bool { return true },
}

func (s *Server) handleWS(w http.ResponseWriter, r *http.Request) {
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	c := &wsClient{
		conn:   conn,
		send:   make(chan []byte, 64),
		closed: make(chan struct{}),
		srv:    s,
		remote: remoteIP(r),
	}
	s.mu.Lock()
	s.clients[c] = true
	s.mu.Unlock()

	go c.writeLoop()
	c.readLoop()
}

func (c *wsClient) readLoop() {
	defer func() {
		c.srv.disconnect(c)
		c.close()
	}()
	c.conn.SetReadLimit(protocol.MaxJSONSize)
	_ = c.conn.SetReadDeadline(time.Now().Add(90 * time.Second))
	c.conn.SetPongHandler(func(string) error {
		return c.conn.SetReadDeadline(time.Now().Add(90 * time.Second))
	})
	for {
		_, data, err := c.conn.ReadMessage()
		if err != nil {
			return
		}
		var msg protocol.SignalMessage
		if err := json.Unmarshal(data, &msg); err != nil {
			c.sendError("bad_message", "invalid JSON")
			continue
		}
		if err := c.srv.handleMessage(c, &msg); err != nil {
			c.sendError("request_failed", err.Error())
		}
	}
}

func (c *wsClient) writeLoop() {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-c.closed:
			return
		case data, ok := <-c.send:
			if !ok {
				return
			}
			_ = c.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if err := c.conn.WriteMessage(websocket.TextMessage, data); err != nil {
				c.close()
				return
			}
		case <-ticker.C:
			_ = c.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if err := c.conn.WriteMessage(websocket.PingMessage, nil); err != nil {
				c.close()
				return
			}
		}
	}
}

func (c *wsClient) sendMessage(msg protocol.SignalMessage) {
	b, err := json.Marshal(msg)
	if err != nil {
		return
	}
	select {
	case <-c.closed:
	case c.send <- b:
	default:
		// A slow client must not stall the server.  It will reconnect.
		c.close()
	}
}

func (c *wsClient) sendError(code, message string) {
	c.sendMessage(protocol.SignalMessage{Type: protocol.MsgError, Code: code, Message: message})
}

func (c *wsClient) close() {
	c.once.Do(func() {
		close(c.closed)
		_ = c.conn.Close()
	})
}

func (s *Server) disconnect(c *wsClient) {
	s.mu.Lock()
	delete(s.clients, c)
	if c.role == "agent" && s.agents[c.id] == c {
		delete(s.agents, c.id)
	}
	var affected []*session
	for id, sess := range s.sessions {
		if sess.agent == c || sess.viewer == c {
			affected = append(affected, sess)
			delete(s.sessions, id)
		}
	}
	s.mu.Unlock()

	for _, sess := range affected {
		var peer *wsClient
		if sess.agent == c {
			peer = sess.viewer
		} else {
			peer = sess.agent
		}
		if peer != nil && peer != c {
			peer.sendMessage(protocol.SignalMessage{
				Type: protocol.MsgSessionEnd, SessionID: sess.id, Reason: "peer disconnected",
			})
		}
	}
	s.log.Info("signaling client disconnected", "role", c.role, "id", c.id, "remote", c.remote)
}

func (s *Server) handleMessage(c *wsClient, msg *protocol.SignalMessage) error {
	switch msg.Type {
	case protocol.MsgRegisterAgent:
		return s.registerAgent(c, msg)
	case protocol.MsgConnect:
		return s.connect(c, msg)
	case protocol.MsgDecision:
		return s.decision(c, msg)
	case protocol.MsgCandidates:
		return s.candidates(c, msg)
	case protocol.MsgSessionEnd:
		return s.endSession(c, msg)
	default:
		return fmt.Errorf("unknown message type %q", msg.Type)
	}
}

func (s *Server) registerAgent(c *wsClient, msg *protocol.SignalMessage) error {
	if s.secret != "" && msg.RegisterSecret != s.secret {
		return errors.New("invalid registration secret")
	}
	if msg.DeviceID == "" || msg.CertFingerprint == "" {
		return errors.New("device_id and cert_fingerprint are required")
	}
	s.mu.Lock()
	id, ok := s.devices[msg.DeviceID]
	if !ok {
		var err error
		for i := 0; i < 100; i++ {
			id, err = newNumericID()
			if err != nil {
				s.mu.Unlock()
				return err
			}
			if !s.idInUseLocked(id) {
				break
			}
			id = ""
		}
		if id == "" {
			s.mu.Unlock()
			return errors.New("could not allocate an ID")
		}
		s.devices[msg.DeviceID] = id
		if err := s.saveLocked(); err != nil {
			s.mu.Unlock()
			return err
		}
	}
	old := s.agents[id]
	s.agents[id] = c
	c.id = id
	c.deviceID = msg.DeviceID
	c.role = "agent"
	c.name = msg.Name
	c.fingerprint = msg.CertFingerprint
	s.mu.Unlock()
	if old != nil && old != c {
		old.sendMessage(protocol.SignalMessage{Type: protocol.MsgSessionEnd, Reason: "agent reconnected"})
		old.close()
	}
	c.sendMessage(protocol.SignalMessage{Type: protocol.MsgRegistered, ID: id})
	s.log.Info("agent registered", "id", id, "name", msg.Name, "remote", c.remote)
	return nil
}

func (s *Server) connect(c *wsClient, msg *protocol.SignalMessage) error {
	if c.role == "agent" {
		return errors.New("agents cannot initiate connections")
	}
	if msg.TargetID == "" {
		return errors.New("target_id is required")
	}
	if !s.allowConnect(c.remote) {
		return errors.New("too many connection attempts; try again later")
	}
	s.mu.Lock()
	agent := s.agents[msg.TargetID]
	if agent == nil {
		s.mu.Unlock()
		return errors.New("device is offline or the ID does not exist")
	}
	for _, sess := range s.sessions {
		if sess.viewer == c || sess.agent == agent {
			s.mu.Unlock()
			return errors.New("device or viewer is already in a session")
		}
	}
	sid, err := newSessionID()
	if err != nil {
		s.mu.Unlock()
		return err
	}
	sess := &session{
		id: sid, agent: agent, viewer: c,
		agentName: agent.name, viewerName: msg.ViewerName,
		agentFingerprint: agent.fingerprint, created: time.Now(),
	}
	s.sessions[sid] = sess
	c.role = "viewer"
	c.name = msg.ViewerName
	s.mu.Unlock()

	c.sendMessage(protocol.SignalMessage{Type: protocol.MsgConnectPending, SessionID: sid})
	agent.sendMessage(protocol.SignalMessage{
		Type: protocol.MsgConnectReq, SessionID: sid,
		ViewerName: msg.ViewerName, AgentName: agent.name,
	})
	s.log.Info("connection requested", "session", sid, "agent", msg.TargetID, "viewer", c.remote)
	return nil
}

func (s *Server) decision(c *wsClient, msg *protocol.SignalMessage) error {
	s.mu.Lock()
	sess := s.sessions[msg.SessionID]
	if sess == nil || sess.agent != c {
		s.mu.Unlock()
		return errors.New("unknown session")
	}
	if !msg.Accepted {
		delete(s.sessions, sess.id)
		s.mu.Unlock()
		sess.viewer.sendMessage(protocol.SignalMessage{
			Type: protocol.MsgConnectResult, SessionID: sess.id, Accepted: false,
			Reason: msg.Reason, AgentName: sess.agentName,
		})
		return nil
	}
	sess.accepted = true
	if msg.AgentName != "" {
		sess.agentName = msg.AgentName
	}
	if msg.AgentFingerprint != "" {
		sess.agentFingerprint = msg.AgentFingerprint
	}
	s.mu.Unlock()
	sess.viewer.sendMessage(protocol.SignalMessage{
		Type: protocol.MsgConnectResult, SessionID: sess.id, Accepted: true,
		AgentName: sess.agentName, AgentFingerprint: sess.agentFingerprint,
	})
	return nil
}

func (s *Server) candidates(c *wsClient, msg *protocol.SignalMessage) error {
	if len(msg.Candidates) > 256 {
		return errors.New("too many candidates")
	}
	s.mu.Lock()
	sess := s.sessions[msg.SessionID]
	if sess == nil {
		s.mu.Unlock()
		return errors.New("unknown session")
	}
	var peer *wsClient
	from := ""
	if sess.agent == c {
		from = "agent"
		sess.agentCandidates = append([]protocol.Candidate(nil), msg.Candidates...)
		peer = sess.viewer
	} else if sess.viewer == c {
		from = "viewer"
		sess.viewerCandidates = append([]protocol.Candidate(nil), msg.Candidates...)
		peer = sess.agent
	} else {
		s.mu.Unlock()
		return errors.New("not a member of this session")
	}
	// Send the other side's already-known candidates back to the sender, and
	// the sender's fresh candidates to the peer.
	var forPeer, forSender []protocol.Candidate
	if from == "agent" {
		forPeer = sess.agentCandidates
		forSender = sess.viewerCandidates
	} else {
		forPeer = sess.viewerCandidates
		forSender = sess.agentCandidates
	}
	s.mu.Unlock()

	if len(forSender) > 0 {
		c.sendMessage(protocol.SignalMessage{
			Type: protocol.MsgCandidates, SessionID: sess.id, From: otherRole(from), Candidates: forSender,
		})
	}
	if len(forPeer) > 0 && peer != nil {
		peer.sendMessage(protocol.SignalMessage{
			Type: protocol.MsgCandidates, SessionID: sess.id, From: from, Candidates: forPeer,
		})
	}
	return nil
}

func (s *Server) endSession(c *wsClient, msg *protocol.SignalMessage) error {
	s.mu.Lock()
	sess := s.sessions[msg.SessionID]
	if sess == nil {
		s.mu.Unlock()
		return nil
	}
	if sess.agent != c && sess.viewer != c {
		s.mu.Unlock()
		return errors.New("not a member of this session")
	}
	delete(s.sessions, sess.id)
	s.mu.Unlock()
	peer := sess.agent
	if c == sess.agent {
		peer = sess.viewer
	}
	if peer != nil && peer != c {
		peer.sendMessage(protocol.SignalMessage{
			Type: protocol.MsgSessionEnd, SessionID: sess.id, Reason: msg.Reason,
		})
	}
	return nil
}

func (s *Server) allowConnect(remote string) bool {
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.rate[remote]
	if e == nil || now.Sub(e.window) > time.Minute {
		s.rate[remote] = &rateEntry{window: now, count: 1}
		return true
	}
	e.count++
	return e.count <= 20
}

func (s *Server) idInUseLocked(id string) bool {
	if _, ok := s.agents[id]; ok {
		return true
	}
	for _, v := range s.devices {
		if v == id {
			return true
		}
	}
	return false
}

func (s *Server) load() error {
	if s.store == "" {
		return nil
	}
	b, err := os.ReadFile(s.store)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var data struct {
		Devices map[string]string `json:"devices"`
	}
	if err := json.Unmarshal(b, &data); err != nil {
		return fmt.Errorf("parse ID store: %w", err)
	}
	if data.Devices != nil {
		s.devices = data.Devices
	}
	return nil
}

func (s *Server) saveLocked() error {
	if s.store == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(s.store), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(map[string]any{"devices": s.devices}, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.store + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.store)
}

func newNumericID() (string, error) {
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	n := (uint32(b[0])<<16 | uint32(b[1])<<8 | uint32(b[2])) % 900_000_000
	return fmt.Sprintf("%09d", n+100_000_000), nil
}

func newSessionID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func remoteIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func otherRole(role string) string {
	if role == "agent" {
		return "viewer"
	}
	return "agent"
}
