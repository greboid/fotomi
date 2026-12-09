package api

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"g5d.dev/fotomi/internal/store"
)

// syncRequestTypes is in Immich's stream order. Types without data produce no output.
var syncRequestTypes = []string{
	"AuthUsersV1", "AuthUsersV2", "UsersV1", "PartnersV1", "AssetsV1", "AssetsV2", "StacksV1", "PartnerAssetsV1",
	"PartnerAssetsV2", "PartnerStacksV1", "AlbumAssetsV1", "AlbumAssetsV2", "AlbumsV1", "AlbumsV2", "AlbumUsersV1",
	"AlbumToAssetsV1", "AssetExifsV1", "AlbumAssetExifsV1", "AssetOcrV1", "PartnerAssetExifsV1", "MemoriesV1",
	"MemoriesV2", "MemoryToAssetsV1", "MemoryToAssetsV2", "PeopleV1", "AssetFacesV1", "AssetFacesV2",
	"AssetFacesV3", "UserMetadataV1", "AssetMetadataV1", "AssetEditsV1",
}

var syncEntityTypes = []string{
	"AuthUserV1", "AuthUserV2", "UserV1", "UserDeleteV1", "AssetV1", "AssetV2", "AssetDeleteV1", "AssetExifV1",
	"AssetEditV1", "AssetEditDeleteV1", "AssetMetadataV1", "AssetMetadataDeleteV1", "AssetOcrV1",
	"AssetOcrDeleteV1", "PartnerV1", "PartnerDeleteV1", "PartnerAssetV1", "PartnerAssetV2",
	"PartnerAssetBackfillV1", "PartnerAssetBackfillV2", "PartnerAssetDeleteV1", "PartnerAssetExifV1",
	"PartnerAssetExifBackfillV1", "PartnerStackBackfillV1", "PartnerStackDeleteV1", "PartnerStackV1", "AlbumV1",
	"AlbumV2", "AlbumDeleteV1", "AlbumUserV1", "AlbumUserBackfillV1", "AlbumUserDeleteV1", "AlbumAssetCreateV1",
	"AlbumAssetCreateV2", "AlbumAssetUpdateV1", "AlbumAssetUpdateV2", "AlbumAssetBackfillV1",
	"AlbumAssetBackfillV2", "AlbumAssetExifCreateV1", "AlbumAssetExifUpdateV1", "AlbumAssetExifBackfillV1",
	"AlbumToAssetV1", "AlbumToAssetDeleteV1", "AlbumToAssetBackfillV1", "MemoryV1", "MemoryV2", "MemoryDeleteV1",
	"MemoryToAssetV1", "MemoryToAssetV2", "MemoryToAssetDeleteV1", "StackV1", "StackDeleteV1", "PersonV1",
	"PersonDeleteV1", "AssetFaceV1", "AssetFaceV2", "AssetFaceV3", "AssetFaceDeleteV1", "UserMetadataV1",
	"UserMetadataDeleteV1", "SyncAckV1", "SyncResetV1", "SyncCompleteV1",
}

const syncResetType = "SyncResetV1"

// parseAck splits an ack of the form "Type|updateId[|extraId]".
func parseAck(ack string) (typ, updateID string) {
	typ, rest, _ := strings.Cut(ack, "|")
	updateID, _, _ = strings.Cut(rest, "|")
	return typ, updateID
}

type syncAckDTO struct {
	Type string `json:"type"`
	Ack  string `json:"ack"`
}

func (s *Server) getSyncAcks(w http.ResponseWriter, r *http.Request) {
	checkpoints, err := s.store.SyncCheckpoints(r.Context(), auth(r).session.ID)
	if err != nil {
		internalError(w, r, err)
		return
	}
	res := make([]syncAckDTO, 0, len(checkpoints))
	for typ, ack := range checkpoints {
		res = append(res, syncAckDTO{Type: typ, Ack: ack})
	}
	slices.SortFunc(res, func(a, b syncAckDTO) int { return strings.Compare(a.Type, b.Type) })
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) setSyncAcks(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Acks []string `json:"acks"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	session := auth(r).session.ID
	checkpoints := map[string]string{}
	for _, ack := range req.Acks {
		typ, _ := parseAck(ack)
		if typ == syncResetType {
			if err := s.store.ResetSyncProgress(r.Context(), session); err != nil {
				internalError(w, r, err)
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if !slices.Contains(syncEntityTypes, typ) {
			writeError(w, http.StatusBadRequest, "Invalid ack type: "+typ)
			return
		}
		checkpoints[typ] = ack
	}
	if err := s.store.SetSyncCheckpoints(r.Context(), session, checkpoints); err != nil {
		internalError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) deleteSyncAcks(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Types []string `json:"types"`
	}
	if r.ContentLength != 0 && !decodeJSON(w, r, &req) {
		return
	}
	for _, typ := range req.Types {
		if !slices.Contains(syncEntityTypes, typ) {
			writeError(w, http.StatusBadRequest, "Invalid ack type: "+typ)
			return
		}
	}
	if err := s.store.DeleteSyncCheckpoints(r.Context(), auth(r).session.ID, req.Types); err != nil {
		internalError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type syncWriter struct {
	w *bufio.Writer
}

func (sw *syncWriter) send(typ string, data any, updateID string) error {
	line, err := json.Marshal(map[string]any{"type": typ, "data": data, "ack": typ + "|" + updateID})
	if err != nil {
		return err
	}
	if _, err := sw.w.Write(line); err != nil {
		return err
	}
	return sw.w.WriteByte('\n')
}

type syncStream struct {
	*syncWriter
	user        *store.User
	nowID       string
	checkpoints map[string]string
}

func (st *syncStream) since(entityType string) store.SyncRange {
	_, after := parseAck(st.checkpoints[entityType])
	return store.SyncRange{After: after, Before: st.nowID}
}

func (s *Server) syncStream(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Types []string `json:"types"`
		Reset bool     `json:"reset"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	for _, typ := range req.Types {
		if !slices.Contains(syncRequestTypes, typ) {
			writeError(w, http.StatusBadRequest, "Invalid sync type: "+typ)
			return
		}
	}

	ctx := r.Context()
	info := auth(r)
	if req.Reset {
		if err := s.store.ResetSyncProgress(ctx, info.session.ID); err != nil {
			internalError(w, r, err)
			return
		}
		info.session.IsPendingSyncReset = false
	}
	checkpoints, err := s.store.SyncCheckpoints(ctx, info.session.ID)
	if err != nil {
		internalError(w, r, err)
		return
	}

	w.Header().Set("Content-Type", "application/jsonlines+json")
	w.WriteHeader(http.StatusOK)
	sw := &syncWriter{w: bufio.NewWriterSize(w, 64<<10)}
	defer func() { _ = sw.w.Flush() }()

	if info.session.IsPendingSyncReset {
		_ = sw.send(syncResetType, struct{}{}, "reset")
		return
	}

	st := &syncStream{syncWriter: sw, user: info.user, nowID: s.store.SyncNow(), checkpoints: checkpoints}
	handlers := map[string]func(context.Context, *syncStream) error{
		"AuthUsersV2":     s.syncAuthUsers,
		"UsersV1":         s.syncUsers,
		"AssetsV2":        s.syncAssets,
		"AssetExifsV1":    s.syncAssetExifs,
		"AssetOcrV1":      s.syncAssetOCR,
		"AlbumsV1":        s.syncAlbums("AlbumV1"),
		"AlbumsV2":        s.syncAlbums("AlbumV2"),
		"AlbumUsersV1":    s.syncAlbumUsers,
		"AlbumToAssetsV1": s.syncAlbumToAssets,
		"PeopleV1":        s.syncPeople,
		"AssetFacesV1":    s.syncAssetFaces("AssetFaceV1"),
		"AssetFacesV2":    s.syncAssetFaces("AssetFaceV2"),
		"AssetFacesV3":    s.syncAssetFaces("AssetFaceV3"),
	}
	for _, typ := range syncRequestTypes {
		handler, ok := handlers[typ]
		if !ok || !slices.Contains(req.Types, typ) {
			continue
		}
		if err := handler(ctx, st); err != nil {
			// The status has already been sent; the missing SyncCompleteV1 tells the client the stream failed.
			slog.Error("Sync stream failed", "type", typ, "user", info.user.ID, "error", err)
			return
		}
	}
	if err := sw.send("SyncCompleteV1", struct{}{}, st.nowID); err != nil {
		slog.Debug("Unable to finish sync stream", "error", err)
	}
}

type syncUserV1 struct {
	ID               string  `json:"id"`
	Name             string  `json:"name"`
	Email            string  `json:"email"`
	AvatarColor      *string `json:"avatarColor"`
	DeletedAt        *string `json:"deletedAt"`
	HasProfileImage  bool    `json:"hasProfileImage"`
	ProfileChangedAt string  `json:"profileChangedAt"`
}

type syncAuthUserV2 struct {
	syncUserV1
	IsAdmin           bool    `json:"isAdmin"`
	OAuthID           *string `json:"oauthId"`
	PinCode           *string `json:"pinCode"`
	StorageLabel      *string `json:"storageLabel"`
	QuotaSizeInBytes  *int64  `json:"quotaSizeInBytes"`
	QuotaUsageInBytes int64   `json:"quotaUsageInBytes"`
}

func toSyncUser(u *store.User) syncUserV1 {
	return syncUserV1{
		ID:               u.ID,
		Name:             u.Name,
		Email:            u.Email,
		ProfileChangedAt: formatJSONTime(u.CreatedAt),
	}
}

func (s *Server) syncAuthUsers(ctx context.Context, st *syncStream) error {
	const typ = "AuthUserV2"
	return s.store.SyncUsers(ctx, st.user.ID, st.since(typ), func(u *store.User) error {
		dto := syncAuthUserV2{syncUserV1: toSyncUser(u), IsAdmin: u.IsAdmin}
		if u.OAuthID != "" {
			dto.OAuthID = &u.OAuthID
		}
		return st.send(typ, dto, u.UpdateID)
	})
}

func (s *Server) syncUsers(ctx context.Context, st *syncStream) error {
	const typ = "UserV1"
	return s.store.SyncUsers(ctx, "", st.since(typ), func(u *store.User) error {
		return st.send(typ, toSyncUser(u), u.UpdateID)
	})
}

type syncAssetV2 struct {
	ID               string  `json:"id"`
	OwnerID          string  `json:"ownerId"`
	OriginalFileName string  `json:"originalFileName"`
	Thumbhash        *string `json:"thumbhash"`
	Checksum         string  `json:"checksum"`
	FileCreatedAt    string  `json:"fileCreatedAt"`
	FileModifiedAt   string  `json:"fileModifiedAt"`
	LocalDateTime    string  `json:"localDateTime"`
	CreatedAt        string  `json:"createdAt"`
	Duration         *int64  `json:"duration"`
	Type             string  `json:"type"`
	DeletedAt        *string `json:"deletedAt"`
	IsFavorite       bool    `json:"isFavorite"`
	Visibility       string  `json:"visibility"`
	LivePhotoVideoID *string `json:"livePhotoVideoId"`
	StackID          *string `json:"stackId"`
	LibraryID        *string `json:"libraryId"`
	Width            *int    `json:"width"`
	Height           *int    `json:"height"`
	IsEdited         bool    `json:"isEdited"`
}

func (s *Server) syncAssets(ctx context.Context, st *syncStream) error {
	const deleteType, upsertType = "AssetDeleteV1", "AssetV2"
	err := s.store.SyncAssetDeletions(ctx, st.user.ID, st.since(deleteType), func(d store.AssetDeletion) error {
		return st.send(deleteType, map[string]string{"assetId": d.AssetID}, d.ID)
	})
	if err != nil {
		return err
	}
	return s.store.SyncAssets(ctx, st.user.ID, st.since(upsertType), func(a *store.Asset) error {
		return st.send(upsertType, toSyncAssetV2(a), a.UpdateID)
	})
}

func toSyncAssetV2(a *store.Asset) syncAssetV2 {
	dto := syncAssetV2{
		ID:               a.ID,
		OwnerID:          a.OwnerID,
		OriginalFileName: a.OriginalFilename,
		Checksum:         base64.StdEncoding.EncodeToString(a.Checksum),
		FileCreatedAt:    formatJSONTime(a.FileCreatedAt),
		FileModifiedAt:   formatJSONTime(a.FileModifiedAt),
		LocalDateTime:    formatJSONTime(a.LocalDateTime),
		CreatedAt:        formatJSONTime(a.CreatedAt),
		Duration:         a.Duration,
		Type:             a.Type,
		IsFavorite:       a.IsFavorite,
		Visibility:       a.Visibility,
		LivePhotoVideoID: a.LivePhotoVideoID,
		Width:            a.Width,
		Height:           a.Height,
	}
	if len(a.Thumbhash) > 0 {
		t := base64.StdEncoding.EncodeToString(a.Thumbhash)
		dto.Thumbhash = &t
	}
	if a.DeletedAt != nil {
		t := formatJSONTime(*a.DeletedAt)
		dto.DeletedAt = &t
	}
	return dto
}

type syncAssetExifV1 struct {
	AssetID            string   `json:"assetId"`
	Description        *string  `json:"description"`
	ExifImageWidth     *int     `json:"exifImageWidth"`
	ExifImageHeight    *int     `json:"exifImageHeight"`
	FileSizeInByte     int64    `json:"fileSizeInByte"`
	Orientation        *string  `json:"orientation"`
	DateTimeOriginal   *string  `json:"dateTimeOriginal"`
	ModifyDate         *string  `json:"modifyDate"`
	TimeZone           *string  `json:"timeZone"`
	Latitude           *float64 `json:"latitude"`
	Longitude          *float64 `json:"longitude"`
	ProjectionType     *string  `json:"projectionType"`
	City               *string  `json:"city"`
	State              *string  `json:"state"`
	Country            *string  `json:"country"`
	Make               *string  `json:"make"`
	Model              *string  `json:"model"`
	LensModel          *string  `json:"lensModel"`
	FNumber            *float64 `json:"fNumber"`
	FocalLength        *float64 `json:"focalLength"`
	Iso                *int     `json:"iso"`
	ExposureTime       *string  `json:"exposureTime"`
	ProfileDescription *string  `json:"profileDescription"`
	Rating             *int     `json:"rating"`
	Fps                *float64 `json:"fps"`
}

// Exif shares the asset's update ID but is acknowledged separately.
func (s *Server) syncAssetExifs(ctx context.Context, st *syncStream) error {
	const typ = "AssetExifV1"
	return s.store.SyncAssets(ctx, st.user.ID, st.since(typ), func(a *store.Asset) error {
		return st.send(typ, toSyncAssetExif(a), a.UpdateID)
	})
}

func toSyncAssetExif(a *store.Asset) syncAssetExifV1 {
	created, modified := formatJSONTime(a.FileCreatedAt), formatJSONTime(a.FileModifiedAt)
	return syncAssetExifV1{
		AssetID:          a.ID,
		ExifImageWidth:   a.Width,
		ExifImageHeight:  a.Height,
		FileSizeInByte:   a.FileSize,
		DateTimeOriginal: &created,
		ModifyDate:       &modified,
		Latitude:         a.Latitude,
		Longitude:        a.Longitude,
		City:             a.City,
		State:            a.State,
		Country:          a.Country,
		Make:             a.Make,
		Model:            a.Model,
	}
}

type syncAlbumV2 struct {
	ID                string  `json:"id"`
	Name              string  `json:"name"`
	Description       string  `json:"description"`
	CreatedAt         string  `json:"createdAt"`
	UpdatedAt         string  `json:"updatedAt"`
	ThumbnailAssetID  *string `json:"thumbnailAssetId"`
	IsActivityEnabled bool    `json:"isActivityEnabled"`
	Order             string  `json:"order"`
}

type syncAlbumV1 struct {
	syncAlbumV2
	OwnerID string `json:"ownerId"`
}

func (s *Server) syncAlbums(upsertType string) func(context.Context, *syncStream) error {
	return func(ctx context.Context, st *syncStream) error {
		const deleteType = "AlbumDeleteV1"
		err := s.store.SyncAlbumDeletions(ctx, st.user.ID, st.since(deleteType), func(d store.Deletion) error {
			return st.send(deleteType, map[string]string{"albumId": d.EntityID}, d.ID)
		})
		if err != nil {
			return err
		}
		return s.store.SyncAlbums(ctx, st.user.ID, st.since(upsertType), func(al *store.Album) error {
			v2 := syncAlbumV2{
				ID:                al.ID,
				Name:              al.Name,
				Description:       al.Description,
				CreatedAt:         formatJSONTime(al.CreatedAt),
				UpdatedAt:         formatJSONTime(al.UpdatedAt),
				ThumbnailAssetID:  al.ThumbnailAssetID,
				IsActivityEnabled: al.IsActivityEnabled,
				Order:             al.Order,
			}
			if upsertType == "AlbumV1" {
				return st.send(upsertType, syncAlbumV1{syncAlbumV2: v2, OwnerID: al.OwnerID}, al.UpdateID)
			}
			return st.send(upsertType, v2, al.UpdateID)
		})
	}
}

// syncAlbumUsers sends only owners, as albums cannot be shared.
func (s *Server) syncAlbumUsers(ctx context.Context, st *syncStream) error {
	const upsertType = "AlbumUserV1"
	return s.store.SyncAlbumOwners(ctx, st.user.ID, st.since(upsertType), func(albumID, createID string) error {
		return st.send(upsertType, map[string]string{"albumId": albumID, "userId": st.user.ID, "role": "owner"}, createID)
	})
}

func (s *Server) syncAlbumToAssets(ctx context.Context, st *syncStream) error {
	const deleteType, upsertType = "AlbumToAssetDeleteV1", "AlbumToAssetV1"
	err := s.store.SyncAlbumAssetDeletions(ctx, st.user.ID, st.since(deleteType), func(d store.Deletion) error {
		return st.send(deleteType, map[string]string{"albumId": d.EntityID, "assetId": d.AssetID}, d.ID)
	})
	if err != nil {
		return err
	}
	return s.store.SyncAlbumAssets(ctx, st.user.ID, st.since(upsertType), func(aa store.AlbumAsset) error {
		return st.send(upsertType, map[string]string{"albumId": aa.AlbumID, "assetId": aa.AssetID}, aa.UpdateID)
	})
}

type syncPersonV1 struct {
	ID          string  `json:"id"`
	OwnerID     string  `json:"ownerId"`
	Name        string  `json:"name"`
	BirthDate   *string `json:"birthDate"`
	Color       *string `json:"color"`
	IsHidden    bool    `json:"isHidden"`
	IsFavorite  bool    `json:"isFavorite"`
	FaceAssetID *string `json:"faceAssetId"`
	CreatedAt   string  `json:"createdAt"`
	UpdatedAt   string  `json:"updatedAt"`
}

func (s *Server) syncPeople(ctx context.Context, st *syncStream) error {
	const deleteType, upsertType = "PersonDeleteV1", "PersonV1"
	err := s.store.SyncPersonDeletions(ctx, st.user.ID, st.since(deleteType), func(d store.Deletion) error {
		return st.send(deleteType, map[string]string{"personId": d.EntityID}, d.ID)
	})
	if err != nil {
		return err
	}
	return s.store.SyncPeople(ctx, st.user.ID, st.since(upsertType), func(p *store.Person) error {
		return st.send(upsertType, syncPersonV1{
			ID:          p.ID,
			OwnerID:     p.OwnerID,
			Name:        p.Name,
			BirthDate:   p.BirthDate,
			Color:       p.Color,
			IsHidden:    p.IsHidden,
			IsFavorite:  p.IsFavorite,
			FaceAssetID: p.FaceID,
			CreatedAt:   formatJSONTime(p.CreatedAt),
			UpdatedAt:   formatJSONTime(p.UpdatedAt),
		}, p.UpdateID)
	})
}

type syncAssetFaceV1 struct {
	ID            string  `json:"id"`
	AssetID       string  `json:"assetId"`
	PersonID      *string `json:"personId"`
	ImageWidth    int     `json:"imageWidth"`
	ImageHeight   int     `json:"imageHeight"`
	BoundingBoxX1 int     `json:"boundingBoxX1"`
	BoundingBoxY1 int     `json:"boundingBoxY1"`
	BoundingBoxX2 int     `json:"boundingBoxX2"`
	BoundingBoxY2 int     `json:"boundingBoxY2"`
	SourceType    string  `json:"sourceType"`
}

type syncAssetFaceV3 struct {
	syncAssetFaceV1
	DeletedAt *string `json:"deletedAt"`
	IsVisible bool    `json:"isVisible"`
}

// AssetFaceV2 has the V3 shape.
func (s *Server) syncAssetFaces(upsertType string) func(context.Context, *syncStream) error {
	return func(ctx context.Context, st *syncStream) error {
		const deleteType = "AssetFaceDeleteV1"
		err := s.store.SyncFaceDeletions(ctx, st.user.ID, st.since(deleteType), func(d store.Deletion) error {
			return st.send(deleteType, map[string]string{"assetFaceId": d.EntityID}, d.ID)
		})
		if err != nil {
			return err
		}
		return s.store.SyncFaces(ctx, st.user.ID, st.since(upsertType), func(f *store.AssetFace) error {
			v1 := syncAssetFaceV1{
				ID:            f.ID,
				AssetID:       f.AssetID,
				PersonID:      f.PersonID,
				ImageWidth:    f.ImageWidth,
				ImageHeight:   f.ImageHeight,
				BoundingBoxX1: f.X1,
				BoundingBoxY1: f.Y1,
				BoundingBoxX2: f.X2,
				BoundingBoxY2: f.Y2,
				SourceType:    f.SourceType,
			}
			if upsertType == "AssetFaceV1" {
				return st.send(upsertType, v1, f.UpdateID)
			}
			return st.send(upsertType, syncAssetFaceV3{syncAssetFaceV1: v1, IsVisible: true}, f.UpdateID)
		})
	}
}

type syncAssetOCRV1 struct {
	ocrDTO
	IsVisible bool `json:"isVisible"`
}

func (s *Server) syncAssetOCR(ctx context.Context, st *syncStream) error {
	const deleteType, upsertType = "AssetOcrDeleteV1", "AssetOcrV1"
	err := s.store.SyncOCRDeletions(ctx, st.user.ID, st.since(deleteType), func(d store.Deletion) error {
		return st.send(deleteType, map[string]string{"id": d.EntityID, "assetId": d.AssetID, "deletedAt": formatJSONTime(d.At)}, d.ID)
	})
	if err != nil {
		return err
	}
	return s.store.SyncOCR(ctx, st.user.ID, st.since(upsertType), func(t *store.OCRText) error {
		return st.send(upsertType, syncAssetOCRV1{ocrDTO: toOCRDTO(t), IsVisible: true}, t.UpdateID)
	})
}
