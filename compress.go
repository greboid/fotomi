package main

import (
	"net/http"
	"path"
	"strings"
)

// compressedPrefixes are route groups whose responses are all pages, scripts, styles or JSON.
var compressedPrefixes = []string{
	"/static/",
	"/share-static/",
	"/api/albums",
	"/api/auth",
	"/api/duplicates",
	"/api/faces",
	"/api/map",
	"/api/oauth",
	"/api/search",
	"/api/server",
	"/api/shared-links",
	"/api/sync/ack",
	"/api/timeline",
	"/api/trash",
}

// compressedPatterns are path.Match patterns for the text responses in groups that also serve media.
var compressedPatterns = []string{
	"/",
	"/auth/login",
	"/share/*",
	"/share/*/info",
	"/api/assets",
	"/api/assets/*",
	"/api/assets/*/ocr",
	"/api/people",
	"/api/people/*",
	"/api/people/*/statistics",
	"/api/users",
	"/api/users/*",
	"/api/users/me/*",
}

// compressible reports whether a response may be gzipped. Anything not listed is left alone, as gzip breaks
// range requests for media and the socket.io and sync stream endpoints, and gains nothing on images or video.
func compressible(r *http.Request) bool {
	p := r.URL.Path
	for _, prefix := range compressedPrefixes {
		if rest, ok := strings.CutPrefix(p, prefix); ok && (rest == "" || strings.HasSuffix(prefix, "/") || rest[0] == '/') {
			return true
		}
	}
	for _, pattern := range compressedPatterns {
		if ok, _ := path.Match(pattern, p); ok {
			return true
		}
	}
	return false
}
