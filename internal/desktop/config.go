package desktop

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Config is the desktop application configuration, persisted as JSON.
type Config struct {
	Server     string   `json:"server"`
	STUN       []string `json:"stun"`
	DeviceName string   `json:"device_name"`
	FileRoot   string   `json:"file_root"`
	Quality    string   `json:"quality"`
	AutoStart  bool     `json:"auto_start"`
	AutoAccept bool     `json:"auto_accept"`
}

// DefaultSTUN is shown in the settings UI; an empty list makes the transport
// use its built-in public STUN servers.
var DefaultSTUN = []string{
	"stun.cloudflare.com:3478",
	"stun.l.google.com:19302",
	"stun.qq.com:3478",
	"stun.miwifi.com:3478",
	"stun.chat.bilibili.com:3478",
}

func configDir() string {
	dir, err := os.UserConfigDir()
	if err != nil || dir == "" {
		dir = "."
	}
	return filepath.Join(dir, "Manis")
}

// ConfigPath is the default location of desktop.json.
func ConfigPath() string { return filepath.Join(configDir(), "desktop.json") }

// DefaultFileRoot is the default shared folder for file transfer.
func DefaultFileRoot() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return filepath.Join(".", "ManisFiles")
	}
	return filepath.Join(home, "Downloads", "Manis")
}

func defaultConfig() Config {
	name, _ := os.Hostname()
	if name == "" {
		name = "Windows PC"
	}
	return Config{
		Server:     "",
		DeviceName: name,
		FileRoot:   DefaultFileRoot(),
		Quality:    "balanced",
	}
}

// LoadConfig reads desktop.json, returning defaults when it does not exist.
func LoadConfig(path string) (Config, error) {
	cfg := defaultConfig()
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return cfg, nil
	}
	if err != nil {
		return cfg, err
	}
	if err := json.Unmarshal(b, &cfg); err != nil {
		return cfg, fmt.Errorf("parse %s: %w", path, err)
	}
	cfg.Server = strings.TrimSpace(cfg.Server)
	if cfg.Quality != "smooth" && cfg.Quality != "balanced" && cfg.Quality != "high" {
		cfg.Quality = "balanced"
	}
	if cfg.DeviceName == "" {
		cfg.DeviceName = defaultConfig().DeviceName
	}
	if cfg.FileRoot == "" {
		cfg.FileRoot = DefaultFileRoot()
	}
	return cfg, nil
}

// Save writes the configuration atomically.
func (c Config) Save(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// ValidateServer accepts empty or ws:// / wss:// URLs.
func ValidateServer(server string) error {
	server = strings.TrimSpace(server)
	if server == "" {
		return nil
	}
	if !strings.HasPrefix(server, "ws://") && !strings.HasPrefix(server, "wss://") {
		return errors.New("信令服务器地址必须以 ws:// 或 wss:// 开头")
	}
	return nil
}

// ParseSTUN splits a comma or newline separated STUN list.
func ParseSTUN(s string) []string {
	var out []string
	for _, part := range strings.FieldsFunc(s, func(r rune) bool {
		return r == ',' || r == '\n' || r == ';'
	}) {
		part = strings.TrimSpace(part)
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}

// FormatSTUN joins the list for the settings textarea.
func FormatSTUN(list []string) string {
	if len(list) == 0 {
		return ""
	}
	return strings.Join(list, "\n")
}
