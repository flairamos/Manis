package viewer

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	"github.com/quic-go/quic-go"
	"manis/internal/protocol"
	"manis/internal/signaling"
	"manis/internal/transport"
)

type viewerSession struct {
	v         *Viewer
	id        string
	agentName string
	tr        *transport.Session
	signal    *signaling.Client
	sigCh     chan *protocol.SignalMessage

	conn  *quic.Conn
	ctrl  *quic.Stream
	video *quic.ReceiveStream

	writeMu sync.Mutex
	done    chan struct{}
	once    sync.Once
	ready   atomic.Bool

	width, height int
}

func (s *viewerSession) closed() bool {
	select {
	case <-s.done:
		return true
	default:
		return false
	}
}

func (s *viewerSession) sendControl(msg protocol.Control) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if s.ctrl == nil {
		return errors.New("control stream not ready")
	}
	_ = s.ctrl.SetWriteDeadline(time.Now().Add(10 * time.Second))
	return transport.WriteJSONFrame(s.ctrl, msg)
}

func (s *viewerSession) readVideo() {
	for {
		meta, jpeg, err := transport.ReadVideoFrame(s.video)
		if err != nil {
			s.close("video stream ended")
			return
		}
		mb, err := json.Marshal(meta)
		if err != nil {
			continue
		}
		msg := make([]byte, 4+len(mb)+len(jpeg))
		binary.BigEndian.PutUint32(msg[0:4], uint32(len(mb)))
		copy(msg[4:], mb)
		copy(msg[4+len(mb):], jpeg)
		s.v.mu.Lock()
		bc := s.v.browser
		s.v.mu.Unlock()
		if bc != nil {
			bc.sendBinary(msg)
		}
	}
}

func (s *viewerSession) readControl() {
	for {
		var msg protocol.Control
		if err := transport.ReadJSONFrame(s.ctrl, &msg); err != nil {
			s.close("control stream ended")
			return
		}
		switch msg.Type {
		case protocol.CtrlClipboard:
			s.v.event("clipboard", "", "", map[string]any{"text": msg.Text})
		case protocol.CtrlStats:
			s.v.event("stats", "", "", map[string]any{
				"fps": msg.FPS, "bitrate": msg.Bitrate, "rtt": msg.RTT, "frames": msg.Frames,
			})
		case protocol.CtrlMonitors:
			s.v.event("monitors", "", "", map[string]any{"monitors": msg.Monitors})
		case protocol.CtrlScreenInfo:
			s.width, s.height = msg.Width, msg.Height
			s.v.event("screen", "connected", "", map[string]any{"width": msg.Width, "height": msg.Height})
		case protocol.CtrlNotice:
			s.v.event("notice", "", msg.Text, nil)
		case protocol.CtrlPing:
			_ = s.sendControl(protocol.Control{Type: protocol.CtrlPong})
		}
	}
}

func (s *viewerSession) watchSignaling(ctx context.Context) {
	for {
		select {
		case <-s.done:
			return
		case <-ctx.Done():
			return
		case msg := <-s.sigCh:
			switch msg.Type {
			case protocol.MsgSessionEnd:
				// The P2P connection is authoritative.  Only tear down when
				// the direct link is really gone; a signaling blip must not
				// freeze a working session.
				if s.conn != nil && s.conn.Context().Err() == nil {
					s.v.log.Warn("ignoring session_end: P2P connection is still alive",
						"session", s.id, "reason", msg.Reason)
					continue
				}
				s.close("peer ended session")
				return
			case protocol.MsgError:
				s.close(msg.Message)
				return
			}
		}
	}
}

func (s *viewerSession) close(reason string) {
	s.once.Do(func() {
		close(s.done)
		if s.conn != nil {
			_ = s.conn.CloseWithError(0, reason)
		}
		if s.ctrl != nil {
			_ = s.ctrl.Close()
		}
		_ = s.tr.Close()
		if s.signal != nil {
			_ = s.signal.Send(protocol.SignalMessage{
				Type: protocol.MsgSessionEnd, SessionID: s.id, Reason: reason,
			})
		}
		s.v.clearSession(s)
		if s.signal != nil {
			s.signal.CloseGracefully()
		}
		s.v.event("status", "disconnected", reason, nil)
		s.v.log.Info("viewer session closed", "session", s.id, "reason", reason)
		debug.FreeOSMemory()
	})
}
