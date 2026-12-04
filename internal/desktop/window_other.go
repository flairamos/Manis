//go:build !windows

package desktop

import "errors"

func createDesktopWindow(url string) (desktopWindow, error) {
	return nil, errors.New("the desktop window is only implemented on Windows")
}

func openExternalBrowser(url string) {}

func focusExistingWindow() {}
