package viewer

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"manis/internal/protocol"
)

var upgrader = websocket.Upgrader{
	ReadBufferSize:  64 << 10,
	WriteBufferSize: 1 << 20,
	CheckOrigin:     func(r *http.Request) bool { return true },
}

type outMessage struct {
	typ  int
	data []byte
}

type browserConn struct {
	conn *websocket.Conn
	log  *slog.Logger
	send chan outMessage
	done chan struct{}
	once sync.Once
}

func newBrowserConn(conn *websocket.Conn, log *slog.Logger) *browserConn {
	return &browserConn{
		conn: conn, log: log,
		send: make(chan outMessage, 64),
		done: make(chan struct{}),
	}
}

func (b *browserConn) writeLoop() {
	// The browser never sends traffic while it waits on a connection, and the
	// read deadline below must not kill an idle page, so ping it regularly.
	ticker := time.NewTicker(25 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-b.done:
			return
		case m := <-b.send:
			_ = b.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if err := b.conn.WriteMessage(m.typ, m.data); err != nil {
				b.close()
				return
			}
		case <-ticker.C:
			_ = b.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if err := b.conn.WriteMessage(websocket.PingMessage, nil); err != nil {
				b.close()
				return
			}
		}
	}
}

func (b *browserConn) sendJSON(ev protocol.ViewerEvent) {
	data, err := json.Marshal(ev)
	if err != nil {
		return
	}
	select {
	case <-b.done:
	case b.send <- outMessage{typ: websocket.TextMessage, data: data}:
	default:
		// Drop stale UI events rather than blocking the session.
	}
}

func (b *browserConn) sendBinary(data []byte) {
	select {
	case <-b.done:
	case b.send <- outMessage{typ: websocket.BinaryMessage, data: data}:
	default:
		// Video frames are lossy; drop when the browser is behind.
	}
}

func (b *browserConn) close() {
	b.once.Do(func() {
		close(b.done)
		_ = b.conn.Close()
	})
}

func (b *browserConn) readLoop(v *Viewer) {
	defer func() {
		b.close()
		v.log.Info("browser UI disconnected")
	}()
	b.conn.SetReadLimit(protocol.MaxJSONSize)
	_ = b.conn.SetReadDeadline(time.Now().Add(120 * time.Second))
	b.conn.SetPongHandler(func(string) error {
		return b.conn.SetReadDeadline(time.Now().Add(120 * time.Second))
	})
	for {
		_, data, err := b.conn.ReadMessage()
		if err != nil {
			return
		}
		var cmd protocol.BrowserCommand
		if err := json.Unmarshal(data, &cmd); err != nil {
			continue
		}
		switch cmd.Type {
		case "connect":
			go v.connect(cmd)
		case "disconnect":
			v.mu.Lock()
			cancel := v.connectCancel
			v.mu.Unlock()
			if cancel != nil {
				cancel()
			}
			if s := v.currentSession(); s != nil {
				s.close("disconnected by viewer")
			}
		case "mouse_move", "mouse_down", "mouse_up", "mouse_wheel",
			"key_down", "key_up", "text", "clipboard", "quality", "request_frame", "monitor":
			s := v.currentSession()
			if s == nil {
				continue
			}
			if cmd.Type == "clipboard" && len(cmd.Text) > 100<<10 {
				continue
			}
			ctrlType := cmd.Type
			if cmd.Type == "monitor" {
				ctrlType = protocol.CtrlSelectMonitor
			}
			msg := protocol.Control{
				Type: ctrlType, X: cmd.X, Y: cmd.Y, Button: cmd.Button,
				Delta: cmd.Delta, Code: cmd.Code, Key: cmd.Key,
				Repeat: cmd.Repeat, Text: cmd.Text, Quality: cmd.Quality,
				Index: cmd.Index,
			}
			if err := s.sendControl(msg); err != nil {
				v.log.Debug("control send failed", "err", err)
			}
		}
	}
}
