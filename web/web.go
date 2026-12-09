package web

import (
	"embed"
	"io/fs"
	"net/http"
)

//go:embed static
var static embed.FS

//go:embed share
var share embed.FS

// common holds modules imported by both the app and the share page.
//
//go:embed common
var common embed.FS

func serveCommonJS(w http.ResponseWriter, r *http.Request) {
	http.ServeFileFS(w, r, common, "common/common.js")
}

func Register(mux *http.ServeMux) {
	sub, _ := fs.Sub(static, "static")
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(sub)))
	mux.HandleFunc("GET /static/common.js", serveCommonJS)
	index := func(w http.ResponseWriter, r *http.Request) {
		http.ServeFileFS(w, r, sub, "index.html")
	}
	mux.HandleFunc("GET /{$}", index)
	// OIDC redirect target; matches the Immich web client's callback path.
	mux.HandleFunc("GET /auth/login", index)
}

// RegisterShare serves the page for viewing shared links, which only uses its own files and the link's endpoints.
func RegisterShare(mux *http.ServeMux) {
	sub, _ := fs.Sub(share, "share")
	files := http.StripPrefix("/share-static/", http.FileServerFS(sub))
	mux.Handle("GET /share-static/", shareHeaders(files))
	mux.Handle("GET /share-static/common.js", shareHeaders(http.HandlerFunc(serveCommonJS)))
	mux.Handle("GET /share/{key}", shareHeaders(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; "+
			"img-src 'self'; media-src 'self'; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
		w.Header().Set("Cache-Control", "no-store")
		http.ServeFileFS(w, r, sub, "share.html")
	})))
}

func shareHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Robots-Tag", "noindex, nofollow")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		next.ServeHTTP(w, r)
	})
}
