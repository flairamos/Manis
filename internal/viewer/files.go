package viewer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strconv"
	"time"

	"github.com/quic-go/quic-go"
	"manis/internal/protocol"
	"manis/internal/transport"
)

func (v *Viewer) handleFileList(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	s := v.currentSession()
	if s == nil {
		http.Error(w, errNoSession.Error(), http.StatusConflict)
		return
	}
	var body struct {
		Path string `json:"path"`
	}
	if err := decodeJSON(r, &body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	res, err := s.listFiles(body.Path)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	writeJSON(w, res)
}

func (v *Viewer) handleFileUpload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	s := v.currentSession()
	if s == nil {
		http.Error(w, errNoSession.Error(), http.StatusConflict)
		return
	}
	path := r.URL.Query().Get("path")
	if path == "" {
		http.Error(w, "path is required", http.StatusBadRequest)
		return
	}
	size := r.ContentLength
	if size <= 0 {
		http.Error(w, "Content-Length is required", http.StatusLengthRequired)
		return
	}
	progress := func(sent, total int64) {
		v.event("file_progress", "", "", map[string]any{
			"direction": "upload", "name": path, "sent": sent, "total": total,
		})
	}
	if err := s.uploadFile(r.Context(), path, size, r.Body, progress); err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}

func (v *Viewer) handleFileDownload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	s := v.currentSession()
	if s == nil {
		http.Error(w, errNoSession.Error(), http.StatusConflict)
		return
	}
	path := r.URL.Query().Get("path")
	if path == "" {
		http.Error(w, "path is required", http.StatusBadRequest)
		return
	}
	res, stream, err := s.openDownload(r.Context(), path)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer stream.Close()
	w.Header().Set("Content-Type", "application/octet-stream")
	if res.Name != "" {
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": res.Name}))
	}
	w.Header().Set("Content-Length", strconv.FormatInt(res.Size, 10))
	w.Header().Set("X-Manis-Size", strconv.FormatInt(res.Size, 10))
	sent := int64(0)
	last := time.Now()
	buf := make([]byte, 128<<10)
	for {
		n, err := stream.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return
			}
			sent += int64(n)
			if time.Since(last) > 300*time.Millisecond {
				v.event("file_progress", "", "", map[string]any{
					"direction": "download", "name": path, "sent": sent, "total": res.Size,
				})
				last = time.Now()
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return
		}
	}
	v.event("file_progress", "", "", map[string]any{
		"direction": "download", "name": path, "sent": sent, "total": res.Size, "done": true,
	})
}

func (s *viewerSession) listFiles(path string) (protocol.FileResult, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	stream, err := s.conn.OpenStreamSync(ctx)
	if err != nil {
		return protocol.FileResult{}, err
	}
	defer stream.Close()
	if err := transport.WriteJSONFrame(stream, protocol.FileHeader{Type: "list", Path: path}); err != nil {
		return protocol.FileResult{}, err
	}
	_ = stream.SetReadDeadline(time.Now().Add(30 * time.Second))
	var res protocol.FileResult
	if err := transport.ReadJSONFrame(stream, &res); err != nil {
		return protocol.FileResult{}, err
	}
	if !res.OK {
		return res, errors.New(res.Error)
	}
	return res, nil
}

func (s *viewerSession) uploadFile(ctx context.Context, path string, size int64, r io.Reader, progress func(int64, int64)) error {
	stream, err := s.conn.OpenStreamSync(ctx)
	if err != nil {
		return err
	}
	defer stream.Close()
	if err := transport.WriteJSONFrame(stream, protocol.FileHeader{Type: "put", Path: path, Size: size}); err != nil {
		return err
	}
	_ = stream.SetWriteDeadline(time.Now().Add(2 * time.Hour))
	sent := int64(0)
	buf := make([]byte, 128<<10)
	last := time.Now()
	for {
		n, rerr := r.Read(buf)
		if n > 0 {
			if _, werr := stream.Write(buf[:n]); werr != nil {
				return werr
			}
			sent += int64(n)
			if progress != nil && time.Since(last) > 250*time.Millisecond {
				progress(sent, size)
				last = time.Now()
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return rerr
		}
	}
	if sent != size {
		return fmt.Errorf("upload size mismatch: sent %d of %d", sent, size)
	}
	if err := stream.Close(); err != nil {
		return err
	}
	// The agent responds after the stream's write side is closed.  A new
	// read deadline covers the final checksum/rename work.
	_ = stream.SetReadDeadline(time.Now().Add(30 * time.Second))
	var res protocol.FileResult
	if err := transport.ReadJSONFrame(stream, &res); err != nil {
		return err
	}
	if !res.OK {
		return errors.New(res.Error)
	}
	if progress != nil {
		progress(sent, size)
	}
	return nil
}

func (s *viewerSession) openDownload(ctx context.Context, path string) (protocol.FileResult, *quic.Stream, error) {
	stream, err := s.conn.OpenStreamSync(ctx)
	if err != nil {
		return protocol.FileResult{}, nil, err
	}
	if err := transport.WriteJSONFrame(stream, protocol.FileHeader{Type: "get", Path: path}); err != nil {
		stream.Close()
		return protocol.FileResult{}, nil, err
	}
	_ = stream.SetReadDeadline(time.Now().Add(30 * time.Second))
	var res protocol.FileResult
	if err := transport.ReadJSONFrame(stream, &res); err != nil {
		stream.Close()
		return protocol.FileResult{}, nil, err
	}
	if !res.OK {
		stream.Close()
		return res, nil, errors.New(res.Error)
	}
	_ = stream.SetReadDeadline(time.Now().Add(2 * time.Hour))
	return res, stream, nil
}
