//go:build embedpanel

// Package web holds the built panel when passifyd is built with
// -tags embedpanel (after `npm run build`), so a release is one file.
package web

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var dist embed.FS

// Panel is the built panel, or nil.
func Panel() fs.FS {
	sub, err := fs.Sub(dist, "dist")
	if err != nil {
		return nil
	}
	return sub
}
