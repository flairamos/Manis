package signaling

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"manis/internal/protocol"
)

// Client is a WebSocket signaling client used by the agent and viewer.
type Client struct {
	url  string
	conn *websocket.Conn
	log  *slog.Logger

	send      chan []byte
	done      chan struct{}
	closeOnce sync.Once

	OnMessage func(*protocol.SignalMessage)
	OnClose   func()
}

// Dial connects to the signaling server.
func Dial(ctx context.Context, url string, log *slog.Logger) (*Client, error) {
	if log == nil {
		log = slog.Default()
	}
	d := websocket.Dialer{HandshakeTimeout: 10 * time.Second, ReadBufferSize: 32 << 10, WriteBufferSize: 32 << 10}
	conn, _, err := d.DialContext(ctx, url, nil)
	if err != nil {
		return nil, err
	}
	c := &Client{
		url:  url,
		conn: conn,
		log:  log,
		send: make(chan []byte, 64),
		done: make(chan struct{}),
	}
	go c.writeLoop()
	return c, nil
}

// Send queues a signaling message.
func (c *Client) Send(msg protocol.SignalMessage) error {
	b, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	select {
	case <-c.done:
		return errors.New("signaling connection closed")
	case c.send <- b:
		return nil
	case <-time.After(5 * time.Second):
		return errors.New("signaling send queue is full")
	}
}

// Run reads messages until the connection closes.
func (c *Client) Run() {
	defer func() {
		c.Close()
		if c.OnClose != nil {
			c.OnClose()
		}
	}()
	c.conn.SetReadLimit(protocol.MaxJSONSize)
	_ = c.conn.SetReadDeadline(time.Now().Add(90 * time.Second))
	c.conn.SetPongHandler(func(string) error {
		return c.conn.SetReadDeadline(time.Now().Add(90 * time.Second))
	})
	for {
		_, data, err := c.conn.ReadMessage()
		if err != nil {
			c.log.Debug("signaling connection closed", "url", c.url, "err", err)
			return
		}
		var msg protocol.SignalMessage
		if err := json.Unmarshal(data, &msg); err != nil {
			c.log.Warn("bad signaling message", "err", err)
			continue
		}
		if c.OnMessage != nil {
			c.OnMessage(&msg)
		}
	}
}

func (c *Client) writeLoop() {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-c.done:
			return
		case data := <-c.send:
			if data == nil {
				// CloseGracefully sentinel: every earlier message has been
				// written already because the channel is FIFO.
				c.Close()
				return
			}
			_ = c.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if err := c.conn.WriteMessage(websocket.TextMessage, data); err != nil {
				c.Close()
				return
			}
		case <-ticker.C:
			_ = c.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if err := c.conn.WriteMessage(websocket.PingMessage, nil); err != nil {
				c.Close()
				return
			}
		}
	}
}

// CloseGracefully closes the connection after every already-queued message has
// been written.  Use it instead of Close when the last message matters (for
// example session_end before tearing the socket down).
func (c *Client) CloseGracefully() {
	select {
	case <-c.done:
		return
	case c.send <- nil:
	case <-time.After(time.Second):
		c.Close()
	}
}

// Close shuts the connection down.
func (c *Client) Close() {
	c.closeOnce.Do(func() {
		close(c.done)
		_ = c.conn.Close()
	})
}

// URL returns the signaling URL.
func (c *Client) URL() string { return c.url }
