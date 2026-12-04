package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/quic-go/quic-go"
	"manis/internal/approval"
	"manis/internal/banner"
	"manis/internal/capture"
	"manis/internal/clipboard"
	"manis/internal/input"
	"manis/internal/power"
	"manis/internal/protocol"
	"manis/internal/transport"
)

const maxClipboard = 100 << 10

// Session phases reported to the local UI so it never claims "being controlled"
// before the viewer has actually authenticated and been approved.
const (
	phaseConnecting     = "connecting"
	phaseAuthenticating = "authenticating"
	phaseApproval       = "approval"
	phaseActive         = "active"
)

// isLocalIP reports whether ip belongs to this host, which usually means the
// viewer is running on the controlled machine itself.
func isLocalIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	if ip.IsLoopback() {
		return true
	}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return false
	}
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.Equal(ip) {
			return true
		}
	}
	return false
}

// displayName keeps the banner text short when the viewer did not send a name.
func displayName(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return "远程用户"
	}
	if r := []rune(name); len(r) > 24 {
		return string(r[:24]) + "…"
	}
	return name
}

type qualitySettings struct {
	FPS      int
	Quality  int
	MaxWidth int
}

type agentSession struct {
	a          *Agent
	id         string
	viewerName string
	tr         *transport.Session

	conn *quic.Conn
	ctrl *quic.Stream

	connMu sync.Mutex

	writeMu sync.Mutex

	mouseMu    sync.Mutex
	mouseX     float64
	mouseY     float64
	mouseDirty bool
	mouseWake  chan struct{}

	peerCandidates chan []protocol.Candidate
	done           chan struct{}
	closeOnce      sync.Once
	reasonMu       sync.Mutex
	closeReason    string

	capturer *capture.Capturer
	injector *input.Injector

	qualityMu sync.Mutex
	quality   qualitySettings

	phaseMu sync.RWMutex
	phase   string

	clipboardMu   sync.Mutex
	lastClipboard string
	clipboardSeq  uint32

	monitorMu sync.Mutex
	monitors  []capture.Monitor
	monitor   int
	bounds    capture.Rect

	framesSent uint64
	bytesSent  uint64

	mouseMoves atomic.Uint64
	sameHost   bool
}

func (a *Agent) newSession(id, viewerName string) (*agentSession, []protocol.Candidate, error) {
	tr, candidates, err := transport.NewSession(id, transport.RoleAgent, a.cfg.STUN, a.log)
	if err != nil {
		return nil, nil, err
	}
	if err := tr.Listen(a.tlsConfig(), quicConfig()); err != nil {
		tr.Close()
		return nil, nil, err
	}
	s := &agentSession{
		a: a, id: id, viewerName: viewerName, tr: tr,
		peerCandidates: make(chan []protocol.Candidate, 4),
		done:           make(chan struct{}),
		injector:       input.New(),
		quality: qualitySettings{
			FPS: a.cfg.FPS, Quality: a.cfg.JPEGQuality, MaxWidth: a.cfg.MaxWidth,
		},
		clipboardSeq: clipboard.SequenceNumber(),
		phase:        phaseConnecting,
		mouseWake:    make(chan struct{}, 1),
	}
	return s, candidates, nil
}

func (s *agentSession) deliverCandidates(c []protocol.Candidate) {
	if len(c) == 0 {
		return
	}
	s.tr.StartPunch(c)
	select {
	case s.peerCandidates <- c:
	default:
	}
}

func (s *agentSession) run(ctx context.Context) {
	defer func() {
		banner.Close()
		reason := s.reason()
		if reason == "" {
			reason = "session ended"
		}
		s.a.log.Info("session finished", "session", s.id, "reason", reason)
		s.close(reason)
		s.a.clearSession(s, reason)
	}()

	type acceptResult struct {
		conn *quic.Conn
		err  error
	}
	acceptCh := make(chan acceptResult, 1)
	go func() {
		actx, cancel := context.WithTimeout(ctx, 45*time.Second)
		defer cancel()
		conn, err := s.tr.Accept(actx)
		acceptCh <- acceptResult{conn: conn, err: err}
	}()

	var conn *quic.Conn
	acceptDeadline := time.After(45 * time.Second)
	for conn == nil {
		select {
		case c := <-s.peerCandidates:
			s.tr.StartPunch(c)
		case r := <-acceptCh:
			if r.err != nil {
				s.setReason("P2P connection failed: " + r.err.Error())
				s.a.log.Warn("QUIC accept failed", "session", s.id, "err", r.err)
				return
			}
			conn = r.conn
		case <-acceptDeadline:
			s.setReason("P2P connection timed out")
			s.a.log.Warn("QUIC accept timed out", "session", s.id)
			return
		case <-s.done:
			return
		}
	}
	s.setConn(conn)
	s.setPhase(phaseAuthenticating)
	if addr, ok := conn.RemoteAddr().(*net.UDPAddr); ok && isLocalIP(addr.IP) {
		s.sameHost = true
		s.a.log.Warn("viewer is on the same machine; the remote cursor mirrors the local one", "session", s.id)
	}
	s.a.log.Info("P2P QUIC connected", "session", s.id, "remote", conn.RemoteAddr().String())

	// The viewer opens the bidirectional control stream and authenticates
	// before any screen data is sent.
	actx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	ctrl, err := conn.AcceptStream(actx)
	if err != nil {
		s.setReason("control stream not opened")
		return
	}
	s.ctrl = ctrl
	_ = ctrl.SetReadDeadline(time.Now().Add(2 * time.Minute))

	var auth protocol.Control
	if err := transport.ReadJSONFrame(ctrl, &auth); err != nil {
		s.setReason("authentication read failed")
		return
	}
	if auth.Type != protocol.CtrlAuth {
		s.sendControl(protocol.Control{Type: protocol.CtrlAuthResult, OK: false, Reason: "authentication required"})
		s.setReason("authentication required")
		return
	}

	remoteIP := ""
	if addr, ok := conn.RemoteAddr().(*net.UDPAddr); ok {
		remoteIP = addr.IP.String()
	}
	if ok, wait := s.a.limiter.allowed(remoteIP); !ok {
		s.sendControl(protocol.Control{Type: protocol.CtrlAuthResult, OK: false,
			Reason: fmt.Sprintf("too many failed attempts; locked for %s", wait.Round(time.Second))})
		s.setReason("password lockout")
		return
	}
	if !s.a.verifyPassword(auth.Password) {
		s.a.limiter.fail(remoteIP)
		s.sendControl(protocol.Control{Type: protocol.CtrlAuthResult, OK: false, Reason: "incorrect password"})
		s.setReason("incorrect password")
		s.a.log.Warn("authentication failed", "session", s.id, "remote", remoteIP)
		return
	}
	s.a.limiter.success(remoteIP)
	s.a.log.Info("password verified", "session", s.id, "remote", remoteIP)
	if s.viewerName == "" {
		s.viewerName = auth.ViewerName
	}

	if !s.a.cfg.AutoAccept {
		s.setPhase(phaseApproval)
		// Tell the viewer we are waiting for a human on this machine, so it
		// shows "waiting for confirmation" instead of "verifying password".
		_ = s.sendControl(protocol.Control{Type: protocol.CtrlAuthPending})
		s.a.log.Info("waiting for local approval", "session", s.id, "viewer", s.viewerName)

		type approvalResult struct {
			allowed bool
			err     error
		}
		resCh := make(chan approvalResult, 1)
		go func() {
			allowed, err := approval.AskTimeout(s.viewerName, s.a.cfg.Name, 90*time.Second)
			resCh <- approvalResult{allowed: allowed, err: err}
		}()

		var ar approvalResult
		select {
		case ar = <-resCh:
		case <-s.done:
			approval.Dismiss()
			return
		case <-conn.Context().Done():
			approval.Dismiss()
			s.setReason("connection closed while waiting for approval")
			return
		}

		if ar.err != nil {
			reason := "connection was not confirmed on the controlled device"
			if errors.Is(ar.err, approval.ErrTimeout) {
				reason = "confirmation on the controlled device timed out"
			}
			_ = s.sendControl(protocol.Control{Type: protocol.CtrlAuthResult, OK: false, Reason: reason})
			if s.reason() == "" {
				s.setReason("approval failed: " + ar.err.Error())
			}
			s.a.log.Warn("local approval failed", "session", s.id, "err", ar.err)
			return
		}
		if !ar.allowed {
			s.sendControl(protocol.Control{Type: protocol.CtrlAuthResult, OK: false, Reason: "connection rejected by the controlled device"})
			if s.reason() == "" {
				s.setReason("rejected locally")
			}
			s.a.log.Info("local user rejected the session", "session", s.id)
			return
		}
		s.a.log.Info("local user approved the session", "session", s.id)
	}

	if err := s.sendControl(protocol.Control{Type: protocol.CtrlAuthResult, OK: true}); err != nil {
		s.setReason("control write failed")
		return
	}
	_ = ctrl.SetReadDeadline(time.Time{})

	cap, err := capture.New()
	if err != nil {
		s.sendControl(protocol.Control{Type: protocol.CtrlAuthResult, OK: false, Reason: "screen capture unavailable: " + err.Error()})
		s.setReason("capture unavailable")
		return
	}
	s.capturer = cap
	monitors := cap.Monitors()
	idx := 0
	for _, m := range monitors {
		if m.Primary {
			idx = m.Index
			break
		}
	}
	_ = s.sendControl(protocol.Control{Type: protocol.CtrlMonitors, Monitors: toProtocolMonitors(monitors)})
	s.selectMonitor(monitors, idx, true)
	bannerErr := banner.Show(fmt.Sprintf("正在被 %s 远程控制", displayName(s.viewerName)),
		func() {
			s.a.log.Info("remote session ended from banner", "session", s.id)
			s.close("disconnected by local user")
		})
	if bannerErr != nil {
		s.a.log.Warn("cannot show session banner", "err", bannerErr)
	}
	s.setPhase(phaseActive)
	s.a.log.Info("remote session active", "session", s.id, "viewer", s.viewerName)
	if s.sameHost {
		// A recursive screen mirror plus cursor injection on one machine keeps
		// the encoder saturated, so lower the load and explain the situation.
		s.qualityMu.Lock()
		if s.quality.FPS > 6 {
			s.quality.FPS = 6
		}
		if s.quality.MaxWidth > 1024 {
			s.quality.MaxWidth = 1024
		}
		s.qualityMu.Unlock()
		_ = s.sendControl(protocol.Control{
			Type: protocol.CtrlNotice,
			Text: "检测到控制端与被控端在同一台电脑：已降低画质并暂停远程鼠标移动，避免光标回环和画面镜像卡顿。建议在两台电脑之间测试鼠标。",
		})
	}

	vctx, vcancel := context.WithCancel(ctx)
	defer vcancel()
	// Keep the controlled display on for the whole session; otherwise the
	// monitor sleeps after the idle timeout and GDI captures black frames.
	go func() {
		s.a.log.Info("keeping controlled display awake", "session", s.id)
		power.KeepAwake(vctx)
		s.a.log.Info("display sleep allowed again", "session", s.id)
	}()
	go s.inputLoop(vctx)
	go s.controlLoop(vctx)
	go s.videoLoop(vctx)
	go s.fileLoop(vctx)
	go s.clipboardLoop(vctx)

	select {
	case <-s.done:
	case <-conn.Context().Done():
		s.setReason("connection closed")
	case <-ctx.Done():
		s.setReason("agent shutting down")
	}
}

func (s *agentSession) controlLoop(ctx context.Context) {
	for {
		var msg protocol.Control
		if err := transport.ReadJSONFrame(s.ctrl, &msg); err != nil {
			s.close("control stream closed")
			return
		}
		switch msg.Type {
		case protocol.CtrlMouseMove:
			if !s.sameHost {
				s.queueMouse(msg.X, msg.Y)
				s.mouseMoves.Add(1)
			}
		case protocol.CtrlMouseDown:
			s.flushMouse()
			_ = s.injector.MouseButton(msg.Button, true)
		case protocol.CtrlMouseUp:
			s.flushMouse()
			_ = s.injector.MouseButton(msg.Button, false)
		case protocol.CtrlMouseWheel:
			s.flushMouse()
			_ = s.injector.MouseWheel(msg.Delta)
		case protocol.CtrlKeyDown:
			_ = s.injector.KeyDown(msg.Code, msg.Key)
		case protocol.CtrlKeyUp:
			_ = s.injector.KeyUp(msg.Code, msg.Key)
		case protocol.CtrlText:
			_ = s.injector.Text(msg.Text)
		case protocol.CtrlClipboard:
			if len(msg.Text) > maxClipboard {
				continue
			}
			s.clipboardMu.Lock()
			s.lastClipboard = msg.Text
			s.clipboardMu.Unlock()
			if err := clipboard.WriteText(msg.Text); err == nil {
				s.clipboardMu.Lock()
				s.clipboardSeq = clipboard.SequenceNumber()
				s.clipboardMu.Unlock()
			}
		case protocol.CtrlQuality:
			s.setQuality(msg.Quality)
		case protocol.CtrlSelectMonitor:
			s.monitorMu.Lock()
			monitors := append([]capture.Monitor(nil), s.monitors...)
			s.monitorMu.Unlock()
			s.selectMonitor(monitors, msg.Index, true)
		case protocol.CtrlPing:
			_ = s.sendControl(protocol.Control{Type: protocol.CtrlPong})
		case protocol.CtrlDisconnect:
			s.close("viewer disconnected")
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-s.done:
			return
		default:
		}
	}
}

// queueMouse records the newest cursor position.  Mouse moves are coalesced
// so a burst (or a feedback loop) cannot build a backlog of stale positions,
// which otherwise makes the remote cursor jump around.
func (s *agentSession) queueMouse(x, y float64) {
	s.mouseMu.Lock()
	s.mouseX, s.mouseY = x, y
	s.mouseDirty = true
	s.mouseMu.Unlock()
	select {
	case s.mouseWake <- struct{}{}:
	default:
	}
}

// flushMouse applies a queued move immediately so that clicks and wheel
// events happen at the position the viewer just selected.
func (s *agentSession) flushMouse() {
	s.mouseMu.Lock()
	dirty := s.mouseDirty
	x, y := s.mouseX, s.mouseY
	s.mouseDirty = false
	s.mouseMu.Unlock()
	if dirty {
		_ = s.injector.MouseMove(x, y)
	}
}

// selectMonitor switches capture (and mouse mapping) to one monitor, or the
// whole virtual desktop when index is negative.
func (s *agentSession) selectMonitor(monitors []capture.Monitor, index int, notify bool) {
	var r capture.Rect
	switch {
	case index < 0:
		r = s.capturer.VirtualRect()
	case index < len(monitors):
		r = monitors[index].Rect()
	default:
		return
	}
	s.monitorMu.Lock()
	s.monitors = monitors
	s.monitor = index
	s.bounds = r
	s.monitorMu.Unlock()
	s.injector.SetBounds(r.X, r.Y, r.W, r.H)
	s.capturer.Invalidate()
	s.a.log.Info("capture monitor", "index", index, "x", r.X, "y", r.Y, "width", r.W, "height", r.H)
	if notify {
		_ = s.sendControl(protocol.Control{Type: protocol.CtrlScreenInfo, Width: r.W, Height: r.H, OriginX: r.X, OriginY: r.Y})
	}
}

func (s *agentSession) captureBounds() capture.Rect {
	s.monitorMu.Lock()
	defer s.monitorMu.Unlock()
	return s.bounds
}

func toProtocolMonitors(ms []capture.Monitor) []protocol.Monitor {
	out := make([]protocol.Monitor, 0, len(ms))
	for _, m := range ms {
		out = append(out, protocol.Monitor{
			Index: m.Index, X: m.X, Y: m.Y, Width: m.W, Height: m.H,
			Primary: m.Primary, Name: m.Name,
		})
	}
	return out
}

func (s *agentSession) inputLoop(ctx context.Context) {
	ticker := time.NewTicker(8 * time.Millisecond)
	defer ticker.Stop()
	lastRate := time.Now()
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.done:
			return
		case <-s.mouseWake:
		case <-ticker.C:
		}
		s.flushMouse()
		if time.Since(lastRate) >= time.Second {
			if n := s.mouseMoves.Swap(0); n > 150 {
				s.a.log.Warn("high mouse event rate", "session", s.id, "per_sec", n)
			}
			lastRate = time.Now()
		}
	}
}

func (s *agentSession) videoLoop(ctx context.Context) {
	stream, err := s.conn.OpenUniStreamSync(ctx)
	if err != nil {
		s.close("cannot open video stream")
		return
	}
	defer stream.Close()

	var seq uint64
	var lastSend time.Time
	lastStat := time.Now()
	var statFrames uint64
	var statBytes uint64

	for {
		select {
		case <-ctx.Done():
			return
		case <-s.done:
			return
		default:
		}
		s.qualityMu.Lock()
		q := s.quality
		s.qualityMu.Unlock()
		if q.FPS <= 0 {
			q.FPS = 20
		}
		frameStart := time.Now()
		frame, err := s.capturer.Capture(capture.Options{Quality: q.Quality, MaxWidth: q.MaxWidth, Rect: s.captureBounds()})
		if err != nil {
			s.a.log.Warn("capture failed", "err", err)
			time.Sleep(500 * time.Millisecond)
			continue
		}
		if frame.Changed || time.Since(lastSend) > 2*time.Second {
			seq++
			meta := protocol.VideoFrame{
				Width: frame.Width, Height: frame.Height, Timestamp: time.Now().UnixMilli(),
				Seq: seq, Key: true, Format: "jpeg",
			}
			_ = stream.SetWriteDeadline(time.Now().Add(3 * time.Second))
			if err := transport.WriteVideoFrame(stream, meta, frame.JPEG); err != nil {
				s.close("video stream write failed")
				return
			}
			lastSend = time.Now()
			s.framesSent++
			s.bytesSent += uint64(len(frame.JPEG))
			statFrames++
			statBytes += uint64(len(frame.JPEG))
		}

		if time.Since(lastStat) >= time.Second {
			elapsed := time.Since(lastStat).Seconds()
			fps := 0.0
			if elapsed > 0 {
				fps = float64(statFrames) / elapsed
			}
			rtt := s.conn.ConnectionStats().SmoothedRTT.Milliseconds()
			_ = s.sendControl(protocol.Control{
				Type: protocol.CtrlStats, FPS: fps,
				Bitrate: int64(float64(statBytes) * 8 / time.Since(lastStat).Seconds()),
				RTT:     rtt, Frames: statFrames,
			})
			lastStat = time.Now()
			statFrames, statBytes = 0, 0
		}

		// Sleep the remainder of the frame budget, but never sleep less than
		// 5ms so a slow capture cannot spin.
		budget := time.Second / time.Duration(q.FPS)
		if sleep := budget - time.Since(frameStart); sleep > 5*time.Millisecond {
			select {
			case <-ctx.Done():
				return
			case <-s.done:
				return
			case <-time.After(sleep):
			}
		}
	}
}

func (s *agentSession) setQuality(mode string) {
	q := qualitySettings{FPS: 15, Quality: 55, MaxWidth: 1280}
	switch mode {
	case "smooth":
		q = qualitySettings{FPS: 10, Quality: 35, MaxWidth: 1024}
	case "balanced":
		q = qualitySettings{FPS: 15, Quality: 55, MaxWidth: 1280}
	case "high":
		q = qualitySettings{FPS: 20, Quality: 75, MaxWidth: 1600}
	default:
		return
	}
	if s.sameHost {
		// Keep the local mirror test light no matter which preset is picked.
		if q.FPS > 6 {
			q.FPS = 6
		}
		if q.MaxWidth > 1024 {
			q.MaxWidth = 1024
		}
	}
	s.qualityMu.Lock()
	s.quality = q
	s.qualityMu.Unlock()
}

func (s *agentSession) clipboardLoop(ctx context.Context) {
	ticker := time.NewTicker(700 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.done:
			return
		case <-ticker.C:
			seq := clipboard.SequenceNumber()
			s.clipboardMu.Lock()
			changed := seq != s.clipboardSeq
			s.clipboardSeq = seq
			last := s.lastClipboard
			s.clipboardMu.Unlock()
			if !changed {
				continue
			}
			text, err := clipboard.ReadText()
			if err != nil || text == "" || len(text) > maxClipboard || text == last {
				continue
			}
			s.clipboardMu.Lock()
			s.lastClipboard = text
			s.clipboardMu.Unlock()
			_ = s.sendControl(protocol.Control{Type: protocol.CtrlClipboard, Text: text})
		}
	}
}

func (s *agentSession) fileLoop(ctx context.Context) {
	for {
		stream, err := s.conn.AcceptStream(ctx)
		if err != nil {
			return
		}
		go s.handleFileStream(stream)
	}
}

func (s *agentSession) handleFileStream(stream *quic.Stream) {
	defer stream.Close()
	_ = stream.SetReadDeadline(time.Now().Add(2 * time.Hour))
	var hdr protocol.FileHeader
	if err := transport.ReadJSONFrame(stream, &hdr); err != nil {
		return
	}
	switch hdr.Type {
	case "list":
		s.fileList(stream, hdr.Path)
	case "put":
		s.filePut(stream, hdr)
	case "get":
		s.fileGet(stream, hdr.Path)
	default:
		_ = transport.WriteJSONFrame(stream, protocol.FileResult{OK: false, Error: "unknown file operation"})
	}
}

func (s *agentSession) fileList(stream *quic.Stream, rel string) {
	dir, err := s.safePath(rel)
	if err != nil {
		_ = transport.WriteJSONFrame(stream, protocol.FileResult{OK: false, Error: err.Error()})
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		_ = transport.WriteJSONFrame(stream, protocol.FileResult{OK: false, Error: err.Error()})
		return
	}
	out := make([]protocol.FileEntry, 0, len(entries))
	for _, e := range entries {
		info, err := e.Info()
		if err != nil {
			continue
		}
		childRel := filepath.ToSlash(filepath.Join(rel, e.Name()))
		out = append(out, protocol.FileEntry{
			Name: e.Name(), Path: childRel, IsDir: e.IsDir(),
			Size: info.Size(), ModTime: info.ModTime().Unix(),
		})
	}
	_ = transport.WriteJSONFrame(stream, protocol.FileResult{OK: true, Path: rel, Entries: out})
}

func (s *agentSession) filePut(stream *quic.Stream, hdr protocol.FileHeader) {
	if hdr.Size < 0 {
		_ = transport.WriteJSONFrame(stream, protocol.FileResult{OK: false, Error: "invalid file size"})
		return
	}
	path, err := s.safePath(hdr.Path)
	if err != nil {
		_ = transport.WriteJSONFrame(stream, protocol.FileResult{OK: false, Error: err.Error()})
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		_ = transport.WriteJSONFrame(stream, protocol.FileResult{OK: false, Error: err.Error()})
		return
	}
	tmp := path + ".manis-part"
	f, err := os.Create(tmp)
	if err != nil {
		_ = transport.WriteJSONFrame(stream, protocol.FileResult{OK: false, Error: err.Error()})
		return
	}
	n, copyErr := io.CopyN(f, stream, hdr.Size)
	closeErr := f.Close()
	if copyErr != nil || n != hdr.Size || closeErr != nil {
		_ = os.Remove(tmp)
		msg := "incomplete transfer"
		if copyErr != nil {
			msg = copyErr.Error()
		}
		_ = transport.WriteJSONFrame(stream, protocol.FileResult{OK: false, Error: msg})
		return
	}
	_ = os.Remove(path)
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		_ = transport.WriteJSONFrame(stream, protocol.FileResult{OK: false, Error: err.Error()})
		return
	}
	_ = transport.WriteJSONFrame(stream, protocol.FileResult{OK: true, Path: filepath.ToSlash(hdr.Path), Size: hdr.Size})
	s.a.log.Info("file received", "session", s.id, "path", hdr.Path, "size", hdr.Size)
	if hdr.Size > 32<<20 {
		debug.FreeOSMemory()
	}
}

func (s *agentSession) fileGet(stream *quic.Stream, rel string) {
	path, err := s.safePath(rel)
	if err != nil {
		_ = transport.WriteJSONFrame(stream, protocol.FileResult{OK: false, Error: err.Error()})
		return
	}
	f, err := os.Open(path)
	if err != nil {
		_ = transport.WriteJSONFrame(stream, protocol.FileResult{OK: false, Error: err.Error()})
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.IsDir() {
		_ = transport.WriteJSONFrame(stream, protocol.FileResult{OK: false, Error: "not a regular file"})
		return
	}
	_ = stream.SetWriteDeadline(time.Now().Add(2 * time.Hour))
	if err := transport.WriteJSONFrame(stream, protocol.FileResult{
		OK: true, Path: filepath.ToSlash(rel), Name: st.Name(), Size: st.Size(),
	}); err != nil {
		return
	}
	_, _ = io.Copy(stream, f)
	if st.Size() > 32<<20 {
		debug.FreeOSMemory()
	}
}

func (s *agentSession) safePath(rel string) (string, error) {
	root, err := filepath.Abs(s.a.cfg.FileRoot)
	if err != nil {
		return "", err
	}
	rel = strings.TrimSpace(rel)
	rel = strings.TrimLeft(rel, `/\`)
	if filepath.VolumeName(rel) != "" || filepath.IsAbs(rel) {
		return "", errors.New("absolute paths are not allowed")
	}
	clean := filepath.Clean(rel)
	if clean == "." {
		clean = ""
	}
	if clean == ".." || strings.HasPrefix(clean, ".."+string(os.PathSeparator)) {
		return "", errors.New("path escapes the shared folder")
	}
	full := filepath.Join(root, clean)
	fullAbs, err := filepath.Abs(full)
	if err != nil {
		return "", err
	}
	if fullAbs != root && !strings.HasPrefix(fullAbs, root+string(os.PathSeparator)) {
		return "", errors.New("path escapes the shared folder")
	}
	return fullAbs, nil
}

func (s *agentSession) sendControl(msg protocol.Control) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if s.ctrl == nil {
		return errors.New("control stream not ready")
	}
	_ = s.ctrl.SetWriteDeadline(time.Now().Add(10 * time.Second))
	return transport.WriteJSONFrame(s.ctrl, msg)
}

func (s *agentSession) setPhase(phase string) {
	s.phaseMu.Lock()
	s.phase = phase
	s.phaseMu.Unlock()
}

func (s *agentSession) getPhase() string {
	s.phaseMu.RLock()
	defer s.phaseMu.RUnlock()
	return s.phase
}

// alive reports whether the direct QUIC connection is still usable.
func (s *agentSession) alive() bool {
	s.connMu.Lock()
	c := s.conn
	s.connMu.Unlock()
	return c != nil && c.Context().Err() == nil
}

func (s *agentSession) setConn(c *quic.Conn) {
	s.connMu.Lock()
	s.conn = c
	s.connMu.Unlock()
}

func (s *agentSession) setReason(reason string) {
	s.reasonMu.Lock()
	s.closeReason = reason
	s.reasonMu.Unlock()
}

func (s *agentSession) reason() string {
	s.reasonMu.Lock()
	defer s.reasonMu.Unlock()
	return s.closeReason
}

func (s *agentSession) close(reason string) {
	s.closeOnce.Do(func() {
		s.setReason(reason)
		close(s.done)
		approval.Dismiss()
		if s.conn != nil {
			_ = s.conn.CloseWithError(0, reason)
		}
		if s.capturer != nil {
			_ = s.capturer.Close()
		}
		_ = s.tr.Close()
		debug.FreeOSMemory()
	})
}
