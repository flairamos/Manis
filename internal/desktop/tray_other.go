//go:build !windows

package desktop

func (a *App) runTray() {}
func stopTray()         {}
