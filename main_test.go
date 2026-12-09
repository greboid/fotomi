package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestParseShareHost(t *testing.T) {
	for _, tc := range []struct {
		share, public, want string
		ok                  bool
	}{
		{"", "", "", true},
		{"https://p.example.com", "https://photos.example.com", "p.example.com", true},
		{"https://p.example.com:8443/", "", "p.example.com:8443", true},
		{"https://P.example.com", "https://p.example.com", "", false},
		{"p.example.com", "", "", false},
		{"https://p.example.com/share", "", "", false},
	} {
		got, err := parseShareHost(tc.share, tc.public)
		if got != tc.want || (err == nil) != tc.ok {
			t.Errorf("parseShareHost(%q, %q) = %q, %v", tc.share, tc.public, got, err)
		}
	}
}

func TestRouteShareHost(t *testing.T) {
	handler := func(name string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(name)) })
	}
	h := routeShareHost("p.example.com", handler("main"), handler("share"))
	for host, want := range map[string]string{"p.example.com": "share", "P.EXAMPLE.COM": "share", "photos.example.com": "main"} {
		req := httptest.NewRequest(http.MethodGet, "/api/users/me", nil)
		req.Host = host
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Body.String() != want {
			t.Errorf("%s routed to %s", host, rec.Body.String())
		}
	}
}
