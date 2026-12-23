package webui

import (
	"embed"
	"io/fs"
)

//go:embed static/*
var embeddedFS embed.FS

// StaticFS returns the embedded static web assets rooted at static/.
func StaticFS() fs.FS {
	sub, err := fs.Sub(embeddedFS, "static")
	if err != nil {
		panic(err)
	}
	return sub
}
