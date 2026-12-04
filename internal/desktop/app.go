// Package desktop implements the Manis v2 desktop application: one process
// that can both share this computer and control another one.
package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"manis/internal/agent"
	"manis/internal/protocol"
	"manis/internal/viewer"
)

type qualityPreset struct {
	FPS      int
	Quality  int
	MaxWidth int
}

func presetFor(name string) qualityPreset {
	switch name {
	case "smooth":
		return qualityPreset{FPS: 10, Quality: 35, MaxWidth: 1024}
	case "high":
		return qualityPreset{FPS: 20, Quality: 75, MaxWidth: 1600}
	default:
		return qualityPreset{FPS: 15, Quality: 55, MaxWidth: 1280}
	}
}

type services struct {
	ag     *agent.Agent
	vw     *viewer.Viewer
	agH    http.Handler
	vwH    http.Handler
	cancel context.CancelFunc
}

// App is the desktop application.
type App struct {
	cfgPath string
	log     *slog.Logger

	mu   sync.RWMutex
	cfg  Config
	svc  *services
	addr string
	srv  *http.Server

	win      desktopWindow
	quitting chan struct{}
	quitOnce sync.Once
}

// New creates the desktop app and loads its configuration.
func New(log *slog.Logger) (*App, error) {
	if log == nil {
		log = slog.Default()
	}
	path := ConfigPath()
	cfg, err := LoadConfig(path)
	if err != nil {
		log.Warn("cannot read desktop config, using defaults", "err", err)
		cfg = defaultConfig()
	}
	a := &App{
		cfgPath: path, cfg: cfg, log: log,
		quitting: make(chan struct{}),
	}
	if err := a.buildServices(); err != nil {
		return nil, err
	}
	return a, nil
}

// Run starts the local UI, services, window and tray until the app exits.
func (a *App) Run(ctx context.Context) error {
	if !acquireSingleInstance() {
		focusExistingWindow()
		return nil
	}

	ln, err := net.Listen("tcp", "127.0.0.1:8790")
	if err != nil {
		// A fixed port keeps the browser storage (recent connections) stable;
		// fall back to an ephemeral one if it is taken.
		ln, err = net.Listen("tcp", "127.0.0.1:0")
	}
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	a.addr = ln.Addr().String()
	a.srv = &http.Server{
		Handler:           a.routes(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		if err := a.srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			a.log.Warn("desktop UI stopped", "err", err)
		}
	}()
	url := "http://" + a.addr + "/"
	a.log.Info("desktop UI listening", "url", url)

	a.startServices()

	win, err := createDesktopWindow(url)
	if err != nil {
		a.log.Warn("cannot create WebView2 window, opening the browser", "err", err)
		openExternalBrowser(url)
		win = newBrowserFallbackWindow(url)
	}
	a.win = win

	go a.runTray()

	go func() {
		<-ctx.Done()
		a.Quit()
	}()

	win.Run()
	a.shutdown()
	return nil
}

func (a *App) shutdown() {
	a.Quit()
	a.mu.Lock()
	srv := a.srv
	a.mu.Unlock()
	if srv != nil {
		sctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}
}

// Quit stops the services, tray and window. It is safe to call repeatedly.
func (a *App) Quit() {
	a.quitOnce.Do(func() {
		close(a.quitting)
		stopTray()
		a.stopServices()
		if a.win != nil {
			a.win.Terminate()
		}
	})
}

func (a *App) buildServices() error {
	cfg := a.cfg
	q := presetFor(cfg.Quality)
	ag, err := agent.New(agent.Config{
		DataDir:     filepath.Join(configDir(), "agent"),
		ServerURL:   cfg.Server,
		Name:        cfg.DeviceName,
		AutoAccept:  cfg.AutoAccept,
		FPS:         q.FPS,
		JPEGQuality: q.Quality,
		MaxWidth:    q.MaxWidth,
		FileRoot:    cfg.FileRoot,
		NoUI:        true,
		STUN:        cfg.STUN,
		LogLevel:    "info",
	}, a.log)
	if err != nil {
		return fmt.Errorf("agent: %w", err)
	}
	vw, err := viewer.New(viewer.Config{
		ServerURL: cfg.Server,
		STUN:      cfg.STUN,
		NoUI:      true,
		NoOpen:    true,
	}, a.log)
	if err != nil {
		return fmt.Errorf("viewer: %w", err)
	}
	a.mu.Lock()
	a.svc = &services{ag: ag, vw: vw, agH: ag.Handler(), vwH: vw.Handler()}
	a.mu.Unlock()
	return nil
}

func (a *App) startServices() {
	a.mu.RLock()
	svc := a.svc
	server := a.cfg.Server
	a.mu.RUnlock()
	if svc == nil || strings.TrimSpace(server) == "" {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	svc.cancel = cancel
	go func() {
		if err := svc.ag.Run(ctx); err != nil && ctx.Err() == nil {
			a.log.Warn("agent stopped", "err", err)
		}
	}()
	a.log.Info("services started", "server", server)
}

func (a *App) stopServices() {
	a.mu.Lock()
	svc := a.svc
	a.mu.Unlock()
	if svc == nil {
		return
	}
	if svc.cancel != nil {
		svc.cancel()
	}
	svc.ag.Stop()
	svc.vw.Stop()
}

func (a *App) restartServices() {
	a.stopServices()
	if err := a.buildServices(); err != nil {
		a.log.Error("cannot rebuild services", "err", err)
		return
	}
	a.startServices()
}

// Settings returns the public part of the configuration.
func (a *App) Settings() map[string]any {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return map[string]any{
		"server":      a.cfg.Server,
		"stun":        FormatSTUN(a.cfg.STUN),
		"device_name": a.cfg.DeviceName,
		"file_root":   a.cfg.FileRoot,
		"quality":     a.cfg.Quality,
		"auto_start":  autoStartEnabled(),
		"auto_accept": a.cfg.AutoAccept,
		"version":     protocol.Version,
		"configured":  strings.TrimSpace(a.cfg.Server) != "",
		"data_dir":    configDir(),
	}
}

type settingsRequest struct {
	Server        string `json:"server"`
	STUN          string `json:"stun"`
	DeviceName    string `json:"device_name"`
	FileRoot      string `json:"file_root"`
	Quality       string `json:"quality"`
	AutoStart     bool   `json:"auto_start"`
	AutoAccept    bool   `json:"auto_accept"`
	FixedPassword string `json:"fixed_password"`
}

func (a *App) updateSettings(req settingsRequest) error {
	req.Server = strings.TrimSpace(req.Server)
	if err := ValidateServer(req.Server); err != nil {
		return err
	}
	if req.Quality != "smooth" && req.Quality != "balanced" && req.Quality != "high" {
		req.Quality = "balanced"
	}
	if strings.TrimSpace(req.DeviceName) == "" {
		return errors.New("设备名称不能为空")
	}
	if strings.TrimSpace(req.FileRoot) == "" {
		req.FileRoot = DefaultFileRoot()
	}

	a.mu.Lock()
	old := a.cfg
	a.cfg = Config{
		Server:     req.Server,
		STUN:       ParseSTUN(req.STUN),
		DeviceName: strings.TrimSpace(req.DeviceName),
		FileRoot:   strings.TrimSpace(req.FileRoot),
		Quality:    req.Quality,
		AutoStart:  req.AutoStart,
		AutoAccept: req.AutoAccept,
	}
	cfg := a.cfg
	svc := a.svc
	a.mu.Unlock()

	if err := cfg.Save(a.cfgPath); err != nil {
		return fmt.Errorf("保存配置失败: %w", err)
	}
	if err := setAutoStart(cfg.AutoStart); err != nil {
		a.log.Warn("cannot update autostart", "err", err)
	}
	if req.FixedPassword != "" && svc != nil {
		if err := svc.ag.SetFixedPassword(req.FixedPassword); err != nil {
			return fmt.Errorf("保存固定密码失败: %w", err)
		}
	}

	needRestart := old.Server != cfg.Server || old.DeviceName != cfg.DeviceName ||
		old.FileRoot != cfg.FileRoot || old.Quality != cfg.Quality ||
		old.AutoAccept != cfg.AutoAccept || !sameStrings(old.STUN, cfg.STUN)
	if needRestart {
		a.restartServices()
	}
	return nil
}

func sameStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func (a *App) routes() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/agent/", http.StripPrefix("/agent", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.mu.RLock()
		h := a.svc.agH
		a.mu.RUnlock()
		h.ServeHTTP(w, r)
	})))
	mux.Handle("/viewer/", http.StripPrefix("/viewer", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.mu.RLock()
		h := a.svc.vwH
		a.mu.RUnlock()
		h.ServeHTTP(w, r)
	})))
	mux.HandleFunc("/api/settings", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			writeJSON(w, a.Settings())
		case http.MethodPost:
			var req settingsRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if err := a.updateSettings(req); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			writeJSON(w, map[string]any{"ok": true, "message": "设置已保存"})
		default:
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}
	})
	mux.HandleFunc("/api/health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"ok": true, "version": protocol.Version})
	})
	mux.HandleFunc("/api/app/quit", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"ok": true})
		go a.Quit()
	})
	mux.Handle("/settings/", http.StripPrefix("/settings", settingsHandler()))
	mux.Handle("/", shellHandler())
	return mux
}

// showWindow brings the main window to the front.
func (a *App) showWindow() {
	if a.win != nil {
		a.win.Show()
	}
}

func (a *App) showTab(tab string) {
	a.showWindow()
	if a.win != nil {
		a.win.Eval("window.setTab && window.setTab(" + jsString(tab) + ")")
	}
}

func jsString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func (a *App) fallbackURL() string { return "http://" + a.addr + "/" }

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(v)
}

// desktopWindow abstracts the native window for the tray and single-instance
// code. The Windows implementation uses WebView2.
type desktopWindow interface {
	Run()
	Show()
	Hide()
	Eval(string)
	Terminate()
}

// browserFallbackWindow keeps the app alive with the system browser when
// WebView2 is unavailable.
type browserFallbackWindow struct{ url string }

func newBrowserFallbackWindow(url string) desktopWindow { return &browserFallbackWindow{url: url} }

func (b *browserFallbackWindow) Run() {
	select {}
}
func (b *browserFallbackWindow) Show()       { openExternalBrowser(b.url) }
func (b *browserFallbackWindow) Hide()       {}
func (b *browserFallbackWindow) Eval(string) {}
func (b *browserFallbackWindow) Terminate()  { os.Exit(0) }
