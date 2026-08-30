// Package webapp embeds the browser test client (login screen + canvas
// with cubes) and the live status dashboard into the server binary, so a
// single executable serves everything.
package webapp

import (
	"embed"
	"io/fs"
	"net/http"
)

//go:embed static
var embedded embed.FS

// Static returns the embedded static files as an http.FileSystem.
func Static() http.FileSystem {
	sub, err := fs.Sub(embedded, "static")
	if err != nil {
		panic(err)
	}
	return http.FS(sub)
}
