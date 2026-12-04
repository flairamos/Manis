//go:build !windows

package clipboard

import "errors"

var errUnsupported = errors.New("clipboard is only implemented on Windows")

func ReadText() (string, error) { return "", errUnsupported }
func WriteText(string) error    { return errUnsupported }
func SequenceNumber() uint32    { return 0 }
