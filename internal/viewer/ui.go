package viewer

import (
	"embed"
	"io/fs"
)

//go:embed web
var viewerWeb embed.FS

func mustSub(f embed.FS, dir string) fs.FS {
	sub, err := fs.Sub(f, dir)
	if err != nil {
		panic(err)
	}
	return sub
}
