// Package web holds the dashboard, built into the program.
package web

import (
	"embed"
	"io/fs"
)

//go:embed site
var files embed.FS

// Site is the dashboard's files.
func Site() fs.FS {
	s, err := fs.Sub(files, "site")
	if err != nil {
		panic(err)
	}
	return s
}
