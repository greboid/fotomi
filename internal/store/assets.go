package store

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"time"
)

const (
	AssetTypeImage = "IMAGE"
	AssetTypeVideo = "VIDEO"
	AssetTypeOther = "OTHER"

	VisibilityTimeline = "timeline"
	VisibilityArchive  = "archive"
	VisibilityHidden   = "hidden"
	VisibilityLocked   = "locked"
)

var ErrDuplicate = errors.New("duplicate asset")

type Asset struct {
	ID               string
	OwnerID          string
	DeviceAssetID    string
	DeviceID         string
	Type             string
	OriginalPath     string
	OriginalFilename string
	MimeType         string
	FileSize         int64
	Checksum         []byte // SHA-1, as used by the Immich clients
	SHA256           []byte
	FileCreatedAt    time.Time
	FileModifiedAt   time.Time
	// LocalDateTime is the wall-clock time the asset was captured, stored as if it were UTC.
	LocalDateTime time.Time
	// Duration is in milliseconds, and nil for images.
	Duration      *int64
	IsFavorite    bool
	Visibility    string
	Width         *int
	Height        *int
	Thumbhash     []byte
	ThumbnailPath *string
	PreviewPath   *string
	Make          *string
	Model         *string
	Latitude      *float64
	Longitude     *float64
	CreatedAt     time.Time
	UpdatedAt     time.Time
	DeletedAt     *time.Time
	// LivePhotoVideoID links a still image to the motion part of a live photo.
	LivePhotoVideoID *string
	// UpdateID is a UUIDv7 that changes on every modification, used to order sync updates.
	UpdateID    string
	DuplicateID *string
	// City, State and Country are set by reverse geocoding.
	City    *string
	State   *string
	Country *string
	// SidecarPath is the XMP sidecar, relative to the data directory.
	SidecarPath *string
	// EncodedVideoPath is the transcoded video, relative to the data directory.
	EncodedVideoPath *string
	// TranscodeKey records the settings the video was last processed with.
	TranscodeKey *string
}

func (a *Asset) LocalOffsetHours() float64 {
	return a.LocalDateTime.Sub(a.FileCreatedAt).Hours()
}

const assetColumns = `id, owner_id, device_asset_id, device_id, type, original_path, original_filename, mime_type,
	file_size, checksum, sha256, file_created_at, file_modified_at, local_date_time, duration, is_favorite, visibility,
	width, height, thumbhash, thumbnail_path, preview_path, make, model, latitude, longitude, created_at, updated_at,
	deleted_at, live_photo_video_id, update_id, duplicate_id, city, state, country, sidecar_path,
	encoded_video_path, transcode_key`

func scanAsset(row interface{ Scan(...any) error }) (*Asset, error) {
	var a Asset
	var fileCreated, fileModified, localDate, created, updated string
	var deleted sql.NullString
	var width, height sql.NullInt64
	err := row.Scan(&a.ID, &a.OwnerID, &a.DeviceAssetID, &a.DeviceID, &a.Type, &a.OriginalPath, &a.OriginalFilename,
		&a.MimeType, &a.FileSize, &a.Checksum, &a.SHA256, &fileCreated, &fileModified, &localDate, &a.Duration,
		&a.IsFavorite, &a.Visibility, &width, &height, &a.Thumbhash, &a.ThumbnailPath, &a.PreviewPath, &a.Make,
		&a.Model, &a.Latitude, &a.Longitude, &created, &updated, &deleted, &a.LivePhotoVideoID, &a.UpdateID, &a.DuplicateID,
		&a.City, &a.State, &a.Country, &a.SidecarPath, &a.EncodedVideoPath, &a.TranscodeKey)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	a.FileCreatedAt = parseTime(fileCreated)
	a.FileModifiedAt = parseTime(fileModified)
	a.LocalDateTime = parseTime(localDate)
	a.CreatedAt = parseTime(created)
	a.UpdatedAt = parseTime(updated)
	a.DeletedAt = parseNullTime(deleted)
	if width.Valid {
		w := int(width.Int64)
		a.Width = &w
	}
	if height.Valid {
		h := int(height.Int64)
		a.Height = &h
	}
	return &a, nil
}

func scanAssets(rows *sql.Rows, err error) ([]*Asset, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var assets []*Asset
	for rows.Next() {
		a, err := scanAsset(rows)
		if err != nil {
			return nil, err
		}
		assets = append(assets, a)
	}
	return assets, rows.Err()
}

// CreateAsset returns the existing asset and ErrDuplicate if the owner already has the checksum.
func (s *Store) CreateAsset(ctx context.Context, a *Asset) (*Asset, error) {
	now := time.Now().UTC().Truncate(time.Millisecond)
	a.CreatedAt = now
	a.UpdatedAt = now
	if a.Visibility == "" {
		a.Visibility = VisibilityTimeline
	}
	err := s.write(ctx, func(tx *sql.Tx) error {
		a.UpdateID = newUpdateID()
		_, err := tx.ExecContext(ctx, "INSERT INTO assets ("+assetColumns+`) VALUES
			(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			a.ID, a.OwnerID, a.DeviceAssetID, a.DeviceID, a.Type, a.OriginalPath, a.OriginalFilename, a.MimeType,
			a.FileSize, a.Checksum, a.SHA256, formatTime(a.FileCreatedAt), formatTime(a.FileModifiedAt),
			formatTime(a.LocalDateTime), a.Duration, a.IsFavorite, a.Visibility, a.Width, a.Height, a.Thumbhash,
			a.ThumbnailPath, a.PreviewPath, a.Make, a.Model, a.Latitude, a.Longitude, formatTime(now), formatTime(now),
			nil, a.LivePhotoVideoID, a.UpdateID, a.DuplicateID, a.City, a.State, a.Country, a.SidecarPath,
			a.EncodedVideoPath, a.TranscodeKey,
		)
		return err
	})
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE constraint failed") {
			existing, lookupErr := s.AssetByChecksum(ctx, a.OwnerID, a.Checksum)
			if lookupErr != nil {
				return nil, lookupErr
			}
			return existing, ErrDuplicate
		}
		return nil, err
	}
	return a, nil
}

func (s *Store) AssetByID(ctx context.Context, id string) (*Asset, error) {
	return scanAsset(s.db.QueryRowContext(ctx, "SELECT "+assetColumns+" FROM assets WHERE id = ?", id))
}

func (s *Store) AssetByChecksum(ctx context.Context, ownerID string, checksum []byte) (*Asset, error) {
	return scanAsset(s.db.QueryRowContext(ctx,
		"SELECT "+assetColumns+" FROM assets WHERE owner_id = ? AND checksum = ?", ownerID, checksum))
}

// Keyed by string(checksum).
func (s *Store) AssetsByChecksum(ctx context.Context, ownerID string, checksums [][]byte) (map[string]*Asset, error) {
	result := make(map[string]*Asset, len(checksums))
	for chunk := range slices.Chunk(checksums, 500) {
		args := make([]any, 0, len(chunk)+1)
		args = append(args, ownerID)
		for _, c := range chunk {
			args = append(args, c)
		}
		assets, err := scanAssets(s.db.QueryContext(ctx,
			"SELECT "+assetColumns+" FROM assets WHERE owner_id = ? AND checksum IN ("+placeholders(len(chunk))+")",
			args...))
		if err != nil {
			return nil, err
		}
		for _, a := range assets {
			result[string(a.Checksum)] = a
		}
	}
	return result, nil
}

func (s *Store) ExistingDeviceAssetIDs(ctx context.Context, ownerID, deviceID string, deviceAssetIDs []string) ([]string, error) {
	existing := []string{}
	for chunk := range slices.Chunk(deviceAssetIDs, 500) {
		args := make([]any, 0, len(chunk)+2)
		args = append(args, ownerID, deviceID)
		for _, id := range chunk {
			args = append(args, id)
		}
		rows, err := s.db.QueryContext(ctx,
			"SELECT device_asset_id FROM assets WHERE owner_id = ? AND device_id = ? AND device_asset_id IN ("+
				placeholders(len(chunk))+")", args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				_ = rows.Close()
				return nil, err
			}
			existing = append(existing, id)
		}
		if err := rows.Close(); err != nil {
			return nil, err
		}
	}
	return existing, nil
}

type Derivatives struct {
	ThumbnailPath string
	PreviewPath   string
	Thumbhash     []byte
	Width         int
	Height        int
}

func (s *Store) SetDerivatives(ctx context.Context, id string, d Derivatives) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE assets SET thumbnail_path = ?, preview_path = ?, thumbhash = ?,
			width = ?, height = ?, updated_at = ?, update_id = ? WHERE id = ?`,
			d.ThumbnailPath, d.PreviewPath, d.Thumbhash, d.Width, d.Height, formatTime(time.Now()), newUpdateID(), id)
		return err
	})
}

func (s *Store) AssetIDsMissingDerivatives(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT id FROM assets WHERE thumbnail_path IS NULL AND type IN (?, ?) ORDER BY created_at",
		AssetTypeImage, AssetTypeVideo)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// VideosNeedingTranscode returns videos not yet processed with the settings identified by key.
func (s *Store) VideosNeedingTranscode(ctx context.Context, key string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT id FROM assets WHERE type = ? AND transcode_key IS NOT ? ORDER BY created_at",
		AssetTypeVideo, key)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// SetEncodedVideo does not change the update ID, as clients never see the path. It returns ErrNotFound if the
// asset no longer exists.
func (s *Store) SetEncodedVideo(ctx context.Context, id string, path *string, key string) error {
	res, err := s.db.ExecContext(ctx, "UPDATE assets SET encoded_video_path = ?, transcode_key = ? WHERE id = ?",
		path, key, id)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return ErrNotFound
	}
	return nil
}

type TimelineFilter struct {
	OwnerID    string
	Visibility string
	IsFavorite *bool
	IsTrashed  bool
	Descending bool
	PersonID   string
	AlbumID    string
}

func (f TimelineFilter) where() (string, []any) {
	clauses := []string{"owner_id = ?"}
	args := []any{f.OwnerID}
	if f.IsTrashed {
		clauses = append(clauses, "deleted_at IS NOT NULL")
	} else {
		clauses = append(clauses, "deleted_at IS NULL")
	}
	visibility := f.Visibility
	switch {
	case visibility != "":
		clauses = append(clauses, "visibility = ?")
		args = append(args, visibility)
	case f.AlbumID != "":
		clauses = append(clauses, "visibility IN (?, ?)")
		args = append(args, VisibilityTimeline, VisibilityArchive)
	case !f.IsTrashed:
		clauses = append(clauses, "visibility = ?")
		args = append(args, VisibilityTimeline)
	}
	if f.AlbumID != "" {
		clauses = append(clauses, "id IN (SELECT asset_id FROM album_assets WHERE album_id = ?)")
		args = append(args, f.AlbumID)
	}
	if f.IsFavorite != nil {
		clauses = append(clauses, "is_favorite = ?")
		args = append(args, *f.IsFavorite)
	}
	if f.PersonID != "" {
		clauses = append(clauses, "id IN (SELECT asset_id FROM asset_faces WHERE person_id = ?)")
		args = append(args, f.PersonID)
	}
	return strings.Join(clauses, " AND "), args
}

func (f TimelineFilter) order() string {
	if f.Descending {
		return "DESC"
	}
	return "ASC"
}

type TimeBucket struct {
	// Start is the first day of the bucket's month, formatted as YYYY-MM-DD.
	Start string
	Count int
}

func (s *Store) TimeBuckets(ctx context.Context, f TimelineFilter) ([]TimeBucket, error) {
	where, args := f.where()
	rows, err := s.db.QueryContext(ctx, `SELECT substr(local_date_time, 1, 7) || '-01' AS bucket, COUNT(*)
		FROM assets WHERE `+where+` GROUP BY bucket ORDER BY bucket `+f.order(), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	buckets := []TimeBucket{}
	for rows.Next() {
		var b TimeBucket
		if err := rows.Scan(&b.Start, &b.Count); err != nil {
			return nil, err
		}
		buckets = append(buckets, b)
	}
	return buckets, rows.Err()
}

func (s *Store) BucketAssets(ctx context.Context, f TimelineFilter, month time.Time) ([]*Asset, error) {
	where, args := f.where()
	start := time.Date(month.Year(), month.Month(), 1, 0, 0, 0, 0, time.UTC)
	args = append(args, formatTime(start), formatTime(start.AddDate(0, 1, 0)))
	assets, err := scanAssets(s.db.QueryContext(ctx, "SELECT "+assetColumns+" FROM assets WHERE "+where+
		" AND local_date_time >= ? AND local_date_time < ? ORDER BY local_date_time "+f.order()+", id", args...))
	if assets == nil {
		assets = []*Asset{}
	}
	return assets, err
}

func (s *Store) TrashAssets(ctx context.Context, ownerID string, ids []string) error {
	return s.updateOwned(ctx, ownerID, ids, "deleted_at = ?", formatTime(time.Now()))
}

func (s *Store) RestoreAssets(ctx context.Context, ownerID string, ids []string) error {
	return s.updateOwned(ctx, ownerID, ids, "deleted_at = NULL")
}

func (s *Store) RestoreTrash(ctx context.Context, ownerID string) ([]string, error) {
	ids, err := s.trashedIDs(ctx, ownerID)
	if err != nil {
		return nil, err
	}
	return ids, s.RestoreAssets(ctx, ownerID, ids)
}

func (s *Store) EmptyTrash(ctx context.Context, ownerID string) ([]*Asset, error) {
	ids, err := s.trashedIDs(ctx, ownerID)
	if err != nil {
		return nil, err
	}
	return s.DeleteAssets(ctx, ownerID, ids)
}

func (s *Store) trashedIDs(ctx context.Context, ownerID string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT id FROM assets WHERE owner_id = ? AND deleted_at IS NOT NULL", ownerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (s *Store) SetFavorite(ctx context.Context, ownerID string, ids []string, favorite bool) error {
	return s.updateOwned(ctx, ownerID, ids, "is_favorite = ?", favorite)
}

// SetSidecarPath does not change the update ID, as clients never see the path.
func (s *Store) SetSidecarPath(ctx context.Context, id, path string) error {
	_, err := s.db.ExecContext(ctx, "UPDATE assets SET sidecar_path = ? WHERE id = ?", path, id)
	return err
}

// SetCoordinates clears the place names so the assets are geocoded again.
func (s *Store) SetCoordinates(ctx context.Context, ownerID string, ids []string, lat, lon float64) error {
	return s.updateOwned(ctx, ownerID, ids, "latitude = ?, longitude = ?, city = NULL, state = NULL, country = NULL, geocoded = 0", lat, lon)
}

func (s *Store) SetVisibility(ctx context.Context, ownerID string, ids []string, visibility string) error {
	return s.updateOwned(ctx, ownerID, ids, "visibility = ?", visibility)
}

// Each row gets its own update ID, so a sync client that acknowledges part of a batch cannot skip the rest.
func (s *Store) updateOwned(ctx context.Context, ownerID string, ids []string, set string, setArgs ...any) error {
	now := formatTime(time.Now())
	return s.write(ctx, func(tx *sql.Tx) error {
		stmt, err := tx.PrepareContext(ctx, "UPDATE assets SET "+set+
			", updated_at = ?, update_id = ? WHERE owner_id = ? AND id = ?")
		if err != nil {
			return err
		}
		defer stmt.Close()
		for _, id := range ids {
			args := append(slices.Clone(setArgs), now, newUpdateID(), ownerID, id)
			if _, err := stmt.ExecContext(ctx, args...); err != nil {
				return err
			}
		}
		return nil
	})
}

// Deletions are recorded for sync clients.
func (s *Store) DeleteAssets(ctx context.Context, ownerID string, ids []string) ([]*Asset, error) {
	var deleted []*Asset
	now := formatTime(time.Now())
	err := s.write(ctx, func(tx *sql.Tx) error {
		for chunk := range slices.Chunk(ids, 500) {
			args := []any{ownerID}
			for _, id := range chunk {
				args = append(args, id)
			}
			if err := removeAssetsFromAlbums(ctx, tx, ownerID, chunk); err != nil {
				return err
			}
			assets, err := scanAssets(tx.QueryContext(ctx, "DELETE FROM assets WHERE owner_id = ? AND id IN ("+
				placeholders(len(chunk))+") RETURNING "+assetColumns, args...))
			if err != nil {
				return err
			}
			for _, a := range assets {
				if _, err := tx.ExecContext(ctx,
					"INSERT INTO asset_audit (id, asset_id, owner_id, deleted_at) VALUES (?, ?, ?, ?)",
					newUpdateID(), a.ID, a.OwnerID, now); err != nil {
					return err
				}
			}
			deleted = append(deleted, assets...)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return deleted, nil
}

type GeocodeRequest struct {
	ID        string
	Latitude  float64
	Longitude float64
}

func (s *Store) AssetsNeedingGeocoding(ctx context.Context, limit int) ([]GeocodeRequest, error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT id, latitude, longitude FROM assets WHERE latitude IS NOT NULL AND longitude IS NOT NULL AND geocoded = 0 LIMIT ?", limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var reqs []GeocodeRequest
	for rows.Next() {
		var r GeocodeRequest
		if err := rows.Scan(&r.ID, &r.Latitude, &r.Longitude); err != nil {
			return nil, err
		}
		reqs = append(reqs, r)
	}
	return reqs, rows.Err()
}

type Location struct {
	City    *string
	State   *string
	Country *string
	// SidecarPath is the XMP sidecar, relative to the data directory.
	SidecarPath *string
}

// SetLocations marks the assets as geocoded. Keyed by asset ID.
func (s *Store) SetLocations(ctx context.Context, locations map[string]Location) error {
	now := formatTime(time.Now())
	return s.write(ctx, func(tx *sql.Tx) error {
		stmt, err := tx.PrepareContext(ctx, `UPDATE assets SET city = ?, state = ?, country = ?, geocoded = 1,
			updated_at = ?, update_id = ? WHERE id = ?`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		for id, l := range locations {
			if _, err := stmt.ExecContext(ctx, l.City, l.State, l.Country, now, newUpdateID(), id); err != nil {
				return err
			}
		}
		return nil
	})
}

type MapMarker struct {
	ID        string
	Latitude  float64
	Longitude float64
	Location
}

type MapFilter struct {
	OwnerID           string
	WithArchived      bool
	IsFavorite        *bool
	FileCreatedAfter  *time.Time
	FileCreatedBefore *time.Time
	// AlbumID restricts markers to an album's assets, which need not be the owner's.
	AlbumID string
}

func (s *Store) MapMarkers(ctx context.Context, f MapFilter) ([]MapMarker, error) {
	clauses := []string{"latitude IS NOT NULL", "longitude IS NOT NULL", "deleted_at IS NULL"}
	var args []any
	if f.AlbumID != "" {
		clauses = append(clauses, "id IN (SELECT asset_id FROM album_assets WHERE album_id = ?)", "visibility IN (?, ?)")
		args = append(args, f.AlbumID, VisibilityTimeline, VisibilityArchive)
	} else {
		clauses = append(clauses, "owner_id = ?")
		args = append(args, f.OwnerID)
		if f.WithArchived {
			clauses = append(clauses, "visibility IN (?, ?)")
			args = append(args, VisibilityTimeline, VisibilityArchive)
		} else {
			clauses = append(clauses, "visibility = ?")
			args = append(args, VisibilityTimeline)
		}
	}
	if f.IsFavorite != nil {
		clauses = append(clauses, "is_favorite = ?")
		args = append(args, *f.IsFavorite)
	}
	if f.FileCreatedAfter != nil {
		clauses = append(clauses, "file_created_at >= ?")
		args = append(args, formatTime(*f.FileCreatedAfter))
	}
	if f.FileCreatedBefore != nil {
		clauses = append(clauses, "file_created_at <= ?")
		args = append(args, formatTime(*f.FileCreatedBefore))
	}
	rows, err := s.db.QueryContext(ctx, "SELECT id, latitude, longitude, city, state, country FROM assets WHERE "+
		strings.Join(clauses, " AND ")+" ORDER BY local_date_time DESC", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	markers := []MapMarker{}
	for rows.Next() {
		var m MapMarker
		if err := rows.Scan(&m.ID, &m.Latitude, &m.Longitude, &m.City, &m.State, &m.Country); err != nil {
			return nil, err
		}
		markers = append(markers, m)
	}
	return markers, rows.Err()
}

type AssetStatistics struct {
	Images int
	Videos int
}

func (s *Store) Statistics(ctx context.Context, f TimelineFilter) (AssetStatistics, error) {
	where, args := f.where()
	var stats AssetStatistics
	err := s.db.QueryRowContext(ctx, `SELECT
		COALESCE(SUM(CASE WHEN type = 'IMAGE' THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN type = 'VIDEO' THEN 1 ELSE 0 END), 0)
		FROM assets WHERE `+where, args...).Scan(&stats.Images, &stats.Videos)
	return stats, err
}

func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?, ", n), ", ")
}
