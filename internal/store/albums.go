package store

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"time"
	"uuid"
)

const (
	AlbumOrderAsc  = "asc"
	AlbumOrderDesc = "desc"
)

type Album struct {
	ID                string
	OwnerID           string
	Name              string
	Description       string
	ThumbnailAssetID  *string
	IsActivityEnabled bool
	Order             string
	CreatedAt         time.Time
	UpdatedAt         time.Time
	// CreateID is the update ID the album was created with, used to sync its owner.
	CreateID string
	UpdateID string

	// Untrashed assets only.
	AssetCount int
	StartDate  *time.Time
	EndDate    *time.Time
	// LastModifiedAssetTimestamp is the latest updated_at of the album's assets.
	LastModifiedAssetTimestamp *time.Time
	HasSharedLink              bool
}

const albumSelect = `SELECT al.id, al.owner_id, al.name, al.description, al.thumbnail_asset_id, al.is_activity_enabled,
	al.asset_order, al.created_at, al.updated_at, al.create_id, al.update_id,
	COALESCE(m.n, 0), m.start_date, m.end_date, m.modified,
	EXISTS (SELECT 1 FROM shared_links sl WHERE sl.album_id = al.id)
	FROM albums al LEFT JOIN (
		SELECT aa.album_id, COUNT(*) AS n, MIN(a.local_date_time) AS start_date, MAX(a.local_date_time) AS end_date,
			MAX(a.updated_at) AS modified
		FROM album_assets aa JOIN assets a ON a.id = aa.asset_id
		WHERE a.deleted_at IS NULL AND aa.owner_id = ?
		GROUP BY aa.album_id
	) m ON m.album_id = al.id`

func scanAlbum(row interface{ Scan(...any) error }) (*Album, error) {
	var al Album
	var created, updated string
	var start, end, modified sql.NullString
	if err := row.Scan(&al.ID, &al.OwnerID, &al.Name, &al.Description, &al.ThumbnailAssetID, &al.IsActivityEnabled,
		&al.Order, &created, &updated, &al.CreateID, &al.UpdateID, &al.AssetCount, &start, &end, &modified, &al.HasSharedLink); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	al.CreatedAt = parseTime(created)
	al.UpdatedAt = parseTime(updated)
	al.StartDate = parseNullTime(start)
	al.EndDate = parseNullTime(end)
	al.LastModifiedAssetTimestamp = parseNullTime(modified)
	return &al, nil
}

func scanAlbums(rows *sql.Rows, err error) ([]*Album, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	albums := []*Album{}
	for rows.Next() {
		al, err := scanAlbum(rows)
		if err != nil {
			return nil, err
		}
		albums = append(albums, al)
	}
	return albums, rows.Err()
}

// AlbumByID returns ErrNotFound unless the album belongs to ownerID.
func (s *Store) AlbumByID(ctx context.Context, ownerID, id string) (*Album, error) {
	return scanAlbum(s.db.QueryRowContext(ctx, albumSelect+" WHERE al.owner_id = ? AND al.id = ?", ownerID, ownerID, id))
}

type AlbumFilter struct {
	OwnerID string
	// AssetID limits the albums to those containing the asset.
	AssetID string
	Name    string
}

// Albums are newest first.
func (s *Store) Albums(ctx context.Context, f AlbumFilter) ([]*Album, error) {
	q := albumSelect + " WHERE al.owner_id = ?"
	args := []any{f.OwnerID, f.OwnerID}
	if f.AssetID != "" {
		q += " AND al.id IN (SELECT album_id FROM album_assets WHERE asset_id = ?)"
		args = append(args, f.AssetID)
	}
	if f.Name != "" {
		q += " AND al.name LIKE ? ESCAPE '\\'"
		args = append(args, "%"+escapeLike(f.Name)+"%")
	}
	return scanAlbums(s.db.QueryContext(ctx, q+" ORDER BY al.created_at DESC", args...))
}

func (s *Store) CountAlbums(ctx context.Context, ownerID string) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM albums WHERE owner_id = ?", ownerID).Scan(&n)
	return n, err
}

// CreateAlbum ignores asset IDs the owner does not have. The first added asset becomes the thumbnail.
func (s *Store) CreateAlbum(ctx context.Context, ownerID, name, description string, assetIDs []string) (string, error) {
	id := uuid.NewV4().String()
	now := formatTime(time.Now())
	err := s.write(ctx, func(tx *sql.Tx) error {
		createID := newUpdateID()
		if _, err := tx.ExecContext(ctx, `INSERT INTO albums (id, owner_id, name, description, created_at, updated_at,
			create_id, update_id) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, id, ownerID, name, description, now, now, createID, createID); err != nil {
			return err
		}
		added, err := addAlbumAssets(ctx, tx, ownerID, id, assetIDs, now)
		if err != nil {
			return err
		}
		if len(added) > 0 {
			_, err = tx.ExecContext(ctx, "UPDATE albums SET thumbnail_asset_id = ?, update_id = ? WHERE id = ?", added[0], newUpdateID(), id)
		}
		return err
	})
	return id, err
}

type AlbumUpdate struct {
	Name              *string
	Description       *string
	ThumbnailAssetID  *string
	IsActivityEnabled *bool
	Order             *string
}

func (s *Store) UpdateAlbum(ctx context.Context, ownerID, id string, u AlbumUpdate) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE albums SET name = COALESCE(?, name), description = COALESCE(?, description),
			thumbnail_asset_id = COALESCE(?, thumbnail_asset_id), is_activity_enabled = COALESCE(?, is_activity_enabled),
			asset_order = COALESCE(?, asset_order), updated_at = ?, update_id = ? WHERE owner_id = ? AND id = ?`,
			u.Name, u.Description, u.ThumbnailAssetID, u.IsActivityEnabled, u.Order, formatTime(time.Now()), newUpdateID(),
			ownerID, id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrNotFound
		}
		return nil
	})
}

// DeleteAlbum records the deletion for sync clients. Removing its assets is implied and not separately recorded.
func (s *Store) DeleteAlbum(ctx context.Context, ownerID, id string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, "DELETE FROM albums WHERE owner_id = ? AND id = ?", ownerID, id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrNotFound
		}
		_, err = tx.ExecContext(ctx, "INSERT INTO album_audit (id, album_id, owner_id, deleted_at) VALUES (?, ?, ?, ?)",
			newUpdateID(), id, ownerID, formatTime(time.Now()))
		return err
	})
}

func (s *Store) AlbumAssetIDs(ctx context.Context, albumID string, assetIDs []string) ([]string, error) {
	var found []string
	for chunk := range slices.Chunk(assetIDs, 500) {
		args := []any{albumID}
		for _, id := range chunk {
			args = append(args, id)
		}
		ids, err := scanStrings(s.db.QueryContext(ctx, "SELECT asset_id FROM album_assets WHERE album_id = ? AND asset_id IN ("+
			placeholders(len(chunk))+")", args...))
		if err != nil {
			return nil, err
		}
		found = append(found, ids...)
	}
	return found, nil
}

// Bulk results use Immich's error reasons.
const (
	BulkErrorDuplicate    = "duplicate"
	BulkErrorNoPermission = "no_permission"
	BulkErrorNotFound     = "not_found"
)

// AddAlbumAssets returns an error reason for each asset that was not added.
func (s *Store) AddAlbumAssets(ctx context.Context, ownerID, albumID string, assetIDs []string) (map[string]string, error) {
	failures := map[string]string{}
	err := s.write(ctx, func(tx *sql.Tx) error {
		var thumbnail *string
		if err := tx.QueryRowContext(ctx, "SELECT thumbnail_asset_id FROM albums WHERE owner_id = ? AND id = ?", ownerID, albumID).
			Scan(&thumbnail); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		now := formatTime(time.Now())
		added, err := addAlbumAssets(ctx, tx, ownerID, albumID, assetIDs, now)
		if err != nil {
			return err
		}
		for _, id := range assetIDs {
			if slices.Contains(added, id) {
				continue
			}
			var inAlbum, owned bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM album_assets WHERE album_id = ? AND asset_id = ?),
				EXISTS (SELECT 1 FROM assets WHERE id = ? AND owner_id = ?)`, albumID, id, id, ownerID).Scan(&inAlbum, &owned); err != nil {
				return err
			}
			switch {
			case !owned:
				failures[id] = BulkErrorNoPermission
			case inAlbum:
				failures[id] = BulkErrorDuplicate
			}
		}
		if len(added) == 0 {
			return nil
		}
		if thumbnail == nil {
			thumbnail = &added[0]
		}
		_, err = tx.ExecContext(ctx, "UPDATE albums SET thumbnail_asset_id = ?, updated_at = ?, update_id = ? WHERE id = ?",
			thumbnail, now, newUpdateID(), albumID)
		return err
	})
	return failures, err
}

// addAlbumAssets returns the IDs it added, in order, skipping assets that are not the owner's or already present.
func addAlbumAssets(ctx context.Context, tx *sql.Tx, ownerID, albumID string, assetIDs []string, now string) ([]string, error) {
	var added []string
	for _, id := range assetIDs {
		res, err := tx.ExecContext(ctx, `INSERT INTO album_assets (album_id, asset_id, owner_id, created_at, update_id)
			SELECT ?, id, owner_id, ?, ? FROM assets WHERE id = ? AND owner_id = ? ON CONFLICT DO NOTHING`,
			albumID, now, newUpdateID(), id, ownerID)
		if err != nil {
			return nil, err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			added = append(added, id)
		}
	}
	return added, nil
}

// RemoveAlbumAssets returns an error reason for each asset that was not in the album.
func (s *Store) RemoveAlbumAssets(ctx context.Context, ownerID, albumID string, assetIDs []string) (map[string]string, error) {
	failures := map[string]string{}
	err := s.write(ctx, func(tx *sql.Tx) error {
		var exists bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM albums WHERE owner_id = ? AND id = ?)", ownerID, albumID).
			Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return ErrNotFound
		}
		now := formatTime(time.Now())
		removed := 0
		for _, id := range assetIDs {
			ok, err := removeAlbumAsset(ctx, tx, albumID, id, ownerID, now)
			if err != nil {
				return err
			}
			if !ok {
				failures[id] = BulkErrorNotFound
				continue
			}
			removed++
		}
		if removed == 0 {
			return nil
		}
		if _, err := tx.ExecContext(ctx, "UPDATE albums SET updated_at = ?, update_id = ? WHERE id = ?", now, newUpdateID(), albumID); err != nil {
			return err
		}
		return refreshAlbumThumbnails(ctx, tx, []string{albumID})
	})
	return failures, err
}

func removeAlbumAsset(ctx context.Context, tx *sql.Tx, albumID, assetID, ownerID, now string) (bool, error) {
	res, err := tx.ExecContext(ctx, "DELETE FROM album_assets WHERE album_id = ? AND asset_id = ?", albumID, assetID)
	if err != nil {
		return false, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return false, nil
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO album_asset_audit (id, album_id, asset_id, owner_id, deleted_at) VALUES (?, ?, ?, ?, ?)",
		newUpdateID(), albumID, assetID, ownerID, now)
	return err == nil, err
}

// removeAssetsFromAlbums callers must be inside write.
func removeAssetsFromAlbums(ctx context.Context, tx *sql.Tx, ownerID string, assetIDs []string) error {
	now := formatTime(time.Now())
	var albums []string
	for _, assetID := range assetIDs {
		ids, err := scanStrings(tx.QueryContext(ctx, "SELECT album_id FROM album_assets WHERE asset_id = ?", assetID))
		if err != nil {
			return err
		}
		for _, albumID := range ids {
			if _, err := removeAlbumAsset(ctx, tx, albumID, assetID, ownerID, now); err != nil {
				return err
			}
			if !slices.Contains(albums, albumID) {
				albums = append(albums, albumID)
			}
		}
	}
	return refreshAlbumThumbnails(ctx, tx, albums)
}

// refreshAlbumThumbnails replaces thumbnails that are no longer in their album with the album's newest asset.
func refreshAlbumThumbnails(ctx context.Context, tx *sql.Tx, albumIDs []string) error {
	for _, id := range albumIDs {
		var current, replacement sql.NullString
		err := tx.QueryRowContext(ctx, `SELECT al.thumbnail_asset_id, (SELECT aa.asset_id FROM album_assets aa
			JOIN assets a ON a.id = aa.asset_id WHERE aa.album_id = al.id ORDER BY a.deleted_at IS NOT NULL, a.local_date_time DESC LIMIT 1)
			FROM albums al WHERE al.id = ?`, id).Scan(&current, &replacement)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		if current.Valid {
			var present bool
			if err := tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM album_assets WHERE album_id = ? AND asset_id = ?)",
				id, current.String).Scan(&present); err != nil {
				return err
			}
			if present {
				continue
			}
		} else if !replacement.Valid {
			continue
		}
		if _, err := tx.ExecContext(ctx, "UPDATE albums SET thumbnail_asset_id = ?, updated_at = ?, update_id = ? WHERE id = ?",
			replacement, formatTime(time.Now()), newUpdateID(), id); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) SyncAlbums(ctx context.Context, ownerID string, r SyncRange, fn func(*Album) error) error {
	albums, err := scanAlbums(s.db.QueryContext(ctx, albumSelect+
		" WHERE al.owner_id = ? AND al.update_id > ? AND al.update_id < ? ORDER BY al.update_id", ownerID, ownerID, r.After, r.Before))
	if err != nil {
		return err
	}
	for _, al := range albums {
		if err := fn(al); err != nil {
			return err
		}
	}
	return nil
}

// SyncAlbumOwners selects albums by their creation ID, as the owner never changes.
func (s *Store) SyncAlbumOwners(ctx context.Context, ownerID string, r SyncRange, fn func(albumID, createID string) error) error {
	rows, err := s.db.QueryContext(ctx, "SELECT id, create_id FROM albums WHERE owner_id = ? AND create_id > ? AND create_id < ? ORDER BY create_id",
		ownerID, r.After, r.Before)
	if err != nil {
		return err
	}
	defer rows.Close()
	type owner struct{ album, create string }
	var owners []owner
	for rows.Next() {
		var o owner
		if err := rows.Scan(&o.album, &o.create); err != nil {
			return err
		}
		owners = append(owners, o)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, o := range owners {
		if err := fn(o.album, o.create); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) SyncAlbumDeletions(ctx context.Context, ownerID string, r SyncRange, fn func(Deletion) error) error {
	return s.syncDeletions(ctx, "SELECT id, album_id, '', deleted_at FROM album_audit WHERE owner_id = ? AND id > ? AND id < ? ORDER BY id",
		[]any{ownerID, r.After, r.Before}, fn)
}

type AlbumAsset struct {
	AlbumID  string
	AssetID  string
	UpdateID string
}

func (s *Store) SyncAlbumAssets(ctx context.Context, ownerID string, r SyncRange, fn func(AlbumAsset) error) error {
	rows, err := s.db.QueryContext(ctx, "SELECT album_id, asset_id, update_id FROM album_assets WHERE owner_id = ? AND update_id > ? AND update_id < ? ORDER BY update_id",
		ownerID, r.After, r.Before)
	if err != nil {
		return err
	}
	defer rows.Close()
	var items []AlbumAsset
	for rows.Next() {
		var aa AlbumAsset
		if err := rows.Scan(&aa.AlbumID, &aa.AssetID, &aa.UpdateID); err != nil {
			return err
		}
		items = append(items, aa)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, aa := range items {
		if err := fn(aa); err != nil {
			return err
		}
	}
	return nil
}

// SyncAlbumAssetDeletions sets Deletion.AssetID and puts the album ID in EntityID.
func (s *Store) SyncAlbumAssetDeletions(ctx context.Context, ownerID string, r SyncRange, fn func(Deletion) error) error {
	return s.syncDeletions(ctx, "SELECT id, album_id, asset_id, deleted_at FROM album_asset_audit WHERE owner_id = ? AND id > ? AND id < ? ORDER BY id",
		[]any{ownerID, r.After, r.Before}, fn)
}
