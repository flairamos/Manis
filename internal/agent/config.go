package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"

	"manis/internal/protocol"
	"manis/internal/security"
)

// Config is the agent's runtime configuration.
type Config struct {
	DataDir        string
	ServerURL      string
	Name           string
	FixedPassword  string
	AutoAccept     bool
	FPS            int
	JPEGQuality    int
	MaxWidth       int
	FileRoot       string
	UIAddr         string
	NoUI           bool
	STUN           []string
	RegisterSecret string
	LogLevel       string
	LogFile        string
}

type persistedState struct {
	DeviceID          string `json:"device_id"`
	Name              string `json:"name"`
	FixedPasswordHash string `json:"fixed_password_hash,omitempty"`
}

// Status is exposed to the local agent UI.
type Status struct {
	ID               string `json:"id"`
	Name             string `json:"name"`
	DeviceID         string `json:"device_id"`
	TempPassword     string `json:"temp_password"`
	FixedPasswordSet bool   `json:"fixed_password_set"`
	Online           bool   `json:"online"`
	Session          string `json:"session"`
	Phase            string `json:"phase"`
	Server           string `json:"server"`
	Version          string `json:"version"`
}

// DefaultDataDir is the per-user directory for agent state and keys.
func DefaultDataDir() string {
	dir, err := os.UserConfigDir()
	if err != nil || dir == "" {
		dir = "."
	}
	return filepath.Join(dir, "Manis", "agent")
}

func defaultFileRoot() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return filepath.Join(".", "ManisFiles")
	}
	return filepath.Join(home, "Downloads", "Manis")
}

func loadState(path string) (persistedState, error) {
	var st persistedState
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	if err := json.Unmarshal(b, &st); err != nil {
		return st, fmt.Errorf("parse agent state: %w", err)
	}
	return st, nil
}

func saveState(path string, st persistedState) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// New creates an agent from configuration.
func New(cfg Config, log *slog.Logger) (*Agent, error) {
	return newAgent(cfg, log)
}

func newAgent(cfg Config, log *slog.Logger) (*Agent, error) {
	if cfg.DataDir == "" {
		cfg.DataDir = DefaultDataDir()
	}
	if cfg.Name == "" {
		host, _ := os.Hostname()
		if host == "" {
			host = "Windows PC"
		}
		cfg.Name = host
	}
	if cfg.FPS <= 0 {
		cfg.FPS = 15
	}
	if cfg.JPEGQuality <= 0 {
		cfg.JPEGQuality = 55
	}
	if cfg.MaxWidth <= 0 {
		cfg.MaxWidth = 1280
	}
	if cfg.FileRoot == "" {
		cfg.FileRoot = defaultFileRoot()
	}
	if cfg.UIAddr == "" {
		cfg.UIAddr = "127.0.0.1:8787"
	}
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(cfg.FileRoot, 0o755); err != nil {
		return nil, err
	}
	statePath := filepath.Join(cfg.DataDir, "agent.json")
	st, err := loadState(statePath)
	if err != nil {
		return nil, err
	}
	changed := false
	if st.DeviceID == "" {
		st.DeviceID, err = security.NewDeviceID()
		if err != nil {
			return nil, err
		}
		changed = true
	}
	if st.Name == "" {
		st.Name = cfg.Name
		changed = true
	}
	if cfg.FixedPassword != "" {
		st.FixedPasswordHash, err = security.HashPassword(cfg.FixedPassword)
		if err != nil {
			return nil, err
		}
		changed = true
	}
	if changed {
		if err := saveState(statePath, st); err != nil {
			return nil, err
		}
	}
	identity, err := security.LoadOrCreateIdentity(cfg.DataDir)
	if err != nil {
		return nil, err
	}
	temp, err := security.NewTempPassword()
	if err != nil {
		return nil, err
	}
	a := &Agent{
		cfg:       cfg,
		log:       log,
		state:     st,
		statePath: statePath,
		identity:  identity,
		temp:      temp,
		limiter:   newLoginLimiter(),
		stop:      make(chan struct{}),
	}
	return a, nil
}

func (a *Agent) status() Status {
	a.mu.Lock()
	defer a.mu.Unlock()
	session := ""
	phase := ""
	if a.session != nil {
		session = a.session.viewerName
		phase = a.session.getPhase()
	}
	return Status{
		ID: a.id, Name: a.state.Name, DeviceID: a.state.DeviceID,
		TempPassword: a.temp, FixedPasswordSet: a.state.FixedPasswordHash != "",
		Online: a.online, Session: session, Phase: phase, Server: a.cfg.ServerURL,
		Version: protocol.Version,
	}
}

// SetFixedPassword updates the persisted fixed password. An empty string
// disables the fixed password.
func (a *Agent) SetFixedPassword(password string) error {
	return a.setFixedPassword(password)
}

func (a *Agent) setFixedPassword(password string) error {
	var hash string
	var err error
	if password != "" {
		hash, err = security.HashPassword(password)
		if err != nil {
			return err
		}
	}
	a.mu.Lock()
	a.state.FixedPasswordHash = hash
	st := a.state
	a.mu.Unlock()
	return saveState(a.statePath, st)
}

func (a *Agent) regenerateTemp() (string, error) {
	p, err := security.NewTempPassword()
	if err != nil {
		return "", err
	}
	a.mu.Lock()
	a.temp = p
	a.mu.Unlock()
	return p, nil
}

func (a *Agent) verifyPassword(password string) bool {
	a.mu.Lock()
	temp := a.temp
	hash := a.state.FixedPasswordHash
	a.mu.Unlock()
	if subtleCompare(temp, password) {
		return true
	}
	if hash != "" && security.VerifyPassword(hash, password) == nil {
		return true
	}
	return false
}

func subtleCompare(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	var v byte
	for i := 0; i < len(a); i++ {
		v |= a[i] ^ b[i]
	}
	return v == 0
}
