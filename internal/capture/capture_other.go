//go:build !windows

package capture

import "errors"

var errUnsupported = errors.New("screen capture is only implemented on Windows")

type Options struct {
	Quality  int
	MaxWidth int
}

type Frame struct {
	JPEG    []byte
	Width   int
	Height  int
	Changed bool
}

type Capturer struct{}

func EnableDPIAwareness()                          {}
func New() (*Capturer, error)                      { return nil, errUnsupported }
func (c *Capturer) ScreenInfo() (x, y, w, h int)   { return 0, 0, 0, 0 }
func (c *Capturer) Capture(Options) (Frame, error) { return Frame{}, errUnsupported }
func (c *Capturer) Close() error                   { return nil }
