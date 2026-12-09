package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRegisterShare(t *testing.T) {
	mux := http.NewServeMux()
	Register(mux)
	RegisterShare(mux)
	for path, want := range map[string]string{
		"/share/abc":              "/share-static/share.js",
		"/share-static/share.js":  "/info",
		"/share-static/share.css": "#viewer",
		"/share-static/common.js": "export function el(",
	} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), want) {
			t.Errorf("%s: %d", path, rec.Code)
		}
		if rec.Header().Get("Referrer-Policy") != "no-referrer" {
			t.Errorf("%s has no referrer policy", path)
		}
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/share/abc", nil))
	if !strings.Contains(rec.Header().Get("Content-Security-Policy"), "default-src 'none'") {
		t.Error("share page has no content security policy")
	}
}

func TestModulesImportServedFiles(t *testing.T) {
	mux := http.NewServeMux()
	Register(mux)
	RegisterShare(mux)
	for page, script := range map[string]string{"/": "/static/app.js", "/share/abc": "/share-static/share.js"} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, page, nil))
		if !strings.Contains(rec.Body.String(), `<script type="module" src="`+script+`">`) {
			t.Errorf("%s does not load %s as a module", page, script)
		}
		rec = httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, script, nil))
		if !strings.Contains(rec.Body.String(), `from "./common.js"`) {
			t.Errorf("%s does not import common.js", script)
		}
	}
}
