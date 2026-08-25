//go:build !dev

package dashql

import (
	"embed"
	"io/fs"
	"net/http"
	"strings"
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
	return filesOnly{http.FS(sub)}
}

// filesOnly is the production view of the bundle: no directory listings
// (http.FileServer renders one for any directory without an index.html) and
// no source maps (the build emits main.js.map for local debugging; it is the
// whole frontend source and has no business being served publicly). The dev
// build (staticfs_dev.go) serves the directory as is.
type filesOnly struct{ fs http.FileSystem }

func (f filesOnly) Open(name string) (http.File, error) {
	if strings.HasSuffix(name, ".map") {
		return nil, fs.ErrNotExist
	}
	file, err := f.fs.Open(name)
	if err != nil {
		return nil, err
	}
	fi, err := file.Stat()
	if err != nil {
		file.Close()
		return nil, err
	}
	if fi.IsDir() {
		file.Close()
		return nil, fs.ErrNotExist
	}
	return file, nil
}
