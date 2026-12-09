package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"g5d.dev/fotomi/internal/store"
)

type albumUserDTO struct {
	Role string  `json:"role"`
	User userDTO `json:"user"`
}

type albumDTO struct {
	ID                         string         `json:"id"`
	AlbumName                  string         `json:"albumName"`
	Description                string         `json:"description"`
	AlbumThumbnailAssetID      *string        `json:"albumThumbnailAssetId"`
	AlbumUsers                 []albumUserDTO `json:"albumUsers"`
	AssetCount                 int            `json:"assetCount"`
	CreatedAt                  string         `json:"createdAt"`
	UpdatedAt                  string         `json:"updatedAt"`
	StartDate                  *string        `json:"startDate,omitempty"`
	EndDate                    *string        `json:"endDate,omitempty"`
	LastModifiedAssetTimestamp *string        `json:"lastModifiedAssetTimestamp,omitempty"`
	HasSharedLink              bool           `json:"hasSharedLink"`
	Shared                     bool           `json:"shared"`
	IsActivityEnabled          bool           `json:"isActivityEnabled"`
	Order                      string         `json:"order"`
}

func jsonTimePtr(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := formatJSONTime(*t)
	return &s
}

// Albums can only be seen by their owner, so the owner is the requesting user.
func toAlbumDTO(al *store.Album, owner *store.User) albumDTO {
	return albumDTO{
		ID:                         al.ID,
		AlbumName:                  al.Name,
		Description:                al.Description,
		AlbumThumbnailAssetID:      al.ThumbnailAssetID,
		AlbumUsers:                 []albumUserDTO{{Role: "owner", User: toUserDTO(owner)}},
		AssetCount:                 al.AssetCount,
		CreatedAt:                  formatJSONTime(al.CreatedAt),
		UpdatedAt:                  formatJSONTime(al.UpdatedAt),
		StartDate:                  jsonTimePtr(al.StartDate),
		EndDate:                    jsonTimePtr(al.EndDate),
		LastModifiedAssetTimestamp: jsonTimePtr(al.LastModifiedAssetTimestamp),
		HasSharedLink:              al.HasSharedLink,
		IsActivityEnabled:          al.IsActivityEnabled,
		Order:                      al.Order,
	}
}

const sharingUnsupported = "Sharing albums is not supported"

func (s *Server) listAlbums(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	user := auth(r).user
	// No album is shared, so asking only for shared or only for other users' albums finds nothing.
	isShared, _ := strconv.ParseBool(q.Get("isShared"))
	if isOwned, err := strconv.ParseBool(q.Get("isOwned")); (err == nil && !isOwned) || isShared {
		writeJSON(w, http.StatusOK, []albumDTO{})
		return
	}
	albums, err := s.store.Albums(r.Context(), store.AlbumFilter{OwnerID: user.ID, AssetID: q.Get("assetId"), Name: q.Get("name")})
	if err != nil {
		internalError(w, r, err)
		return
	}
	dtos := make([]albumDTO, 0, len(albums))
	for _, al := range albums {
		if id := q.Get("id"); id != "" && al.ID != id {
			continue
		}
		dtos = append(dtos, toAlbumDTO(al, user))
	}
	writeJSON(w, http.StatusOK, dtos)
}

func (s *Server) albumStatistics(w http.ResponseWriter, r *http.Request) {
	n, err := s.store.CountAlbums(r.Context(), auth(r).user.ID)
	if err != nil {
		internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"owned": n, "shared": 0, "notShared": n})
}

func (s *Server) writeAlbum(w http.ResponseWriter, r *http.Request, status int, id string) {
	user := auth(r).user
	al, err := s.store.AlbumByID(r.Context(), user.ID, id)
	if err != nil {
		internalError(w, r, err)
		return
	}
	writeJSON(w, status, toAlbumDTO(al, user))
}

func (s *Server) createAlbum(w http.ResponseWriter, r *http.Request) {
	var req struct {
		AlbumName   string   `json:"albumName"`
		Description *string  `json:"description"`
		AssetIDs    []string `json:"assetIds"`
		AlbumUsers  []struct {
			UserID string `json:"userId"`
		} `json:"albumUsers"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	user := auth(r).user
	for _, u := range req.AlbumUsers {
		if u.UserID != user.ID {
			writeError(w, http.StatusBadRequest, sharingUnsupported)
			return
		}
	}
	description := ""
	if req.Description != nil {
		description = *req.Description
	}
	id, err := s.store.CreateAlbum(r.Context(), user.ID, req.AlbumName, description, unique(req.AssetIDs))
	if err != nil {
		internalError(w, r, err)
		return
	}
	s.writeAlbum(w, r, http.StatusCreated, id)
}

// ownedAlbum writes an error response if the album is not the user's.
func (s *Server) ownedAlbum(w http.ResponseWriter, r *http.Request) (*store.Album, bool) {
	al, err := s.store.AlbumByID(r.Context(), auth(r).user.ID, r.PathValue("id"))
	if err != nil {
		notFoundOr(w, r, err, "Not found or no album.read access")
		return nil, false
	}
	return al, true
}

func (s *Server) getAlbum(w http.ResponseWriter, r *http.Request) {
	al, ok := s.ownedAlbum(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, toAlbumDTO(al, auth(r).user))
}

func (s *Server) updateAlbum(w http.ResponseWriter, r *http.Request) {
	al, ok := s.ownedAlbum(w, r)
	if !ok {
		return
	}
	var req struct {
		AlbumName             *string         `json:"albumName"`
		Description           json.RawMessage `json:"description"`
		AlbumThumbnailAssetID *string         `json:"albumThumbnailAssetId"`
		IsActivityEnabled     *bool           `json:"isActivityEnabled"`
		Order                 *string         `json:"order"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	u := store.AlbumUpdate{
		Name:              req.AlbumName,
		ThumbnailAssetID:  req.AlbumThumbnailAssetID,
		IsActivityEnabled: req.IsActivityEnabled,
		Order:             req.Order,
	}
	description, err := nullableString(req.Description)
	if err != nil {
		writeError(w, http.StatusBadRequest, "Invalid request body")
		return
	}
	if description != nil {
		// A null description clears it.
		empty := ""
		u.Description = &empty
		if *description != nil {
			u.Description = *description
		}
	}
	if u.Order != nil && *u.Order != store.AlbumOrderAsc && *u.Order != store.AlbumOrderDesc {
		writeError(w, http.StatusBadRequest, "order must be asc or desc")
		return
	}
	if u.ThumbnailAssetID != nil {
		found, err := s.store.AlbumAssetIDs(r.Context(), al.ID, []string{*u.ThumbnailAssetID})
		if err != nil {
			internalError(w, r, err)
			return
		}
		if len(found) == 0 {
			writeError(w, http.StatusBadRequest, "Invalid album thumbnail")
			return
		}
	}
	if err := s.store.UpdateAlbum(r.Context(), auth(r).user.ID, al.ID, u); err != nil {
		internalError(w, r, err)
		return
	}
	s.writeAlbum(w, r, http.StatusOK, al.ID)
}

func (s *Server) deleteAlbum(w http.ResponseWriter, r *http.Request) {
	if err := s.store.DeleteAlbum(r.Context(), auth(r).user.ID, r.PathValue("id")); err != nil {
		notFoundOr(w, r, err, "Not found or no album.delete access")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func unique(ids []string) []string {
	seen := make(map[string]bool, len(ids))
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

func bulkResults(ids []string, failures map[string]string) []bulkIDResponse {
	res := make([]bulkIDResponse, 0, len(ids))
	seen := map[string]bool{}
	for _, id := range ids {
		switch {
		case seen[id]:
			res = append(res, bulkIDResponse{ID: id, Error: store.BulkErrorDuplicate})
		case failures[id] != "":
			res = append(res, bulkIDResponse{ID: id, Error: failures[id]})
		default:
			res = append(res, bulkIDResponse{ID: id, Success: true})
		}
		seen[id] = true
	}
	return res
}

func (s *Server) addAlbumAssets(w http.ResponseWriter, r *http.Request) {
	al, ok := s.ownedAlbum(w, r)
	if !ok {
		return
	}
	var req struct {
		IDs []string `json:"ids"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	failures, err := s.store.AddAlbumAssets(r.Context(), auth(r).user.ID, al.ID, unique(req.IDs))
	if err != nil {
		internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, bulkResults(req.IDs, failures))
}

func (s *Server) removeAlbumAssets(w http.ResponseWriter, r *http.Request) {
	al, ok := s.ownedAlbum(w, r)
	if !ok {
		return
	}
	var req struct {
		IDs []string `json:"ids"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	failures, err := s.store.RemoveAlbumAssets(r.Context(), auth(r).user.ID, al.ID, unique(req.IDs))
	if err != nil {
		internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, bulkResults(req.IDs, failures))
}

// addAssetsToAlbums reports success if any asset was added to any album.
func (s *Server) addAssetsToAlbums(w http.ResponseWriter, r *http.Request) {
	var req struct {
		AlbumIDs []string `json:"albumIds"`
		AssetIDs []string `json:"assetIds"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	type result struct {
		Success bool   `json:"success"`
		Error   string `json:"error,omitempty"`
	}
	owner := auth(r).user.ID
	res := result{Error: store.BulkErrorNoPermission}
	for _, id := range req.AlbumIDs {
		failures, err := s.store.AddAlbumAssets(r.Context(), owner, id, unique(req.AssetIDs))
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			internalError(w, r, err)
			return
		}
		for _, asset := range req.AssetIDs {
			switch failures[asset] {
			case "":
				res = result{Success: true}
			case store.BulkErrorDuplicate:
				if !res.Success {
					res.Error = store.BulkErrorDuplicate
				}
			}
		}
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) albumMapMarkers(w http.ResponseWriter, r *http.Request) {
	al, ok := s.ownedAlbum(w, r)
	if !ok {
		return
	}
	markers, err := s.store.MapMarkers(r.Context(), store.MapFilter{AlbumID: al.ID})
	if err != nil {
		internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, toMapMarkerDTOs(markers))
}

func (s *Server) albumSharingUnsupported(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ownedAlbum(w, r); !ok {
		return
	}
	writeError(w, http.StatusBadRequest, sharingUnsupported)
}
