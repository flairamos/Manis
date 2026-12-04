package desktop

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestConfigRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "desktop.json")
	cfg := Config{
		Server:     "wss://example.com/ws",
		STUN:       []string{"stun.example.com:3478"},
		DeviceName: "Test PC",
		FileRoot:   filepath.Join(dir, "files"),
		Quality:    "high",
		AutoStart:  true,
		AutoAccept: true,
	}
	if err := cfg.Save(path); err != nil {
		t.Fatal(err)
	}
	got, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(cfg, got) {
		t.Fatalf("round trip mismatch:\n got %#v\nwant %#v", got, cfg)
	}
}

func TestConfigDefaults(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing.json")
	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server != "" {
		t.Fatalf("server = %q, want empty", cfg.Server)
	}
	if cfg.Quality != "balanced" {
		t.Fatalf("quality = %q, want balanced", cfg.Quality)
	}
	if cfg.DeviceName == "" || cfg.FileRoot == "" {
		t.Fatal("defaults are incomplete")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("LoadConfig must not create the file")
	}
}

func TestValidateServer(t *testing.T) {
	for _, ok := range []string{"", "ws://127.0.0.1:8080/ws", "wss://remote.example.com/ws"} {
		if err := ValidateServer(ok); err != nil {
			t.Errorf("ValidateServer(%q) = %v", ok, err)
		}
	}
	for _, bad := range []string{"http://example.com", "127.0.0.1:8080", "ws:/bad"} {
		if err := ValidateServer(bad); err == nil {
			t.Errorf("ValidateServer(%q) accepted", bad)
		}
	}
}

func TestParseSTUN(t *testing.T) {
	got := ParseSTUN("stun.a:3478, stun.b:3478\nstun.c:3478;")
	want := []string{"stun.a:3478", "stun.b:3478", "stun.c:3478"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ParseSTUN = %#v, want %#v", got, want)
	}
	if s := FormatSTUN(want); s != "stun.a:3478\nstun.b:3478\nstun.c:3478" {
		t.Fatalf("FormatSTUN = %q", s)
	}
}
