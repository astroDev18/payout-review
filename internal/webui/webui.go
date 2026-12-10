// Package webui serves the product UI, built from web/ into dist/ by `npm run build`, at /app/.
// Any path that isn't a file gets index.html, so the app's own routes work on reload.
package webui

import (
	"embed"
	"io/fs"
	"net/http"
	"strings"
)

// all: keeps dist/.gitkeep, so the package builds before the UI has been built once.
//
//go:embed all:dist
var dist embed.FS

func Handler() http.Handler {
	files, err := fs.Sub(dist, "dist")
	if err != nil {
		panic(err) // The embedded directory is part of the binary; missing means a broken build.
	}
	index, err := fs.ReadFile(files, "index.html")
	if err != nil {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "The UI isn't built into this binary. Run `npm run build` in web/ and rebuild.", http.StatusNotFound)
		})
	}
	static := http.StripPrefix("/app/", http.FileServerFS(files))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/app/")
		if path != "" && !strings.HasSuffix(path, "/") {
			if _, err := fs.Stat(files, path); err == nil {
				// Built assets have content hashes in their names, so they can be cached for good.
				if strings.HasPrefix(path, "assets/") {
					w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
				}
				static.ServeHTTP(w, r)
				return
			}
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache") // A new deploy is picked up on the next load.
		_, _ = w.Write(index)
	})
}

// Landing serves the public front page, built from web/landing.html, at the bare host. Without
// it in the build, the bare host opens the app as before.
func Landing() http.Handler {
	files, err := fs.Sub(dist, "dist")
	if err != nil {
		panic(err)
	}
	page, err := fs.ReadFile(files, "landing.html")
	if err != nil {
		return http.RedirectHandler("/app/", http.StatusFound)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = w.Write(page)
	})
}
