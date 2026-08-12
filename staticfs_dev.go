//go:build dev

package dashql

import "net/http"

func StaticFS() http.FileSystem { return http.Dir("frontend/dist") }
