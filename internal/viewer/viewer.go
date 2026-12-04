// Package viewer implements the controlling side and its local web UI.
package viewer

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os/exec"
	"runtime"
	"sync"
	"time"

	"github.com/quic-go/quic-go"
	"manis/internal/protocol"
	"manis/internal/security"
	"manis/internal/signaling"
	"manis/internal/transport"
)

// Config is the viewer runtime configuration.
type Config struct {
	ServerURL string
	Listen    string
	STUN      []string
	NoOpen    bool
	NoUI      bool
}

// Viewer is the controlling application.
type Viewer struct {
	cfg Config
	log *slog.Logger

	mu            sync.Mutex
	browser       *browserConn
	session       *viewerSession
	sig           *signaling.Client
	connecting    bool
	connectCancel context.CancelFunc
}

// New creates a viewer.
func New(cfg Config, log *slog.Logger) (*Viewer, error) {
	if cfg.Listen == "" {
		cfg.Listen = "127.0.0.1:8788"
	}
	if cfg.ServerURL == "" {
		cfg.ServerURL = "ws://127.0.0.1:8080/ws"
	}
	if log == nil {
		log = slog.Default()
	}
	return &Viewer{cfg: cfg, log: log}, nil
}

// Run serves the local UI until ctx is cancelled.
func (v *Viewer) Run(ctx context.Context) error {
	if v.cfg.NoUI {
		<-ctx.Done()
		return nil
	}
	srv := &http.Server{
		Addr:              v.cfg.Listen,
		Handler:           v.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
	url := "http://" + v.cfg.Listen
	v.log.Info("viewer UI listening", "url", url)
	if !v.cfg.NoOpen {
		go openBrowser(url)
	}
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// Handler returns the viewer page and its API.  The desktop shell mounts it
// under a path prefix, so the page uses relative URLs.
func (v *Viewer) Handler() http.Handler { return v.routes() }

func (v *Viewer) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/ws", v.handleBrowserWS)
	mux.HandleFunc("/api/status", func(w http.ResponseWriter, r *http.Request) {
		v.mu.Lock()
		connected := v.session != nil
		v.mu.Unlock()
		writeJSON(w, map[string]any{"ok": true, "connected": connected, "version": protocol.Version})
	})
	mux.HandleFunc("/api/files/list", v.handleFileList)
	mux.HandleFunc("/api/files/upload", v.handleFileUpload)
	mux.HandleFunc("/api/files/download", v.handleFileDownload)
	mux.Handle("/", http.FileServer(http.FS(mustSub(viewerWeb, "web"))))
	return mux
}

func (v *Viewer) handleBrowserWS(w http.ResponseWriter, r *http.Request) {
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	bc := newBrowserConn(conn, v.log)
	v.mu.Lock()
	old := v.browser
	v.browser = bc
	s := v.session
	v.mu.Unlock()
	if old != nil {
		// Another tab took over.  Tell it to stop reconnecting, then close.
		old.sendJSON(protocol.ViewerEvent{Type: "superseded", Message: "此页面已在另一个标签页打开"})
		time.AfterFunc(150*time.Millisecond, old.close)
	}
	go bc.writeLoop()
	// A reloaded or reconnected page needs the current state; the video stream
	// keeps running and will start feeding this connection immediately.
	if s != nil && s.ready.Load() {
		v.event("status", "connected", "已连接", nil)
		v.event("screen", "connected", "", map[string]any{"width": s.width, "height": s.height})
	} else {
		v.event("idle", "", "", nil)
	}
	bc.readLoop(v)
}

func (v *Viewer) connect(cmd protocol.BrowserCommand) {
	v.mu.Lock()
	if v.session != nil || v.connecting {
		v.mu.Unlock()
		v.event("status", "error", "已有连接，请先断开", nil)
		return
	}
	v.connecting = true
	v.mu.Unlock()
	v.event("status", "connecting", "正在连接信令服务器…", nil)

	server := cmd.Server
	if server == "" {
		server = v.cfg.ServerURL
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	v.mu.Lock()
	v.connectCancel = cancel
	v.mu.Unlock()
	defer func() {
		v.mu.Lock()
		v.connecting = false
		v.connectCancel = nil
		v.mu.Unlock()
		cancel()
	}()
	cl, err := signaling.Dial(ctx, server, v.log)
	if err != nil {
		v.event("status", "error", "信令服务器连接失败: "+err.Error(), nil)
		return
	}
	sigCh := make(chan *protocol.SignalMessage, 16)
	cl.OnMessage = func(msg *protocol.SignalMessage) {
		select {
		case sigCh <- msg:
		default:
		}
	}
	cl.OnClose = func() {
		v.mu.Lock()
		current := v.sig == cl
		if current {
			v.sig = nil
		}
		cancel := v.connectCancel
		s := v.session
		live := s != nil && s.ready.Load() && s.signal == cl
		v.mu.Unlock()
		if cancel != nil {
			cancel()
		}
		if !current {
			return
		}
		if live {
			// The P2P session does not need signaling once established.
			// Keep it running instead of pretending the whole session died.
			v.log.Warn("signaling connection closed; P2P session continues")
			v.event("notice", "", "信令服务器连接已断开，P2P 直连仍在工作。", nil)
			return
		}
		v.event("status", "disconnected", "信令连接已断开", nil)
	}
	v.mu.Lock()
	v.sig = cl
	v.mu.Unlock()
	go cl.Run()

	if err := cl.Send(protocol.SignalMessage{
		Type: protocol.MsgConnect, TargetID: cmd.ID, ViewerName: "Manis Viewer",
	}); err != nil {
		cl.Close()
		v.event("status", "error", err.Error(), nil)
		return
	}

	var sid, fingerprint, agentName string
	for {
		select {
		case <-ctx.Done():
			cl.Close()
			v.event("status", "error", "连接超时", nil)
			return
		case msg := <-sigCh:
			switch msg.Type {
			case protocol.MsgConnectPending:
				sid = msg.SessionID
				v.event("status", "pending", "等待被控端确认…", nil)
			case protocol.MsgConnectResult:
				if !msg.Accepted {
					cl.Close()
					reason := msg.Reason
					if reason == "" {
						reason = "被控端拒绝了连接"
					}
					v.event("status", "error", reason, nil)
					return
				}
				sid = msg.SessionID
				fingerprint = msg.AgentFingerprint
				agentName = msg.AgentName
			case protocol.MsgCandidates:
				// Candidates can arrive before the session object exists;
				// keep them in the channel for the session phase below.
			case protocol.MsgError:
				cl.Close()
				v.event("status", "error", msg.Message, nil)
				return
			case protocol.MsgSessionEnd:
				cl.Close()
				v.event("status", "disconnected", "被控端结束了会话", nil)
				return
			}
			if fingerprint != "" {
				goto accepted
			}
		}
	}

accepted:
	if fingerprint == "" {
		cl.Close()
		v.event("status", "error", "被控端没有提供证书指纹，拒绝连接", nil)
		return
	}
	v.event("status", "p2p", "正在建立 P2P 直连…", nil)

	tr, candidates, err := transport.NewSession(sid, transport.RoleViewer, v.cfg.STUN, v.log)
	if err != nil {
		cl.Close()
		v.event("status", "error", "UDP 初始化失败: "+err.Error(), nil)
		return
	}
	s := &viewerSession{
		v: v, id: sid, tr: tr, agentName: agentName,
		signal: cl, sigCh: sigCh, done: make(chan struct{}),
	}
	v.mu.Lock()
	v.session = s
	v.mu.Unlock()
	go func() {
		select {
		case <-ctx.Done():
			if !s.ready.Load() {
				s.close("connection cancelled")
			}
		case <-s.done:
		}
	}()
	defer func() {
		// On failure, clear the slot. On success the read loop owns it.
		if !s.ready.Load() {
			v.mu.Lock()
			if v.session == s {
				v.session = nil
			}
			if v.sig == s.signal {
				v.sig = nil
			}
			v.mu.Unlock()
		}
	}()

	if err := cl.Send(protocol.SignalMessage{
		Type: protocol.MsgCandidates, SessionID: sid, From: "viewer", Candidates: candidates,
	}); err != nil {
		s.close("signaling send failed")
		v.event("status", "error", err.Error(), nil)
		return
	}

	var peerCandidates []protocol.Candidate
	for len(peerCandidates) == 0 {
		select {
		case <-ctx.Done():
			s.close("timeout")
			v.event("status", "error", "等待被控端候选地址超时", nil)
			return
		case msg := <-sigCh:
			switch msg.Type {
			case protocol.MsgCandidates:
				if msg.SessionID == sid && len(msg.Candidates) > 0 {
					peerCandidates = msg.Candidates
				}
			case protocol.MsgSessionEnd:
				s.close("peer ended")
				v.event("status", "error", "被控端结束了会话", nil)
				return
			case protocol.MsgError:
				s.close("signaling error")
				v.event("status", "error", msg.Message, nil)
				return
			}
		}
	}

	tlsConf := &tls.Config{
		InsecureSkipVerify:    true, // pinned below
		MinVersion:            tls.VersionTLS13,
		NextProtos:            []string{protocol.ALPN},
		VerifyPeerCertificate: security.VerifyFingerprint(fingerprint),
	}
	quicConf := &quic.Config{
		MaxIdleTimeout:                 2 * time.Minute,
		KeepAlivePeriod:                15 * time.Second,
		HandshakeIdleTimeout:           12 * time.Second,
		InitialStreamReceiveWindow:     1 << 20,
		MaxStreamReceiveWindow:         8 << 20,
		InitialConnectionReceiveWindow: 2 << 20,
		MaxConnectionReceiveWindow:     32 << 20,
	}
	conn, err := tr.Dial(ctx, peerCandidates, tlsConf, quicConf)
	if err != nil {
		s.close("p2p failed")
		if ctx.Err() == nil {
			v.event("status", "error", err.Error(), nil)
		}
		return
	}
	s.conn = conn
	v.event("status", "auth", "P2P 已连接，正在验证密码…", nil)

	ctrl, err := conn.OpenStreamSync(ctx)
	if err != nil {
		s.close("control stream failed")
		v.event("status", "error", "无法打开控制通道", nil)
		return
	}
	s.ctrl = ctrl
	if err := s.sendControl(protocol.Control{
		Type: protocol.CtrlAuth, Password: cmd.Password, ViewerName: "Manis Viewer",
	}); err != nil {
		s.close("auth send failed")
		v.event("status", "error", "发送认证失败", nil)
		return
	}
	_ = ctrl.SetReadDeadline(time.Now().Add(3 * time.Minute))
	var auth protocol.Control
	for {
		if err := transport.ReadJSONFrame(ctrl, &auth); err != nil {
			s.close("auth read failed")
			if ctx.Err() == nil {
				v.event("status", "error", "认证响应读取失败：被控端未响应，请检查本机确认框或密码", nil)
			}
			return
		}
		if auth.Type == protocol.CtrlAuthPending {
			// The agent is waiting for its local user to confirm; keep
			// waiting for the real result instead of looking stuck.
			v.event("status", "approval", "等待被控端确认连接…", nil)
			continue
		}
		break
	}
	if auth.Type != protocol.CtrlAuthResult || !auth.OK {
		reason := auth.Reason
		if reason == "" {
			reason = "认证失败"
		}
		s.close("auth failed")
		v.event("status", "error", reason, nil)
		return
	}
	_ = ctrl.SetReadDeadline(time.Time{})

	// Screen info arrives immediately after auth.
	for {
		var msg protocol.Control
		_ = ctrl.SetReadDeadline(time.Now().Add(10 * time.Second))
		if err := transport.ReadJSONFrame(ctrl, &msg); err != nil {
			s.close("screen info failed")
			if ctx.Err() == nil {
				v.event("status", "error", "读取屏幕信息失败", nil)
			}
			return
		}
		if msg.Type == protocol.CtrlScreenInfo {
			s.width, s.height = msg.Width, msg.Height
			v.log.Info("screen info from agent", "width", msg.Width, "height", msg.Height)
			v.event("screen", "connected", "", map[string]any{"width": msg.Width, "height": msg.Height})
			break
		}
		if msg.Type == protocol.CtrlMonitors {
			v.event("monitors", "", "", map[string]any{"monitors": msg.Monitors})
		}
	}
	_ = ctrl.SetReadDeadline(time.Time{})

	video, err := conn.AcceptUniStream(ctx)
	if err != nil {
		s.close("video stream failed")
		if ctx.Err() == nil {
			v.event("status", "error", "无法接收视频流", nil)
		}
		return
	}
	s.video = video
	s.ready.Store(true)
	v.event("status", "connected", "已连接", map[string]any{"agent": agentName})

	go s.readVideo()
	go s.readControl()
	go s.watchSignaling(ctx)
}

func (v *Viewer) event(typ, status, message string, data any) {
	v.mu.Lock()
	bc := v.browser
	v.mu.Unlock()
	if bc == nil {
		return
	}
	var raw json.RawMessage
	if data != nil {
		raw, _ = json.Marshal(data)
	}
	bc.sendJSON(protocol.ViewerEvent{Type: typ, Status: status, Message: message, Data: raw})
}

// Stop closes any active session and signaling connection.
func (v *Viewer) Stop() {
	v.mu.Lock()
	s := v.session
	cl := v.sig
	cancel := v.connectCancel
	v.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if s != nil {
		s.close("viewer stopped")
		return
	}
	if cl != nil {
		cl.Close()
	}
}

func (v *Viewer) currentSession() *viewerSession {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.session
}

func (v *Viewer) clearSession(s *viewerSession) {
	v.mu.Lock()
	if v.session == s {
		v.session = nil
	}
	if s != nil && v.sig == s.signal {
		v.sig = nil
	}
	v.mu.Unlock()
}

func openBrowser(url string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	case "darwin":
		cmd = exec.Command("open", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	_ = cmd.Start()
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(v)
}

func decodeJSON(r *http.Request, v any) error {
	defer r.Body.Close()
	dec := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	return dec.Decode(v)
}

var errNoSession = errors.New("no active session")
