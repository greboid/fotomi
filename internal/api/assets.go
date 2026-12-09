package api

import (
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"math"
	"mime"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"g5d.dev/fotomi/internal/library"
	"g5d.dev/fotomi/internal/media"
	"g5d.dev/fotomi/internal/store"
)

type exifDTO struct {
	Make             *string  `json:"make"`
	Model            *string  `json:"model"`
	ExifImageWidth   *int     `json:"exifImageWidth"`
	ExifImageHeight  *int     `json:"exifImageHeight"`
	FileSizeInByte   int64    `json:"fileSizeInByte"`
	DateTimeOriginal string   `json:"dateTimeOriginal"`
	ModifyDate       string   `json:"modifyDate"`
	Latitude         *float64 `json:"latitude"`
	Longitude        *float64 `json:"longitude"`
	City             *string  `json:"city"`
	State            *string  `json:"state"`
	Country          *string  `json:"country"`
}

type assetDTO struct {
	ID               string      `json:"id"`
	DeviceAssetID    string      `json:"deviceAssetId"`
	DeviceID         string      `json:"deviceId"`
	OwnerID          string      `json:"ownerId"`
	LibraryID        *string     `json:"libraryId"`
	Type             string      `json:"type"`
	OriginalPath     string      `json:"originalPath"`
	OriginalFileName string      `json:"originalFileName"`
	OriginalMimeType string      `json:"originalMimeType"`
	Thumbhash        *string     `json:"thumbhash"`
	FileCreatedAt    string      `json:"fileCreatedAt"`
	FileModifiedAt   string      `json:"fileModifiedAt"`
	LocalDateTime    string      `json:"localDateTime"`
	CreatedAt        string      `json:"createdAt"`
	UpdatedAt        string      `json:"updatedAt"`
	IsFavorite       bool        `json:"isFavorite"`
	IsArchived       bool        `json:"isArchived"`
	IsTrashed        bool        `json:"isTrashed"`
	IsOffline        bool        `json:"isOffline"`
	IsEdited         bool        `json:"isEdited"`
	Visibility       string      `json:"visibility"`
	Duration         *int64      `json:"duration"`
	Checksum         string      `json:"checksum"`
	HasMetadata      bool        `json:"hasMetadata"`
	Resized          bool        `json:"resized"`
	Width            *int        `json:"width"`
	Height           *int        `json:"height"`
	ExifInfo         exifDTO     `json:"exifInfo"`
	LivePhotoVideoID *string     `json:"livePhotoVideoId"`
	DuplicateID      *string     `json:"duplicateId"`
	Stack            any         `json:"stack"`
	People           []personDTO `json:"people"`
	Tags             []any       `json:"tags"`
	Owner            *userDTO    `json:"owner,omitempty"`
	UnassignedFaces  []any       `json:"unassignedFaces"`
}

func toAssetDTO(a *store.Asset) assetDTO {
	var thumbhash *string
	if len(a.Thumbhash) > 0 {
		t := base64.StdEncoding.EncodeToString(a.Thumbhash)
		thumbhash = &t
	}
	return assetDTO{
		ID:               a.ID,
		DeviceAssetID:    a.DeviceAssetID,
		DeviceID:         a.DeviceID,
		OwnerID:          a.OwnerID,
		Type:             a.Type,
		OriginalPath:     a.OriginalPath,
		OriginalFileName: a.OriginalFilename,
		OriginalMimeType: a.MimeType,
		Thumbhash:        thumbhash,
		FileCreatedAt:    formatJSONTime(a.FileCreatedAt),
		FileModifiedAt:   formatJSONTime(a.FileModifiedAt),
		LocalDateTime:    formatJSONTime(a.LocalDateTime),
		CreatedAt:        formatJSONTime(a.CreatedAt),
		UpdatedAt:        formatJSONTime(a.UpdatedAt),
		IsFavorite:       a.IsFavorite,
		IsArchived:       a.Visibility == store.VisibilityArchive,
		IsTrashed:        a.DeletedAt != nil,
		Visibility:       a.Visibility,
		Duration:         a.Duration,
		Checksum:         base64.StdEncoding.EncodeToString(a.Checksum),
		HasMetadata:      true,
		Resized:          a.ThumbnailPath != nil,
		Width:            a.Width,
		Height:           a.Height,
		LivePhotoVideoID: a.LivePhotoVideoID,
		DuplicateID:      a.DuplicateID,
		ExifInfo: exifDTO{
			Make:             a.Make,
			Model:            a.Model,
			ExifImageWidth:   a.Width,
			ExifImageHeight:  a.Height,
			FileSizeInByte:   a.FileSize,
			DateTimeOriginal: formatJSONTime(a.FileCreatedAt),
			ModifyDate:       formatJSONTime(a.FileModifiedAt),
			Latitude:         a.Latitude,
			Longitude:        a.Longitude,
			City:             a.City,
			State:            a.State,
			Country:          a.Country,
		},
		People:          []personDTO{},
		Tags:            []any{},
		UnassignedFaces: []any{},
	}
}

// decodeChecksum accepts base64 or hex, as Immich does.
func decodeChecksum(s string) ([]byte, error) {
	if len(s) == 28 {
		return base64.StdEncoding.DecodeString(s)
	}
	return hex.DecodeString(s)
}

func parseTimeField(s string) (time.Time, bool) {
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.999999999", "2006-01-02 15:04:05.999999999Z07:00"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// parseUploadDuration accepts milliseconds, or "H:MM:SS.ffffff" from older clients.
func parseUploadDuration(s string) *int64 {
	if s == "" {
		return nil
	}
	if ms, err := strconv.ParseInt(s, 10, 64); err == nil {
		return &ms
	}
	var total float64
	for p := range strings.SplitSeq(s, ":") {
		f, err := strconv.ParseFloat(p, 64)
		if err != nil {
			return nil
		}
		total = total*60 + f
	}
	ms := int64(total * 1000)
	return &ms
}

const maxSidecarBytes = 16 << 20

var errSidecarTooLarge = errors.New("sidecar too large")

type uploadResponse struct {
	ID     string `json:"id"`
	Status string `json:"status"`
}

func (s *Server) uploadAsset(w http.ResponseWriter, r *http.Request) {
	user := auth(r).user

	if header := r.Header.Get("x-immich-checksum"); header != "" {
		if checksum, err := decodeChecksum(header); err == nil {
			if existing, err := s.store.AssetByChecksum(r.Context(), user.ID, checksum); err == nil {
				writeJSON(w, http.StatusOK, uploadResponse{ID: existing.ID, Status: "duplicate"})
				return
			}
		}
	}

	if s.config.MaxUploadBytes > 0 {
		r.Body = http.MaxBytesReader(w, r.Body, s.config.MaxUploadBytes)
	}
	mr, err := r.MultipartReader()
	if err != nil {
		writeError(w, http.StatusBadRequest, "Expected a multipart/form-data body")
		return
	}

	fields := map[string]string{}
	var staged, sidecar *library.Staged
	var partFilename string
	defer func() {
		if staged != nil {
			staged.Discard()
		}
		if sidecar != nil {
			sidecar.Discard()
		}
	}()

	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			writeError(w, http.StatusBadRequest, "Invalid multipart body")
			return
		}
		switch name := part.FormName(); {
		case name == "assetData" && staged == nil:
			partFilename = part.FileName()
			staged, err = s.library.Stage(part)
			if err != nil {
				_ = part.Close()
				if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
					writeError(w, http.StatusRequestEntityTooLarge, "Upload too large")
					return
				}
				internalError(w, r, err)
				return
			}
		case name == "sidecarData" && sidecar == nil:
			sidecar, err = s.library.Stage(io.LimitReader(part, maxSidecarBytes+1))
			if err == nil && sidecar.Size() > maxSidecarBytes {
				err = errSidecarTooLarge
			}
			if err != nil {
				_ = part.Close()
				if errors.Is(err, errSidecarTooLarge) {
					writeError(w, http.StatusRequestEntityTooLarge, "Sidecar too large")
					return
				}
				if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
					writeError(w, http.StatusRequestEntityTooLarge, "Upload too large")
					return
				}
				internalError(w, r, err)
				return
			}
		case part.FileName() == "":
			value, err := io.ReadAll(io.LimitReader(part, 64<<10))
			if err != nil {
				_ = part.Close()
				writeError(w, http.StatusBadRequest, "Invalid multipart body")
				return
			}
			fields[name] = string(value)
		default:
			_, _ = io.Copy(io.Discard, part)
		}
		_ = part.Close()
	}

	if staged == nil {
		writeError(w, http.StatusBadRequest, "assetData is required")
		return
	}

	filename := fields["filename"]
	if filename == "" {
		filename = partFilename
	}
	created, ok := parseTimeField(fields["fileCreatedAt"])
	if !ok {
		writeError(w, http.StatusBadRequest, "fileCreatedAt must be a valid date")
		return
	}
	modified, ok := parseTimeField(fields["fileModifiedAt"])
	if !ok {
		modified = created
	}
	visibility := fields["visibility"]
	switch visibility {
	case "", store.VisibilityTimeline, store.VisibilityArchive, store.VisibilityHidden, store.VisibilityLocked:
	default:
		writeError(w, http.StatusBadRequest, "Invalid visibility")
		return
	}
	isFavorite, _ := strconv.ParseBool(fields["isFavorite"])
	livePhotoVideoID := fields["livePhotoVideoId"]
	if livePhotoVideoID != "" {
		video, err := s.store.AssetByID(r.Context(), livePhotoVideoID)
		if err != nil || video.OwnerID != user.ID || video.Type != store.AssetTypeVideo {
			writeError(w, http.StatusBadRequest, "Invalid livePhotoVideoId")
			return
		}
	}

	asset, duplicate, err := s.library.Commit(r.Context(), staged, library.Upload{
		OwnerID:          user.ID,
		DeviceAssetID:    fields["deviceAssetId"],
		DeviceID:         fields["deviceId"],
		Filename:         filename,
		FileCreatedAt:    created,
		FileModifiedAt:   modified,
		Duration:         parseUploadDuration(fields["duration"]),
		IsFavorite:       isFavorite,
		Visibility:       visibility,
		LivePhotoVideoID: livePhotoVideoID,
		Sidecar:          sidecar,
	})
	staged, sidecar = nil, nil
	if err != nil {
		if errors.Is(err, library.ErrUnsupported) {
			writeError(w, http.StatusBadRequest, "Unsupported file type")
			return
		}
		internalError(w, r, err)
		return
	}
	if duplicate {
		writeJSON(w, http.StatusOK, uploadResponse{ID: asset.ID, Status: "duplicate"})
		return
	}
	slog.Info("Asset uploaded", "asset", asset.ID, "user", user.ID, "filename", filename, "size", asset.FileSize)
	writeJSON(w, http.StatusCreated, uploadResponse{ID: asset.ID, Status: "created"})
}

type bulkUploadCheckRequest struct {
	Assets []struct {
		ID       string `json:"id"`
		Checksum string `json:"checksum"`
	} `json:"assets"`
}

type bulkUploadCheckResult struct {
	ID        string  `json:"id"`
	Action    string  `json:"action"`
	Reason    *string `json:"reason,omitempty"`
	AssetID   *string `json:"assetId,omitempty"`
	IsTrashed *bool   `json:"isTrashed,omitempty"`
}

func (s *Server) bulkUploadCheck(w http.ResponseWriter, r *http.Request) {
	var req bulkUploadCheckRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	checksums := make([][]byte, len(req.Assets))
	for i, a := range req.Assets {
		c, err := decodeChecksum(a.Checksum)
		if err != nil {
			writeError(w, http.StatusBadRequest, "Invalid checksum")
			return
		}
		checksums[i] = c
	}
	existing, err := s.store.AssetsByChecksum(r.Context(), auth(r).user.ID, checksums)
	if err != nil {
		internalError(w, r, err)
		return
	}
	results := make([]bulkUploadCheckResult, len(req.Assets))
	for i, a := range req.Assets {
		results[i] = bulkUploadCheckResult{ID: a.ID, Action: "accept"}
		if match, ok := existing[string(checksums[i])]; ok {
			reason, trashed := "duplicate", match.DeletedAt != nil
			results[i] = bulkUploadCheckResult{ID: a.ID, Action: "reject", Reason: &reason, AssetID: &match.ID, IsTrashed: &trashed}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": results})
}

func (s *Server) checkExistingAssets(w http.ResponseWriter, r *http.Request) {
	var req struct {
		DeviceAssetIDs []string `json:"deviceAssetIds"`
		DeviceID       string   `json:"deviceId"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	ids, err := s.store.ExistingDeviceAssetIDs(r.Context(), auth(r).user.ID, req.DeviceID, req.DeviceAssetIDs)
	if err != nil {
		internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"existingIds": ids})
}

// ownedAsset writes an error response if the asset is not the caller's.
func (s *Server) ownedAsset(w http.ResponseWriter, r *http.Request) (*store.Asset, bool) {
	a, err := s.store.AssetByID(r.Context(), r.PathValue("id"))
	if err == nil && a.OwnerID != auth(r).user.ID {
		err = store.ErrNotFound
	}
	if err != nil {
		notFoundOr(w, r, err, "Not found or no asset.read access")
		return nil, false
	}
	return a, true
}

func (s *Server) getAsset(w http.ResponseWriter, r *http.Request) {
	a, ok := s.ownedAsset(w, r)
	if !ok {
		return
	}
	dto := toAssetDTO(a)
	owner := toUserDTO(auth(r).user)
	dto.Owner = &owner
	people, err := s.store.PeopleForAssets(r.Context(), []string{a.ID})
	if err != nil {
		internalError(w, r, err)
		return
	}
	for _, p := range people[a.ID] {
		dto.People = append(dto.People, toPersonDTO(p))
	}
	writeJSON(w, http.StatusOK, dto)
}

type assetUpdate struct {
	IsFavorite *bool    `json:"isFavorite"`
	Visibility *string  `json:"visibility"`
	Latitude   *float64 `json:"latitude"`
	Longitude  *float64 `json:"longitude"`
}

func (s *Server) applyUpdate(w http.ResponseWriter, r *http.Request, ids []string, u assetUpdate) bool {
	if (u.Latitude == nil) != (u.Longitude == nil) {
		writeError(w, http.StatusBadRequest, "latitude and longitude must be set together")
		return false
	}
	if u.Latitude != nil && (math.Abs(*u.Latitude) > 90 || math.Abs(*u.Longitude) > 180) {
		writeError(w, http.StatusBadRequest, "Invalid coordinates")
		return false
	}
	if u.Visibility != nil {
		switch *u.Visibility {
		case store.VisibilityTimeline, store.VisibilityArchive, store.VisibilityHidden, store.VisibilityLocked:
		default:
			writeError(w, http.StatusBadRequest, "Invalid visibility")
			return false
		}
	}
	owner := auth(r).user.ID
	if u.IsFavorite != nil {
		if err := s.store.SetFavorite(r.Context(), owner, ids, *u.IsFavorite); err != nil {
			internalError(w, r, err)
			return false
		}
	}
	if u.Visibility != nil {
		if err := s.store.SetVisibility(r.Context(), owner, ids, *u.Visibility); err != nil {
			internalError(w, r, err)
			return false
		}
	}
	if u.Latitude != nil {
		if err := s.store.SetCoordinates(r.Context(), owner, ids, *u.Latitude, *u.Longitude); err != nil {
			internalError(w, r, err)
			return false
		}
		for _, id := range ids {
			a, err := s.store.AssetByID(r.Context(), id)
			if err != nil || a.OwnerID != owner {
				continue
			}
			if err := s.library.WriteSidecarLocation(r.Context(), a, *u.Latitude, *u.Longitude); err != nil {
				slog.Warn("Unable to write location to sidecar", "asset", a.ID, "error", err)
			}
		}
		if s.config.Geocoder != nil {
			s.config.Geocoder.Notify()
		}
	}
	return true
}

func (s *Server) updateAsset(w http.ResponseWriter, r *http.Request) {
	a, ok := s.ownedAsset(w, r)
	if !ok {
		return
	}
	var req assetUpdate
	if !decodeJSON(w, r, &req) || !s.applyUpdate(w, r, []string{a.ID}, req) {
		return
	}
	updated, err := s.store.AssetByID(r.Context(), a.ID)
	if err != nil {
		internalError(w, r, err)
		return
	}
	dto := toAssetDTO(updated)
	s.sockets.Emit(updated.OwnerID, "on_asset_update", dto)
	writeJSON(w, http.StatusOK, dto)
}

func (s *Server) updateAssets(w http.ResponseWriter, r *http.Request) {
	var req struct {
		IDs []string `json:"ids"`
		assetUpdate
	}
	if !decodeJSON(w, r, &req) || !s.applyUpdate(w, r, req.IDs, req.assetUpdate) {
		return
	}
	s.assetsUpdated(r, req.IDs)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) deleteAssets(w http.ResponseWriter, r *http.Request) {
	var req struct {
		IDs   []string `json:"ids"`
		Force bool     `json:"force"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	owner := auth(r).user.ID
	if !req.Force {
		if err := s.store.TrashAssets(r.Context(), owner, req.IDs); err != nil {
			internalError(w, r, err)
			return
		}
		s.sockets.Emit(owner, "on_asset_trash", req.IDs)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	deleted, err := s.store.DeleteAssets(r.Context(), owner, req.IDs)
	if err != nil {
		internalError(w, r, err)
		return
	}
	for _, a := range deleted {
		s.library.Remove(a)
	}
	s.assetsDeleted(owner, deleted)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) restoreAssets(w http.ResponseWriter, r *http.Request) {
	var req struct {
		IDs []string `json:"ids"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if err := s.store.RestoreAssets(r.Context(), auth(r).user.ID, req.IDs); err != nil {
		internalError(w, r, err)
		return
	}
	s.sockets.Emit(auth(r).user.ID, "on_asset_restore", req.IDs)
	writeJSON(w, http.StatusOK, map[string]int{"count": len(req.IDs)})
}

func (s *Server) restoreTrash(w http.ResponseWriter, r *http.Request) {
	ids, err := s.store.RestoreTrash(r.Context(), auth(r).user.ID)
	if err != nil {
		internalError(w, r, err)
		return
	}
	if len(ids) > 0 {
		s.sockets.Emit(auth(r).user.ID, "on_asset_restore", ids)
	}
	writeJSON(w, http.StatusOK, map[string]int{"count": len(ids)})
}

func (s *Server) emptyTrash(w http.ResponseWriter, r *http.Request) {
	deleted, err := s.store.EmptyTrash(r.Context(), auth(r).user.ID)
	if err != nil {
		internalError(w, r, err)
		return
	}
	for _, a := range deleted {
		s.library.Remove(a)
	}
	s.assetsDeleted(auth(r).user.ID, deleted)
	writeJSON(w, http.StatusOK, map[string]int{"count": len(deleted)})
}

func (s *Server) assetStatistics(w http.ResponseWriter, r *http.Request) {
	f, ok := timelineFilter(w, r)
	if !ok {
		return
	}
	stats, err := s.store.Statistics(r.Context(), f)
	if err != nil {
		internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{
		"images": stats.Images,
		"videos": stats.Videos,
		"total":  stats.Images + stats.Videos,
	})
}

var browserImageTypes = map[string]bool{
	"image/jpeg": true,
	"image/png":  true,
	"image/webp": true,
	"image/gif":  true,
	"image/avif": true,
}

func (s *Server) assetThumbnail(w http.ResponseWriter, r *http.Request) {
	a, ok := s.ownedAsset(w, r)
	if !ok {
		return
	}
	size := r.URL.Query().Get("size")
	if size == "fullsize" && browserImageTypes[a.MimeType] {
		s.serveFile(w, r, s.library.Path(a.OriginalPath), a.MimeType, "")
		return
	}
	s.serveDerivative(w, r, a, size)
}

// serveDerivative serves the preview for "preview" and "fullsize", and the thumbnail otherwise.
func (s *Server) serveDerivative(w http.ResponseWriter, r *http.Request, a *store.Asset, size string) {
	if library.Kind(a) == media.KindUnknown {
		writeError(w, http.StatusNotFound, "Asset has no thumbnail")
		return
	}
	if a.ThumbnailPath == nil || a.PreviewPath == nil {
		var err error
		if a, err = s.library.EnsureDerivatives(r.Context(), a.ID); err != nil {
			internalError(w, r, err)
			return
		}
	}
	switch size {
	case "preview", "fullsize":
		s.serveFile(w, r, s.library.Path(*a.PreviewPath), "image/jpeg", "")
	default:
		s.serveFile(w, r, s.library.Path(*a.ThumbnailPath), "image/webp", "")
	}
}

func (s *Server) assetOriginal(w http.ResponseWriter, r *http.Request) {
	a, ok := s.ownedAsset(w, r)
	if !ok {
		return
	}
	s.serveFile(w, r, s.library.Path(a.OriginalPath), a.MimeType, a.OriginalFilename)
}

func (s *Server) assetPlayback(w http.ResponseWriter, r *http.Request) {
	a, ok := s.ownedAsset(w, r)
	if !ok {
		return
	}
	if a.Type != store.AssetTypeVideo {
		writeError(w, http.StatusBadRequest, "Asset is not a video")
		return
	}
	path, contentType := s.library.PlaybackPath(a)
	s.serveFile(w, r, path, contentType, "")
}

func (s *Server) serveFile(w http.ResponseWriter, r *http.Request, path, contentType, downloadName string) {
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			writeError(w, http.StatusNotFound, "File not found")
			return
		}
		internalError(w, r, err)
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		internalError(w, r, err)
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "private, max-age=86400, no-transform")
	if downloadName != "" {
		w.Header().Set("Content-Disposition", mime.FormatMediaType("inline", map[string]string{"filename": downloadName}))
	}
	http.ServeContent(w, r, "", info.ModTime(), f)
}
