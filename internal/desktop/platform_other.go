//go:build !windows

package desktop

import "errors"

func acquireSingleInstance() bool { return true }

func setAutoStart(enabled bool) error {
	return errors.New("autostart is only implemented on Windows")
}

func autoStartEnabled() bool { return false }
