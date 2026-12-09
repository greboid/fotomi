package api

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"time"
	"uuid"

	"g5d.dev/fotomi/internal/store"
)

type sharedLinkDTO struct {
	ID            string     `json:"id"`
	Description   *string    `json:"description"`
	Password      *string    `json:"password"`
	UserID        string     `json:"userId"`
	Key           string     `json:"key"`
	Slug          *string    `json:"slug"`
	Type          string     `json:"type"`
	CreatedAt     string     `json:"createdAt"`
	ExpiresAt     *string    `json:"expiresAt"`
	Assets        []assetDTO `json:"assets"`
	Album         *albumDTO  `json:"album,omitempty"`
	AllowUpload   bool       `json:"allowUpload"`
	AllowDownload bool       `json:"allowDownload"`
	ShowMetadata  bool       `json:"showMetadata"`
}

func (s *Server) toSharedLinkDTO(r *http.Request, l *store.SharedLink) (sharedLinkDTO, error) {
	dto := sharedLinkDTO{
		ID:            l.ID,
		Description:   l.Description,
		Password:      l.Password,
		UserID:        l.UserID,
		Key:           l.Key,
		Slug:          l.Slug,
		Type:          l.Type,
		CreatedAt:     formatJSONTime(l.CreatedAt),
		ExpiresAt:     jsonTimePtr(l.ExpiresAt),
		Assets:        []assetDTO{},
		AllowDownload: l.AllowDownload,
		ShowMetadata:  l.ShowMetadata,
	}
	user := auth(r).user
	if l.Type == store.SharedLinkAlbum && l.AlbumID != nil {
		al, err := s.store.AlbumByID(r.Context(), user.ID, *l.AlbumID)
		if err != nil {
			return dto, err
		}
		album := toAlbumDTO(al, user)
		dto.Album = &album
		return dto, nil
	}
	assets, err := s.store.SharedLinkAssets(r.Context(), l, false)
	if err != nil {
		return dto, err
	}
	for _, a := range assets {
		dto.Assets = append(dto.Assets, toAssetDTO(a))
	}
	return dto, nil
}

func (s *Server) writeSharedLink(w http.ResponseWriter, r *http.Request, status int, l *store.SharedLink) {
	dto, err := s.toSharedLinkDTO(r, l)
	if err != nil {
		internalError(w, r, err)
		return
	}
	writeJSON(w, status, dto)
}

// nullable distinguishes a JSON null from an absent field.
type nullable[T any] struct {
	Set   bool
	Value *T
}

func (o *nullable[T]) UnmarshalJSON(data []byte) error {
	o.Set = true
	if bytes.Equal(data, []byte("null")) {
		o.Value = nil
		return nil
	}
	o.Value = new(T)
	return json.Unmarshal(data, o.Value)
}

var slugPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,100}$`)

// emptyNil treats an empty string as unset, as the Immich clients send "" to clear fields.
func emptyNil(s *string) *string {
	if s == nil || *s == "" {
		return nil
	}
	return s
}

func parseExpiry(s *string) (*time.Time, bool) {
	if s == nil || *s == "" {
		return nil, true
	}
	t, ok := parseTimeField(*s)
	if !ok {
		return nil, false
	}
	t = t.UTC()
	return &t, true
}

func (s *Server) writeSharedLinkSaveError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, store.ErrSlugTaken):
		writeError(w, http.StatusBadRequest, "Shared link with this slug already exists")
	case errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusBadRequest, "Not found or no sharedLink.create access")
	default:
		internalError(w, r, err)
	}
}

func (s *Server) listSharedLinks(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	links, err := s.store.SharedLinks(r.Context(), auth(r).user.ID, q.Get("albumId"))
	if err != nil {
		internalError(w, r, err)
		return
	}
	dtos := []sharedLinkDTO{}
	for _, l := range links {
		if id := q.Get("id"); id != "" && l.ID != id {
			continue
		}
		dto, err := s.toSharedLinkDTO(r, l)
		if err != nil {
			internalError(w, r, err)
			return
		}
		dtos = append(dtos, dto)
	}
	writeJSON(w, http.StatusOK, dtos)
}

func (s *Server) getSharedLink(w http.ResponseWriter, r *http.Request) {
	l, err := s.store.SharedLinkByID(r.Context(), auth(r).user.ID, r.PathValue("id"))
	if err != nil {
		notFoundOr(w, r, err, "Shared link not found")
		return
	}
	s.writeSharedLink(w, r, http.StatusOK, l)
}

func (s *Server) createSharedLink(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Type          string   `json:"type"`
		AlbumID       *string  `json:"albumId"`
		AssetIDs      []string `json:"assetIds"`
		Description   *string  `json:"description"`
		Password      *string  `json:"password"`
		Slug          *string  `json:"slug"`
		ExpiresAt     *string  `json:"expiresAt"`
		AllowUpload   bool     `json:"allowUpload"`
		AllowDownload *bool    `json:"allowDownload"`
		ShowMetadata  *bool    `json:"showMetadata"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	l := &store.SharedLink{
		ID:            uuid.NewV4().String(),
		UserID:        auth(r).user.ID,
		Key:           newShareKey(),
		Type:          req.Type,
		Description:   emptyNil(req.Description),
		Password:      emptyNil(req.Password),
		Slug:          emptyNil(req.Slug),
		AllowDownload: req.AllowDownload == nil || *req.AllowDownload,
		ShowMetadata:  req.ShowMetadata == nil || *req.ShowMetadata,
	}
	var assetIDs []string
	switch req.Type {
	case store.SharedLinkAlbum:
		if req.AlbumID == nil || *req.AlbumID == "" {
			writeError(w, http.StatusBadRequest, "Invalid albumId")
			return
		}
		l.AlbumID = req.AlbumID
	case store.SharedLinkIndividual:
		assetIDs = unique(req.AssetIDs)
		if len(assetIDs) == 0 {
			writeError(w, http.StatusBadRequest, "Invalid assetIds")
			return
		}
	default:
		writeError(w, http.StatusBadRequest, "Invalid shared link type")
		return
	}
	if !s.validateSharedLink(w, l, req.AllowUpload, req.ExpiresAt) {
		return
	}
	if err := s.store.CreateSharedLink(r.Context(), l, assetIDs); err != nil {
		s.writeSharedLinkSaveError(w, r, err)
		return
	}
	s.writeSharedLink(w, r, http.StatusCreated, l)
}

// validateSharedLink also sets the link's expiry.
func (s *Server) validateSharedLink(w http.ResponseWriter, l *store.SharedLink, allowUpload bool, expiresAt *string) bool {
	if allowUpload {
		writeError(w, http.StatusBadRequest, "Uploading to shared links is not supported")
		return false
	}
	if l.Slug != nil && !slugPattern.MatchString(*l.Slug) {
		writeError(w, http.StatusBadRequest, "Slugs may only contain letters, numbers, - and _")
		return false
	}
	expiry, ok := parseExpiry(expiresAt)
	if !ok {
		writeError(w, http.StatusBadRequest, "Invalid expiresAt")
		return false
	}
	l.ExpiresAt = expiry
	return true
}

func (s *Server) updateSharedLink(w http.ResponseWriter, r *http.Request) {
	l, err := s.store.SharedLinkByID(r.Context(), auth(r).user.ID, r.PathValue("id"))
	if err != nil {
		notFoundOr(w, r, err, "Shared link not found")
		return
	}
	var req struct {
		Description   nullable[string] `json:"description"`
		Password      nullable[string] `json:"password"`
		Slug          nullable[string] `json:"slug"`
		ExpiresAt     nullable[string] `json:"expiresAt"`
		AllowUpload   *bool            `json:"allowUpload"`
		AllowDownload *bool            `json:"allowDownload"`
		ShowMetadata  *bool            `json:"showMetadata"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.Description.Set {
		l.Description = emptyNil(req.Description.Value)
	}
	if req.Password.Set {
		l.Password = emptyNil(req.Password.Value)
	}
	if req.Slug.Set {
		l.Slug = emptyNil(req.Slug.Value)
	}
	if req.AllowDownload != nil {
		l.AllowDownload = *req.AllowDownload
	}
	if req.ShowMetadata != nil {
		l.ShowMetadata = *req.ShowMetadata
	}
	expiresAt := (*string)(nil)
	if req.ExpiresAt.Set {
		expiresAt = req.ExpiresAt.Value
	} else if l.ExpiresAt != nil {
		e := formatJSONTime(*l.ExpiresAt)
		expiresAt = &e
	}
	if !s.validateSharedLink(w, l, req.AllowUpload != nil && *req.AllowUpload, expiresAt) {
		return
	}
	if err := s.store.UpdateSharedLink(r.Context(), l); err != nil {
		s.writeSharedLinkSaveError(w, r, err)
		return
	}
	s.writeSharedLink(w, r, http.StatusOK, l)
}

func (s *Server) deleteSharedLink(w http.ResponseWriter, r *http.Request) {
	if err := s.store.DeleteSharedLink(r.Context(), auth(r).user.ID, r.PathValue("id")); err != nil {
		notFoundOr(w, r, err, "Shared link not found")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) changeSharedLinkAssets(w http.ResponseWriter, r *http.Request) {
	user := auth(r).user
	l, err := s.store.SharedLinkByID(r.Context(), user.ID, r.PathValue("id"))
	if err != nil {
		notFoundOr(w, r, err, "Shared link not found")
		return
	}
	if l.Type != store.SharedLinkIndividual {
		writeError(w, http.StatusBadRequest, "Invalid shared link type")
		return
	}
	var req struct {
		AssetIDs []string `json:"assetIds"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	ids := unique(req.AssetIDs)
	var failures map[string]string
	if r.Method == http.MethodPut {
		failures, err = s.store.AddSharedLinkAssets(r.Context(), user.ID, l.ID, ids)
	} else {
		failures, err = s.store.RemoveSharedLinkAssets(r.Context(), l.ID, ids)
	}
	if err != nil {
		internalError(w, r, err)
		return
	}
	results := make([]assetIDResult, 0, len(ids))
	for _, id := range ids {
		res := assetIDResult{AssetID: id, Success: failures[id] == ""}
		if !res.Success {
			res.Error = failures[id]
		}
		results = append(results, res)
	}
	writeJSON(w, http.StatusOK, results)
}

type assetIDResult struct {
	AssetID string `json:"assetId"`
	Success bool   `json:"success"`
	Error   string `json:"error,omitempty"`
}

func newShareKey() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}
