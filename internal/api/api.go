package api

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"time"
	"uuid"

	"g5d.dev/fotomi/internal/analysis"
	"g5d.dev/fotomi/internal/geocode"
	"g5d.dev/fotomi/internal/library"
	"g5d.dev/fotomi/internal/socketio"
	"g5d.dev/fotomi/internal/store"
)

const jsonTime = "2006-01-02T15:04:05.000Z"

type Config struct {
	// Reported to clients as "major.minor.patch".
	ImmichVersion string
	DataDir       string
	// Zero disables the limit.
	MaxUploadBytes int64
	// If empty, derived from each request.
	PublicURL string
	// ShareURL is the base URL of shared links. If empty, links use the URL the client connected to.
	ShareURL string
	OIDC     OIDCConfig
	// MapLightStyle and MapDarkStyle are MapLibre style URLs. The map is disabled unless both are set.
	MapLightStyle string
	MapDarkStyle  string
	// nil disables reverse geocoding.
	Geocoder Geocoder
}

type Geocoder interface {
	Ready() bool
	Lookup(lat, lon float64) (geocode.Place, bool)
	// Notify asks for assets with new coordinates to be geocoded.
	Notify()
}

type Server struct {
	store   *store.Store
	library *library.Library
	// nil if machine learning is disabled.
	analysis *analysis.Analyser
	config   Config
	version  version
	oidc     *oidcClient
	sockets  *socketio.Server
}

func New(s *store.Store, l *library.Library, a *analysis.Analyser, config Config) (*Server, error) {
	v, err := parseVersion(config.ImmichVersion)
	if err != nil {
		return nil, err
	}
	if config.OIDC.Issuer == "" || config.OIDC.ClientID == "" {
		return nil, errors.New("an OIDC issuer and client ID are required")
	}
	srv := &Server{store: s, library: l, analysis: a, config: config, version: v, oidc: &oidcClient{config: config.OIDC}}
	srv.sockets = &socketio.Server{Authenticate: srv.socketIdentity, OnConnect: srv.socketConnected}
	if u, err := url.Parse(config.PublicURL); err == nil && u.Host != "" {
		srv.sockets.OriginPatterns = []string{u.Host}
	}
	l.OnReady(srv.assetReady)
	return srv, nil
}

func (s *Server) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /.well-known/immich", s.wellKnown)

	mux.HandleFunc("GET /api/server/ping", s.ping)
	mux.HandleFunc("GET /api/server/version", s.serverVersion)
	mux.HandleFunc("GET /api/server/version-history", s.versionHistory)
	mux.HandleFunc("GET /api/server/features", s.serverFeatures)
	mux.HandleFunc("GET /api/server/config", s.serverConfig)
	mux.HandleFunc("GET /api/server/media-types", s.mediaTypes)
	mux.HandleFunc("GET /api/public/config", s.publicConfig)
	mux.HandleFunc("GET /api/server/theme", s.theme)
	mux.Handle("GET /api/server/about", s.authenticated(s.about))
	mux.Handle("GET /api/server/storage", s.authenticated(s.storage))
	mux.Handle("GET /api/server/license", s.authenticated(s.notFound))
	mux.Handle("GET /api/server/analysis", s.authenticated(s.analysisStatus))

	mux.HandleFunc("POST /api/auth/login", s.passwordLoginDisabled)
	mux.HandleFunc("POST /api/oauth/authorize", s.oauthAuthorize)
	mux.HandleFunc("POST /api/oauth/callback", s.oauthCallback)
	mux.HandleFunc("GET /api/oauth/mobile-redirect", s.oauthMobileRedirect)
	mux.Handle("POST /api/auth/logout", s.authenticated(s.logout))
	mux.Handle("POST /api/auth/validateToken", s.authenticated(s.validateToken))
	mux.Handle("GET /api/auth/status", s.authenticated(s.authStatus))

	mux.Handle("GET /api/users", s.authenticated(s.listUsers))
	mux.Handle("GET /api/users/me", s.authenticated(s.me))
	mux.Handle("GET /api/users/me/preferences", s.authenticated(s.myPreferences))
	mux.Handle("GET /api/users/me/license", s.authenticated(s.notFound))
	mux.Handle("GET /api/users/{id}", s.authenticated(s.getUser))
	mux.Handle("GET /api/users/{id}/profile-image", s.authenticated(s.notFound))

	mux.Handle("POST /api/assets", s.authenticated(s.uploadAsset))
	mux.Handle("PUT /api/assets", s.authenticated(s.updateAssets))
	mux.Handle("DELETE /api/assets", s.authenticated(s.deleteAssets))
	mux.Handle("POST /api/assets/bulk-upload-check", s.authenticated(s.bulkUploadCheck))
	mux.Handle("POST /api/assets/exist", s.authenticated(s.checkExistingAssets))
	mux.Handle("GET /api/assets/statistics", s.authenticated(s.assetStatistics))
	mux.Handle("GET /api/assets/{id}", s.authenticated(s.getAsset))
	mux.Handle("PUT /api/assets/{id}", s.authenticated(s.updateAsset))
	mux.Handle("GET /api/assets/{id}/thumbnail", s.authenticated(s.assetThumbnail))
	mux.Handle("GET /api/assets/{id}/original", s.authenticated(s.assetOriginal))
	mux.Handle("GET /api/assets/{id}/video/playback", s.authenticated(s.assetPlayback))
	mux.Handle("GET /api/assets/{id}/ocr", s.authenticated(s.assetOCR))

	mux.Handle("POST /api/search/smart", s.authenticated(s.smartSearch))
	mux.Handle("POST /api/search/metadata", s.authenticated(s.metadataSearch))
	mux.Handle("GET /api/search/person", s.authenticated(s.searchPeople))

	mux.Handle("GET /api/people", s.authenticated(s.listPeople))
	mux.Handle("POST /api/people", s.authenticated(s.createPerson))
	mux.Handle("PUT /api/people", s.authenticated(s.updatePeople))
	mux.Handle("DELETE /api/people", s.authenticated(s.deletePeople))
	mux.Handle("GET /api/people/{id}", s.authenticated(s.getPerson))
	mux.Handle("PUT /api/people/{id}", s.authenticated(s.updatePerson))
	mux.Handle("DELETE /api/people/{id}", s.authenticated(s.deletePerson))
	mux.Handle("GET /api/people/{id}/statistics", s.authenticated(s.personStatistics))
	mux.Handle("GET /api/people/{id}/thumbnail", s.authenticated(s.personThumbnail))
	mux.Handle("POST /api/people/{id}/merge", s.authenticated(s.mergePeople))
	mux.Handle("PUT /api/people/{id}/reassign", s.authenticated(s.reassignFaces))
	mux.Handle("GET /api/faces", s.authenticated(s.assetFaces))
	mux.Handle("POST /api/faces", s.authenticated(s.createFace))
	mux.Handle("PUT /api/faces/{id}", s.authenticated(s.reassignFace))
	mux.Handle("DELETE /api/faces/{id}", s.authenticated(s.deleteFace))

	mux.Handle("GET /api/albums", s.authenticated(s.listAlbums))
	mux.Handle("POST /api/albums", s.authenticated(s.createAlbum))
	mux.Handle("PUT /api/albums/assets", s.authenticated(s.addAssetsToAlbums))
	mux.Handle("GET /api/albums/statistics", s.authenticated(s.albumStatistics))
	mux.Handle("GET /api/albums/{id}", s.authenticated(s.getAlbum))
	mux.Handle("PATCH /api/albums/{id}", s.authenticated(s.updateAlbum))
	mux.Handle("DELETE /api/albums/{id}", s.authenticated(s.deleteAlbum))
	mux.Handle("PUT /api/albums/{id}/assets", s.authenticated(s.addAlbumAssets))
	mux.Handle("DELETE /api/albums/{id}/assets", s.authenticated(s.removeAlbumAssets))
	mux.Handle("GET /api/albums/{id}/map-markers", s.authenticated(s.albumMapMarkers))
	mux.Handle("PUT /api/albums/{id}/users", s.authenticated(s.albumSharingUnsupported))
	mux.Handle("PUT /api/albums/{id}/user/{userId}", s.authenticated(s.albumSharingUnsupported))
	mux.Handle("DELETE /api/albums/{id}/user/{userId}", s.authenticated(s.albumSharingUnsupported))

	mux.Handle("GET /api/shared-links", s.authenticated(s.listSharedLinks))
	mux.Handle("POST /api/shared-links", s.authenticated(s.createSharedLink))
	mux.Handle("GET /api/shared-links/{id}", s.authenticated(s.getSharedLink))
	mux.Handle("PATCH /api/shared-links/{id}", s.authenticated(s.updateSharedLink))
	mux.Handle("DELETE /api/shared-links/{id}", s.authenticated(s.deleteSharedLink))
	mux.Handle("PUT /api/shared-links/{id}/assets", s.authenticated(s.changeSharedLinkAssets))
	mux.Handle("DELETE /api/shared-links/{id}/assets", s.authenticated(s.changeSharedLinkAssets))

	mux.Handle("GET /api/map/markers", s.authenticated(s.mapMarkers))
	mux.Handle("GET /api/map/reverse-geocode", s.authenticated(s.reverseGeocode))

	mux.Handle("GET /api/duplicates", s.authenticated(s.listDuplicates))
	mux.Handle("DELETE /api/duplicates", s.authenticated(s.deleteDuplicates))
	mux.Handle("DELETE /api/duplicates/{id}", s.authenticated(s.deleteDuplicate))
	mux.Handle("POST /api/duplicates/resolve", s.authenticated(s.resolveDuplicates))

	mux.Handle("GET /api/timeline/buckets", s.authenticated(s.timeBuckets))
	mux.Handle("GET /api/timeline/bucket", s.authenticated(s.timeBucket))

	mux.Handle("POST /api/trash/restore/assets", s.authenticated(s.restoreAssets))
	mux.Handle("POST /api/trash/restore", s.authenticated(s.restoreTrash))
	mux.Handle("POST /api/trash/empty", s.authenticated(s.emptyTrash))

	mux.Handle("GET /api/sync/ack", s.authenticated(s.getSyncAcks))
	mux.Handle("POST /api/sync/ack", s.authenticated(s.setSyncAcks))
	mux.Handle("DELETE /api/sync/ack", s.authenticated(s.deleteSyncAcks))
	mux.Handle("POST /api/sync/stream", s.authenticated(s.syncStream))

	mux.Handle("GET /api/socket.io/", s.sockets)

	mux.Handle("/api/", http.HandlerFunc(s.unknownEndpoint))
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		slog.Debug("Unable to write JSON response", "error", err)
	}
}

type errorResponse struct {
	Message       string `json:"message"`
	Error         string `json:"error"`
	StatusCode    int    `json:"statusCode"`
	CorrelationID string `json:"correlationId"`
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, errorResponse{
		Message:       message,
		Error:         http.StatusText(status),
		StatusCode:    status,
		CorrelationID: uuid.NewV4().String(),
	})
}

func internalError(w http.ResponseWriter, r *http.Request, err error) {
	slog.Error("Error handling request", "method", r.Method, "path", r.URL.Path, "error", err)
	writeError(w, http.StatusInternalServerError, "Internal server error")
}

func decodeJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 10<<20))
	if err := dec.Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid request body")
		return false
	}
	return true
}

func (s *Server) notFound(w http.ResponseWriter, _ *http.Request) {
	writeError(w, http.StatusNotFound, "Not found")
}

func (s *Server) unknownEndpoint(w http.ResponseWriter, r *http.Request) {
	slog.Warn("Request for unknown API endpoint", "method", r.Method, "path", r.URL.Path)
	s.notFound(w, r)
}

func formatJSONTime(t time.Time) string {
	return t.UTC().Format(jsonTime)
}

func notFoundOr(w http.ResponseWriter, r *http.Request, err error, message string) {
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusBadRequest, message)
		return
	}
	internalError(w, r, err)
}
