package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

const (
	SharedLinkAlbum      = "ALBUM"
	SharedLinkIndividual = "INDIVIDUAL"
)

var ErrSlugTaken = errors.New("slug already in use")

type SharedLink struct {
	ID     string
	UserID string
	// Key is the secret in the link's URL.
	Key           string
	Slug          *string
	Type          string
	AlbumID       *string
	Description   *string
	Password      *string
	ExpiresAt     *time.Time
	AllowDownload bool
	ShowMetadata  bool
	CreatedAt     time.Time
}

func (l *SharedLink) Expired(now time.Time) bool {
	return l.ExpiresAt != nil && !now.Before(*l.ExpiresAt)
}

const sharedLinkColumns = `id, user_id, key, slug, type, album_id, description, password, expires_at, allow_download,
	show_metadata, created_at`

func scanSharedLink(row interface{ Scan(...any) error }) (*SharedLink, error) {
	var l SharedLink
	var expires sql.NullString
	var created string
	if err := row.Scan(&l.ID, &l.UserID, &l.Key, &l.Slug, &l.Type, &l.AlbumID, &l.Description, &l.Password, &expires,
		&l.AllowDownload, &l.ShowMetadata, &created); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	l.ExpiresAt = parseNullTime(expires)
	l.CreatedAt = parseTime(created)
	return &l, nil
}

func nullTime(t *time.Time) any {
	if t == nil {
		return nil
	}
	return formatTime(*t)
}

func slugError(err error) error {
	if err != nil && strings.Contains(err.Error(), "shared_links.slug") {
		return ErrSlugTaken
	}
	return err
}

// CreateSharedLink returns ErrNotFound if the album, or any of the assets, is not the user's or is trashed.
// Asset IDs must be unique.
func (s *Store) CreateSharedLink(ctx context.Context, l *SharedLink, assetIDs []string) error {
	l.CreatedAt = time.Now().UTC().Truncate(time.Millisecond)
	return s.write(ctx, func(tx *sql.Tx) error {
		if l.AlbumID != nil {
			var ok bool
			if err := tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM albums WHERE id = ? AND owner_id = ?)",
				*l.AlbumID, l.UserID).Scan(&ok); err != nil {
				return err
			}
			if !ok {
				return ErrNotFound
			}
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO shared_links ("+sharedLinkColumns+") VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
			l.ID, l.UserID, l.Key, l.Slug, l.Type, l.AlbumID, l.Description, l.Password, nullTime(l.ExpiresAt),
			l.AllowDownload, l.ShowMetadata, formatTime(l.CreatedAt)); err != nil {
			return slugError(err)
		}
		for _, id := range assetIDs {
			res, err := tx.ExecContext(ctx, `INSERT INTO shared_link_assets (link_id, asset_id) SELECT ?, id FROM assets
				WHERE id = ? AND owner_id = ? AND deleted_at IS NULL ON CONFLICT DO NOTHING`, l.ID, id, l.UserID)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n == 0 {
				return ErrNotFound
			}
		}
		return nil
	})
}

// SharedLinks are newest first. An empty albumID matches every link.
func (s *Store) SharedLinks(ctx context.Context, userID, albumID string) ([]*SharedLink, error) {
	q := "SELECT " + sharedLinkColumns + " FROM shared_links WHERE user_id = ?"
	args := []any{userID}
	if albumID != "" {
		q += " AND album_id = ?"
		args = append(args, albumID)
	}
	rows, err := s.db.QueryContext(ctx, q+" ORDER BY created_at DESC", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	links := []*SharedLink{}
	for rows.Next() {
		l, err := scanSharedLink(rows)
		if err != nil {
			return nil, err
		}
		links = append(links, l)
	}
	return links, rows.Err()
}

func (s *Store) SharedLinkByID(ctx context.Context, userID, id string) (*SharedLink, error) {
	return scanSharedLink(s.db.QueryRowContext(ctx, "SELECT "+sharedLinkColumns+" FROM shared_links WHERE user_id = ? AND id = ?",
		userID, id))
}

func (s *Store) SharedLinkByKey(ctx context.Context, key string) (*SharedLink, error) {
	return scanSharedLink(s.db.QueryRowContext(ctx, "SELECT "+sharedLinkColumns+" FROM shared_links WHERE key = ?", key))
}

func (s *Store) SharedLinkBySlug(ctx context.Context, slug string) (*SharedLink, error) {
	return scanSharedLink(s.db.QueryRowContext(ctx, "SELECT "+sharedLinkColumns+" FROM shared_links WHERE slug = ?", slug))
}

// UpdateSharedLink saves the link's slug, description, password, expiry and permissions.
func (s *Store) UpdateSharedLink(ctx context.Context, l *SharedLink) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE shared_links SET slug = ?, description = ?, password = ?, expires_at = ?,
			allow_download = ?, show_metadata = ? WHERE user_id = ? AND id = ?`,
			l.Slug, l.Description, l.Password, nullTime(l.ExpiresAt), l.AllowDownload, l.ShowMetadata, l.UserID, l.ID)
		if err != nil {
			return slugError(err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrNotFound
		}
		return nil
	})
}

func (s *Store) DeleteSharedLink(ctx context.Context, userID, id string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, "DELETE FROM shared_links WHERE user_id = ? AND id = ?", userID, id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrNotFound
		}
		return nil
	})
}

// AddSharedLinkAssets returns an error reason for each asset that was not added.
func (s *Store) AddSharedLinkAssets(ctx context.Context, userID, linkID string, assetIDs []string) (map[string]string, error) {
	failures := map[string]string{}
	err := s.write(ctx, func(tx *sql.Tx) error {
		for _, id := range assetIDs {
			res, err := tx.ExecContext(ctx, `INSERT INTO shared_link_assets (link_id, asset_id) SELECT ?, id FROM assets
				WHERE id = ? AND owner_id = ? AND deleted_at IS NULL ON CONFLICT DO NOTHING`, linkID, id, userID)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n > 0 {
				continue
			}
			var present bool
			if err := tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM shared_link_assets WHERE link_id = ? AND asset_id = ?)",
				linkID, id).Scan(&present); err != nil {
				return err
			}
			if present {
				failures[id] = BulkErrorDuplicate
			} else {
				failures[id] = BulkErrorNoPermission
			}
		}
		return nil
	})
	return failures, err
}

// RemoveSharedLinkAssets returns an error reason for each asset that was not removed.
func (s *Store) RemoveSharedLinkAssets(ctx context.Context, linkID string, assetIDs []string) (map[string]string, error) {
	failures := map[string]string{}
	err := s.write(ctx, func(tx *sql.Tx) error {
		for _, id := range assetIDs {
			res, err := tx.ExecContext(ctx, "DELETE FROM shared_link_assets WHERE link_id = ? AND asset_id = ?", linkID, id)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n == 0 {
				failures[id] = BulkErrorNotFound
			}
		}
		return nil
	})
	return failures, err
}

// sharedAssetsWhere selects the link's assets that are visible: untrashed, owned by the link's creator, and
// not hidden or locked.
func sharedAssetsWhere(l *SharedLink) (string, []any) {
	where := "owner_id = ? AND deleted_at IS NULL AND visibility IN (?, ?) AND id IN "
	args := []any{l.UserID, VisibilityTimeline, VisibilityArchive}
	if l.Type == SharedLinkAlbum && l.AlbumID != nil {
		return where + "(SELECT asset_id FROM album_assets WHERE album_id = ?)", append(args, *l.AlbumID)
	}
	return where + "(SELECT asset_id FROM shared_link_assets WHERE link_id = ?)", append(args, l.ID)
}

// SharedLinkAssets returns the assets the link shows, by capture time.
func (s *Store) SharedLinkAssets(ctx context.Context, l *SharedLink, descending bool) ([]*Asset, error) {
	where, args := sharedAssetsWhere(l)
	order := "ASC"
	if descending {
		order = "DESC"
	}
	assets, err := scanAssets(s.db.QueryContext(ctx, "SELECT "+assetColumns+" FROM assets WHERE "+where+
		" ORDER BY local_date_time "+order+", id", args...))
	if assets == nil {
		assets = []*Asset{}
	}
	return assets, err
}

// SharedLinkAsset returns ErrNotFound unless the link shows the asset.
func (s *Store) SharedLinkAsset(ctx context.Context, l *SharedLink, assetID string) (*Asset, error) {
	where, args := sharedAssetsWhere(l)
	return scanAsset(s.db.QueryRowContext(ctx, "SELECT "+assetColumns+" FROM assets WHERE id = ? AND "+where,
		append([]any{assetID}, args...)...))
}
