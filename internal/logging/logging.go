// Package logging provides a small size-rotating log writer.
package logging

import (
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// RotatingWriter rotates a log file when it reaches maxSize.
type RotatingWriter struct {
	path    string
	maxSize int64
	backups int

	mu   sync.Mutex
	file *os.File
	size int64
}

func NewRotatingWriter(path string, maxSize int64, backups int) (*RotatingWriter, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	w := &RotatingWriter{path: path, maxSize: maxSize, backups: backups}
	if err := w.open(); err != nil {
		return nil, err
	}
	return w, nil
}

func (w *RotatingWriter) open() error {
	f, err := os.OpenFile(w.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return err
	}
	w.file = f
	w.size = st.Size()
	return nil
}

func (w *RotatingWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.file == nil {
		if err := w.open(); err != nil {
			return 0, err
		}
	}
	if w.size+int64(len(p)) > w.maxSize {
		w.rotate()
	}
	n, err := w.file.Write(p)
	w.size += int64(n)
	return n, err
}

func (w *RotatingWriter) rotate() {
	_ = w.file.Close()
	w.file = nil
	for i := w.backups - 1; i >= 1; i-- {
		_ = os.Rename(fmt.Sprintf("%s.%d", w.path, i), fmt.Sprintf("%s.%d", w.path, i+1))
	}
	_ = os.Rename(w.path, w.path+".1")
	_ = w.open()
}

func (w *RotatingWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.file != nil {
		err := w.file.Close()
		w.file = nil
		return err
	}
	return nil
}

// New creates a logger writing to stderr and (optionally) a rotating file.
func New(level, logPath string) (*slog.Logger, func() error, error) {
	return newLogger(level, logPath, true)
}

// NewFile creates a logger that only writes to the rotating file.  GUI
// applications built with -H windowsgui have no usable stderr.
func NewFile(level, logPath string) (*slog.Logger, func() error, error) {
	return newLogger(level, logPath, false)
}

func newLogger(level, logPath string, withStderr bool) (*slog.Logger, func() error, error) {
	lvl := slog.LevelInfo
	switch strings.ToLower(level) {
	case "debug":
		lvl = slog.LevelDebug
	case "warn", "warning":
		lvl = slog.LevelWarn
	case "error":
		lvl = slog.LevelError
	}
	var writers []io.Writer
	if withStderr {
		writers = append(writers, os.Stderr)
	}
	var rot *RotatingWriter
	if logPath != "" {
		var err error
		rot, err = NewRotatingWriter(logPath, 10<<20, 5)
		if err != nil {
			return nil, nil, err
		}
		writers = append(writers, rot)
	}
	if len(writers) == 0 {
		writers = append(writers, io.Discard)
	}
	h := slog.NewTextHandler(io.MultiWriter(writers...), &slog.HandlerOptions{Level: lvl})
	log := slog.New(h)
	closeFn := func() error {
		if rot != nil {
			return rot.Close()
		}
		return nil
	}
	return log, closeFn, nil
}
