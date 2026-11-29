// Package web embeds the built client.
package web

import (
	"embed"
	"fmt"
	"io/fs"
)

// The .gitkeep file keeps the package buildable before the client is built.
//
//go:embed all:dist
var dist embed.FS

// Site returns the built files of one site: "create" or "public".
func Site(name string) (fs.FS, error) {
	site, err := fs.Sub(dist, "dist/"+name)
	if err != nil {
		return nil, err
	}
	if _, err := fs.Stat(site, "index.html"); err != nil {
		return nil, fmt.Errorf("client %q is not built: run \"make web\" and rebuild", name)
	}
	return site, nil
}
