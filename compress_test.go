package main

import (
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/csmith/middleware"

	"g5d.dev/fotomi/web"
)

func TestCompressible(t *testing.T) {
	for _, p := range []string{
		"/", "/auth/login", "/static/app.js", "/static/style.css", "/share-static/share.js", "/share/abc", "/share/abc/info",
		"/api/albums", "/api/albums/1/user/2", "/api/auth/status", "/api/duplicates", "/api/faces/1", "/api/map/markers",
		"/api/oauth/callback", "/api/search/smart", "/api/server/about", "/api/shared-links/1/assets", "/api/sync/ack",
		"/api/timeline/buckets", "/api/trash/empty", "/api/assets", "/api/assets/1", "/api/assets/statistics",
		"/api/assets/1/ocr", "/api/people", "/api/people/1", "/api/people/1/statistics", "/api/users", "/api/users/me",
		"/api/users/1", "/api/users/me/preferences",
	} {
		if !compressible(httptest.NewRequest(http.MethodGet, p, nil)) {
			t.Errorf("%s should be compressed", p)
		}
	}
	for _, p := range []string{
		"/api/socket.io/", "/api/sync/stream", "/api/assets/1/original", "/api/assets/1/thumbnail",
		"/api/assets/1/video/playback", "/api/people/1/thumbnail", "/api/users/1/profile-image",
		"/share/abc/assets/1/download", "/share/abc/assets/1/thumbnail", "/share/abc/assets/1/video",
		"/api/albumsx", "/static", "/healthz",
	} {
		if compressible(httptest.NewRequest(http.MethodGet, p, nil)) {
			t.Errorf("%s should not be compressed", p)
		}
	}
}

func TestCompressWebFiles(t *testing.T) {
	mux := http.NewServeMux()
	web.Register(mux)
	web.RegisterShare(mux)
	handler := middleware.Compress(middleware.WithCompressionCheck(compressible))(mux)
	for _, p := range []string{"/", "/static/app.js", "/static/common.js", "/share/abc", "/share-static/share.js"} {
		plain := httptest.NewRecorder()
		handler.ServeHTTP(plain, httptest.NewRequest(http.MethodGet, p, nil))

		req := httptest.NewRequest(http.MethodGet, p, nil)
		req.Header.Set("Accept-Encoding", "gzip")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || rec.Header().Get("Content-Encoding") != "gzip" {
			t.Fatalf("%s: %d %q", p, rec.Code, rec.Header().Get("Content-Encoding"))
		}
		if rec.Header().Get("Content-Type") != plain.Header().Get("Content-Type") {
			t.Errorf("%s: content type %q, want %q", p, rec.Header().Get("Content-Type"), plain.Header().Get("Content-Type"))
		}
		zr, err := gzip.NewReader(rec.Body)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(zr)
		if err != nil || string(body) != plain.Body.String() {
			t.Errorf("%s: decompressed body differs", p)
		}
	}
}
