package desktop

import (
	"embed"
	"io/fs"
	"net/http"
)

//go:embed web
var shellFS embed.FS

//go:embed web/settings
var settingsFS embed.FS

//go:embed manis.ico
var trayIcon []byte

func shellHandler() http.Handler {
	sub, err := fs.Sub(shellFS, "web")
	if err != nil {
		panic(err)
	}
	return http.FileServer(http.FS(sub))
}

func settingsHandler() http.Handler {
	sub, err := fs.Sub(settingsFS, "web/settings")
	if err != nil {
		panic(err)
	}
	return http.FileServer(http.FS(sub))
}
