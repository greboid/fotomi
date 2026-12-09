package api

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"mime"
	"net/http"
	"net/url"
	"time"

	"g5d.dev/fotomi/internal/library"
	"g5d.dev/fotomi/internal/media"
	"g5d.dev/fotomi/internal/store"
)

// Public endpoints for viewing shared links. They are only given the link's key, and never consult the
// requester's session, so they serve nothing outside the link.

const shareCookie = "fotomi_share"

func (s *Server) RegisterShare(mux *http.ServeMux) {
	mux.Handle("GET /s/{slug}", shareHeaders(s.shareSlug))
	mux.Handle("GET /share/{key}/info", shareHeaders(s.shareInfo))
	mux.Handle("POST /share/{key}/login", shareHeaders(s.shareLogin))
	mux.Handle("GET /share/{key}/assets/{id}/thumbnail", shareHeaders(s.shareThumbnail))
	mux.Handle("GET /share/{key}/assets/{id}/video", shareHeaders(s.shareVideo))
	mux.Handle("GET /share/{key}/assets/{id}/download", shareHeaders(s.shareDownload))
}

func shareHeaders(next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Robots-Tag", "noindex, nofollow")
		h.Set("X-Content-Type-Options", "nosniff")
		next(w, r)
	})
}

// sharedLink writes an error response unless the link exists, has not expired and, if it has a password, the
// request carries the cookie from logging in to it.
func (s *Server) sharedLink(w http.ResponseWriter, r *http.Request, needPassword bool) (*store.SharedLink, bool) {
	l, err := s.store.SharedLinkByKey(r.Context(), r.PathValue("key"))
	if err == nil && l.Expired(time.Now()) {
		err = store.ErrNotFound
	}
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "Shared link not found or expired")
		return nil, false
	}
	if err != nil {
		internalError(w, r, err)
		return nil, false
	}
	if needPassword && l.Password != nil {
		c, err := r.Cookie(shareCookie)
		if err != nil || !hmac.Equal([]byte(c.Value), []byte(sharePasswordToken(l))) {
			writeError(w, http.StatusUnauthorized, "Password required")
			return nil, false
		}
	}
	return l, true
}

// sharePasswordToken changes whenever the link's password does.
func sharePasswordToken(l *store.SharedLink) string {
	mac := hmac.New(sha256.New, []byte(l.Key))
	mac.Write([]byte(*l.Password))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (s *Server) shareSlug(w http.ResponseWriter, r *http.Request) {
	l, err := s.store.SharedLinkBySlug(r.Context(), r.PathValue("slug"))
	if err == nil && l.Expired(time.Now()) {
		err = store.ErrNotFound
	}
	if errors.Is(err, store.ErrNotFound) {
		http.Error(w, "Shared link not found or expired", http.StatusNotFound)
		return
	}
	if err != nil {
		internalError(w, r, err)
		return
	}
	http.Redirect(w, r, "/share/"+url.PathEscape(l.Key), http.StatusFound)
}

func (s *Server) shareLogin(w http.ResponseWriter, r *http.Request) {
	l, ok := s.sharedLink(w, r, false)
	if !ok {
		return
	}
	var req struct {
		Password string `json:"password"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if l.Password == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	given, want := sha256.Sum256([]byte(req.Password)), sha256.Sum256([]byte(*l.Password))
	if subtle.ConstantTimeCompare(given[:], want[:]) != 1 {
		writeError(w, http.StatusUnauthorized, "Incorrect password")
		return
	}
	c := &http.Cookie{
		Name:     shareCookie,
		Value:    sharePasswordToken(l),
		Path:     "/share/" + l.Key,
		HttpOnly: true,
		Secure:   isSecure(r),
		SameSite: http.SameSiteStrictMode,
	}
	if l.ExpiresAt != nil {
		c.Expires = *l.ExpiresAt
	}
	http.SetCookie(w, c)
	w.WriteHeader(http.StatusNoContent)
}

type shareInfoDTO struct {
	Type          string          `json:"type"`
	Title         string          `json:"title"`
	Description   string          `json:"description"`
	AllowDownload bool            `json:"allowDownload"`
	ShowMetadata  bool            `json:"showMetadata"`
	ExpiresAt     *string         `json:"expiresAt"`
	Assets        []shareAssetDTO `json:"assets"`
}

type shareMetadataDTO struct {
	FileName  string   `json:"fileName"`
	TakenAt   string   `json:"takenAt"`
	Make      *string  `json:"make"`
	Model     *string  `json:"model"`
	City      *string  `json:"city"`
	State     *string  `json:"state"`
	Country   *string  `json:"country"`
	Latitude  *float64 `json:"latitude"`
	Longitude *float64 `json:"longitude"`
}

// shareAssetDTO omits everything but the asset's shape unless the link shows metadata.
type shareAssetDTO struct {
	ID       string            `json:"id"`
	Type     string            `json:"type"`
	Width    *int              `json:"width"`
	Height   *int              `json:"height"`
	Duration *int64            `json:"duration"`
	Download bool              `json:"download"`
	Metadata *shareMetadataDTO `json:"metadata,omitempty"`
}

func (s *Server) shareInfo(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	l, ok := s.sharedLink(w, r, true)
	if !ok {
		return
	}
	info := shareInfoDTO{
		Type:          l.Type,
		AllowDownload: l.AllowDownload,
		ShowMetadata:  l.ShowMetadata,
		ExpiresAt:     jsonTimePtr(l.ExpiresAt),
		Assets:        []shareAssetDTO{},
	}
	if l.Description != nil {
		info.Description = *l.Description
	}
	descending := false
	if l.Type == store.SharedLinkAlbum && l.AlbumID != nil {
		al, err := s.store.AlbumByID(r.Context(), l.UserID, *l.AlbumID)
		if err != nil {
			internalError(w, r, err)
			return
		}
		info.Title = al.Name
		if info.Description == "" {
			info.Description = al.Description
		}
		descending = al.Order == store.AlbumOrderDesc
	}
	assets, err := s.store.SharedLinkAssets(r.Context(), l, descending)
	if err != nil {
		internalError(w, r, err)
		return
	}
	for _, a := range assets {
		dto := shareAssetDTO{ID: a.ID, Type: a.Type, Width: a.Width, Height: a.Height, Duration: a.Duration,
			Download: l.AllowDownload && (l.ShowMetadata || library.Kind(a) != media.KindUnknown)}
		if l.ShowMetadata {
			dto.Metadata = &shareMetadataDTO{a.OriginalFilename, a.LocalDateTime.Format("2006-01-02T15:04:05"), a.Make, a.Model, a.City, a.State,
				a.Country, a.Latitude, a.Longitude}
		}
		info.Assets = append(info.Assets, dto)
	}
	writeJSON(w, http.StatusOK, info)
}

func (s *Server) sharedAsset(w http.ResponseWriter, r *http.Request) (*store.SharedLink, *store.Asset, bool) {
	l, ok := s.sharedLink(w, r, true)
	if !ok {
		return nil, nil, false
	}
	a, err := s.store.SharedLinkAsset(r.Context(), l, r.PathValue("id"))
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "Asset not found")
		return nil, nil, false
	}
	if err != nil {
		internalError(w, r, err)
		return nil, nil, false
	}
	return l, a, true
}

func (s *Server) shareThumbnail(w http.ResponseWriter, r *http.Request) {
	_, a, ok := s.sharedAsset(w, r)
	if !ok {
		return
	}
	size := "thumbnail"
	if r.URL.Query().Get("size") == "preview" {
		size = "preview"
	}
	s.serveDerivative(w, r, a, size)
}

func (s *Server) shareVideo(w http.ResponseWriter, r *http.Request) {
	l, a, ok := s.sharedAsset(w, r)
	if !ok {
		return
	}
	if a.Type != store.AssetTypeVideo {
		writeError(w, http.StatusBadRequest, "Asset is not a video")
		return
	}
	if l.ShowMetadata {
		path, contentType := s.library.PlaybackPath(a)
		s.serveFile(w, r, path, contentType, "")
		return
	}
	path, err := s.library.StrippedVideo(r.Context(), a, false)
	if err != nil {
		internalError(w, r, err)
		return
	}
	s.serveFile(w, r, path, "video/mp4", "")
}

func (s *Server) shareDownload(w http.ResponseWriter, r *http.Request) {
	l, a, ok := s.sharedAsset(w, r)
	if !ok {
		return
	}
	if !l.AllowDownload {
		writeError(w, http.StatusForbidden, "Downloads are disabled for this link")
		return
	}
	path, contentType, name := s.library.Path(a.OriginalPath), a.MimeType, a.OriginalFilename
	if !l.ShowMetadata {
		var err error
		switch library.Kind(a) {
		case media.KindImage:
			path, err = s.library.StrippedImage(r.Context(), a)
			contentType, name = "image/jpeg", a.ID+".jpg"
		case media.KindVideo:
			path, err = s.library.StrippedVideo(r.Context(), a, true)
			contentType, name = "video/mp4", a.ID+".mp4"
		default:
			writeError(w, http.StatusForbidden, "This file can't be downloaded without its metadata")
			return
		}
		if err != nil {
			internalError(w, r, err)
			return
		}
	}
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
	s.serveFile(w, r, path, contentType, "")
}
