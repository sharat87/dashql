//go:build !dev

package dashql

import (
	"embed"
	"io/fs"
	"net/http"
)

//go:embed all:frontend/dist
var distFS embed.FS

func StaticFS() http.FileSystem {
	// embed keeps the "frontend/dist/" prefix; strip it so lookups match
	// the dev http.Dir("frontend/dist") behavior.
	sub, err := fs.Sub(distFS, "frontend/dist")
	if err != nil {
		panic(err)
	}
	return http.FS(sub)
}
