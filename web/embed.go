package web

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var distFS embed.FS

// DistFS returns the embedded web/dist filesystem.
func DistFS() (fs.FS, error) {
	return fs.Sub(distFS, "dist")
}

// HasBuiltIndex reports whether web/dist/index.html is present in the embed.
func HasBuiltIndex() bool {
	_, err := distFS.ReadFile("dist/index.html")
	return err == nil
}
