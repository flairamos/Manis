package transport

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"manis/internal/protocol"
)

const (
	maxControlFrame = 1 << 20
	maxVideoFrame   = 32 << 20
)

// WriteJSONFrame writes a 4-byte length-prefixed JSON object.
func WriteJSONFrame(w io.Writer, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if len(b) > maxControlFrame {
		return errors.New("control frame too large")
	}
	var hdr [4]byte
	binary.BigEndian.PutUint32(hdr[:], uint32(len(b)))
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	_, err = w.Write(b)
	return err
}

// ReadJSONFrame reads a 4-byte length-prefixed JSON object.
func ReadJSONFrame(r io.Reader, v any) error {
	var hdr [4]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return err
	}
	n := binary.BigEndian.Uint32(hdr[:])
	if n == 0 || n > maxControlFrame {
		return fmt.Errorf("invalid JSON frame length %d", n)
	}
	b := make([]byte, n)
	if _, err := io.ReadFull(r, b); err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

// WriteVideoFrame writes frame metadata followed by the encoded image.
func WriteVideoFrame(w io.Writer, meta protocol.VideoFrame, data []byte) error {
	mb, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	if len(mb) > maxControlFrame || len(data) > maxVideoFrame {
		return errors.New("video frame too large")
	}
	var hdr [8]byte
	binary.BigEndian.PutUint32(hdr[0:4], uint32(len(mb)))
	binary.BigEndian.PutUint32(hdr[4:8], uint32(len(data)))
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	if _, err := w.Write(mb); err != nil {
		return err
	}
	_, err = w.Write(data)
	return err
}

// ReadVideoFrame reads a video frame from the stream.
func ReadVideoFrame(r io.Reader) (protocol.VideoFrame, []byte, error) {
	var hdr [8]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return protocol.VideoFrame{}, nil, err
	}
	ml := binary.BigEndian.Uint32(hdr[0:4])
	dl := binary.BigEndian.Uint32(hdr[4:8])
	if ml == 0 || ml > maxControlFrame || dl > maxVideoFrame {
		return protocol.VideoFrame{}, nil, fmt.Errorf("invalid video frame lengths meta=%d data=%d", ml, dl)
	}
	mb := make([]byte, ml)
	if _, err := io.ReadFull(r, mb); err != nil {
		return protocol.VideoFrame{}, nil, err
	}
	var meta protocol.VideoFrame
	if err := json.Unmarshal(mb, &meta); err != nil {
		return protocol.VideoFrame{}, nil, err
	}
	data := make([]byte, dl)
	if _, err := io.ReadFull(r, data); err != nil {
		return protocol.VideoFrame{}, nil, err
	}
	return meta, data, nil
}
