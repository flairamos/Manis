// Package protocol contains the wire types shared by the agent, viewer and
// signaling server.  Signaling messages travel over a WebSocket; control
// messages, video frames and file transfers travel over QUIC.
package protocol

import "encoding/json"

// Version is a variable so release builds can override it with -ldflags -X.
var Version = "2.0.0"

const (
	ALPN        = "manis/1"
	SignalPath  = "/ws"
	MaxJSONSize = 8 << 20
)

// Candidate is one address a peer can try to reach.  Kind is "host", "srflx"
// (server reflexive) or "predicted" (symmetric-NAT port prediction).
type Candidate struct {
	Kind     string `json:"kind"`
	IP       string `json:"ip"`
	Port     int    `json:"port"`
	Priority int    `json:"priority,omitempty"`
}

// Signaling message types.
const (
	MsgRegisterAgent  = "register_agent"
	MsgRegistered     = "registered"
	MsgConnect        = "connect"
	MsgConnectPending = "connect_pending"
	MsgConnectReq     = "connect_request"
	MsgConnectResult  = "connect_result"
	MsgDecision       = "connect_decision"
	MsgCandidates     = "candidates"
	MsgSessionEnd     = "session_end"
	MsgError          = "error"
	MsgPong           = "pong"
)

// SignalMessage is deliberately a single flexible struct so that adding a
// field does not require a new envelope type.  Passwords are never sent over
// signaling.
type SignalMessage struct {
	Type string `json:"type"`

	// register_agent
	DeviceID        string `json:"device_id,omitempty"`
	Name            string `json:"name,omitempty"`
	Version         string `json:"version,omitempty"`
	CertFingerprint string `json:"cert_fingerprint,omitempty"`
	RegisterSecret  string `json:"register_secret,omitempty"`

	// registered
	ID string `json:"id,omitempty"`

	// connect
	TargetID   string `json:"target_id,omitempty"`
	ViewerName string `json:"viewer_name,omitempty"`

	// connect_request / connect_decision / connect_result / session_end
	SessionID        string `json:"session_id,omitempty"`
	Accepted         bool   `json:"accepted,omitempty"`
	Reason           string `json:"reason,omitempty"`
	AgentName        string `json:"agent_name,omitempty"`
	AgentFingerprint string `json:"agent_fingerprint,omitempty"`
	From             string `json:"from,omitempty"`

	// candidates
	Candidates []Candidate `json:"candidates,omitempty"`

	// error
	Code    string `json:"code,omitempty"`
	Message string `json:"message,omitempty"`
}

// Control message types (QUIC control stream).
const (
	CtrlAuth          = "auth"
	CtrlAuthPending   = "auth_pending"
	CtrlAuthResult    = "auth_result"
	CtrlScreenInfo    = "screen_info"
	CtrlMonitors      = "monitors"
	CtrlSelectMonitor = "select_monitor"
	CtrlMouseMove     = "mouse_move"
	CtrlMouseDown     = "mouse_down"
	CtrlMouseUp       = "mouse_up"
	CtrlMouseWheel    = "mouse_wheel"
	CtrlKeyDown       = "key_down"
	CtrlKeyUp         = "key_up"
	CtrlText          = "text"
	CtrlClipboard     = "clipboard"
	CtrlQuality       = "quality"
	CtrlStats         = "stats"
	CtrlDisconnect    = "disconnect"
	CtrlPing          = "ping"
	CtrlPong          = "pong"
	CtrlNotice        = "notice"
	CtrlRequestFrame  = "request_frame"
)

// Control is a control-stream message.  It intentionally uses a flat shape:
// control messages are small and this keeps both ends simple.
type Control struct {
	Type string `json:"type"`

	// auth
	Password   string `json:"password,omitempty"`
	ViewerName string `json:"viewer_name,omitempty"`
	OK         bool   `json:"ok,omitempty"`
	Reason     string `json:"reason,omitempty"`

	// screen_info
	Width   int `json:"width,omitempty"`
	Height  int `json:"height,omitempty"`
	OriginX int `json:"origin_x,omitempty"`
	OriginY int `json:"origin_y,omitempty"`

	// monitors / select_monitor
	Monitors []Monitor `json:"monitors,omitempty"`
	Index    int       `json:"index,omitempty"`

	// input
	X       float64 `json:"x,omitempty"`
	Y       float64 `json:"y,omitempty"`
	Button  int     `json:"button,omitempty"`
	Delta   int     `json:"delta,omitempty"`
	Code    string  `json:"code,omitempty"`
	Key     string  `json:"key,omitempty"`
	Repeat  bool    `json:"repeat,omitempty"`
	Text    string  `json:"text,omitempty"`
	Quality string  `json:"quality,omitempty"`

	// stats
	FPS     float64 `json:"fps,omitempty"`
	Bitrate int64   `json:"bitrate,omitempty"`
	RTT     int64   `json:"rtt,omitempty"` // milliseconds
	Frames  uint64  `json:"frames,omitempty"`
}

// Monitor is one display reported by the agent.
type Monitor struct {
	Index   int    `json:"index"`
	X       int    `json:"x"`
	Y       int    `json:"y"`
	Width   int    `json:"width"`
	Height  int    `json:"height"`
	Primary bool   `json:"primary"`
	Name    string `json:"name,omitempty"`
}

// VideoFrame is the metadata that precedes every JPEG frame on the video
// stream.  Wire format: uint32 meta length, JSON metadata, uint32 data length,
// JPEG bytes.
type VideoFrame struct {
	Width     int    `json:"width"`
	Height    int    `json:"height"`
	Timestamp int64  `json:"timestamp"`
	Seq       uint64 `json:"seq"`
	Key       bool   `json:"key"`
	Format    string `json:"format"`
}

// FileHeader starts every file-transfer stream.
type FileHeader struct {
	Type string `json:"type"` // put, get, list
	Path string `json:"path,omitempty"`
	Name string `json:"name,omitempty"`
	Size int64  `json:"size,omitempty"`
}

// FileResult is the response header on a file-transfer stream.
type FileResult struct {
	OK      bool        `json:"ok"`
	Error   string      `json:"error,omitempty"`
	Path    string      `json:"path,omitempty"`
	Name    string      `json:"name,omitempty"`
	Size    int64       `json:"size,omitempty"`
	Entries []FileEntry `json:"entries,omitempty"`
}

// FileEntry is one directory listing item.
type FileEntry struct {
	Name    string `json:"name"`
	Path    string `json:"path"`
	IsDir   bool   `json:"is_dir"`
	Size    int64  `json:"size"`
	ModTime int64  `json:"mod_time"`
}

// ViewerEvent is sent from the viewer backend to the browser over the local
// WebSocket.  Binary WebSocket messages are video frames.
type ViewerEvent struct {
	Type    string          `json:"type"`
	Message string          `json:"message,omitempty"`
	Status  string          `json:"status,omitempty"`
	Data    json.RawMessage `json:"data,omitempty"`
}

// BrowserCommand is sent from the browser to the viewer backend.
type BrowserCommand struct {
	Type     string  `json:"type"`
	Server   string  `json:"server,omitempty"`
	ID       string  `json:"id,omitempty"`
	Password string  `json:"password,omitempty"`
	Path     string  `json:"path,omitempty"`
	X        float64 `json:"x,omitempty"`
	Y        float64 `json:"y,omitempty"`
	Button   int     `json:"button,omitempty"`
	Delta    int     `json:"delta,omitempty"`
	Code     string  `json:"code,omitempty"`
	Key      string  `json:"key,omitempty"`
	Repeat   bool    `json:"repeat,omitempty"`
	Text     string  `json:"text,omitempty"`
	Quality  string  `json:"quality,omitempty"`
	Index    int     `json:"index,omitempty"`
}
