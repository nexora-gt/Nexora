package web

import (
	"embed"
	"io/fs"
)

// dist is populated by `npm run build` in this directory.
//
//go:embed all:dist
var dist embed.FS

// FS returns the built frontend files rooted at dist.
func FS() fs.FS {
	sub, err := fs.Sub(dist, "dist")
	if err != nil {
		panic(err)
	}
	return sub
}
