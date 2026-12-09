package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"sync"
	"time"
	"uuid"

	_ "modernc.org/sqlite"
)

var ErrNotFound = errors.New("not found")

// timeFormat sorts lexically in chronological order, which bucket queries rely on.
const timeFormat = "2006-01-02T15:04:05.000Z"

type Store struct {
	db *sql.DB
	// writeMu serialises writes that assign update IDs, so that IDs become visible in increasing order.
	writeMu sync.Mutex
}

func Open(path string) (*Store, error) {
	q := url.Values{}
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "busy_timeout(10000)")
	q.Add("_pragma", "foreign_keys(1)")
	q.Add("_pragma", "synchronous(NORMAL)")
	q.Set("_txlock", "immediate")
	db, err := sql.Open("sqlite", "file:"+path+"?"+q.Encode())
	if err != nil {
		return nil, err
	}
	s := &Store{db: db}
	if err := s.migrate(context.Background()); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("migrating database: %w", err)
	}
	return s, nil
}

func (s *Store) Close() error {
	return s.db.Close()
}

var migrations = []string{
	`CREATE TABLE users (
		id TEXT PRIMARY KEY,
		email TEXT NOT NULL UNIQUE COLLATE NOCASE,
		name TEXT NOT NULL,
		oauth_id TEXT UNIQUE,
		is_admin INTEGER NOT NULL DEFAULT 0,
		created_at TEXT NOT NULL,
		updated_at TEXT NOT NULL,
		update_id TEXT NOT NULL
	);
	CREATE INDEX users_update ON users(update_id);
	CREATE TABLE sessions (
		token_hash BLOB PRIMARY KEY,
		id TEXT NOT NULL UNIQUE,
		user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		device_type TEXT NOT NULL DEFAULT '',
		device_os TEXT NOT NULL DEFAULT '',
		created_at TEXT NOT NULL,
		updated_at TEXT NOT NULL,
		is_pending_sync_reset INTEGER NOT NULL DEFAULT 0
	);
	CREATE TABLE assets (
		id TEXT PRIMARY KEY,
		owner_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		device_asset_id TEXT NOT NULL,
		device_id TEXT NOT NULL,
		type TEXT NOT NULL,
		original_path TEXT NOT NULL,
		original_filename TEXT NOT NULL,
		mime_type TEXT NOT NULL,
		file_size INTEGER NOT NULL,
		checksum BLOB NOT NULL,
		sha256 BLOB NOT NULL,
		file_created_at TEXT NOT NULL,
		file_modified_at TEXT NOT NULL,
		local_date_time TEXT NOT NULL,
		duration INTEGER,
		is_favorite INTEGER NOT NULL DEFAULT 0,
		visibility TEXT NOT NULL DEFAULT 'timeline',
		width INTEGER,
		height INTEGER,
		thumbhash BLOB,
		thumbnail_path TEXT,
		preview_path TEXT,
		make TEXT,
		model TEXT,
		latitude REAL,
		longitude REAL,
		created_at TEXT NOT NULL,
		updated_at TEXT NOT NULL,
		deleted_at TEXT,
		live_photo_video_id TEXT,
		update_id TEXT NOT NULL
	);
	CREATE UNIQUE INDEX assets_owner_checksum ON assets(owner_id, checksum);
	CREATE INDEX assets_owner_local_date ON assets(owner_id, local_date_time);
	CREATE INDEX assets_owner_device ON assets(owner_id, device_id, device_asset_id);
	CREATE INDEX assets_owner_update ON assets(owner_id, update_id);
	CREATE TABLE asset_audit (
		id TEXT PRIMARY KEY,
		asset_id TEXT NOT NULL,
		owner_id TEXT NOT NULL,
		deleted_at TEXT NOT NULL
	);
	CREATE INDEX asset_audit_owner ON asset_audit(owner_id, id);
	CREATE TABLE sync_checkpoints (
		session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
		type TEXT NOT NULL,
		ack TEXT NOT NULL,
		PRIMARY KEY (session_id, type)
	);`,
	`ALTER TABLE assets ADD COLUMN duplicate_id TEXT;
	CREATE INDEX assets_owner_duplicate ON assets(owner_id, duplicate_id) WHERE duplicate_id IS NOT NULL;
	CREATE TABLE asset_analysis (
		asset_id TEXT PRIMARY KEY REFERENCES assets(id) ON DELETE CASCADE,
		clip_model TEXT NOT NULL DEFAULT '',
		face_model TEXT NOT NULL DEFAULT '',
		ocr_model TEXT NOT NULL DEFAULT ''
	);
	CREATE TABLE asset_embeddings (
		asset_id TEXT PRIMARY KEY REFERENCES assets(id) ON DELETE CASCADE,
		model TEXT NOT NULL,
		embedding BLOB NOT NULL
	);
	CREATE TABLE people (
		id TEXT PRIMARY KEY,
		owner_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		name TEXT NOT NULL DEFAULT '',
		birth_date TEXT,
		color TEXT,
		is_hidden INTEGER NOT NULL DEFAULT 0,
		is_favorite INTEGER NOT NULL DEFAULT 0,
		face_id TEXT,
		thumbnail_path TEXT NOT NULL DEFAULT '',
		created_at TEXT NOT NULL,
		updated_at TEXT NOT NULL,
		update_id TEXT NOT NULL
	);
	CREATE INDEX people_owner_update ON people(owner_id, update_id);
	CREATE TABLE person_audit (
		id TEXT PRIMARY KEY,
		person_id TEXT NOT NULL,
		owner_id TEXT NOT NULL,
		deleted_at TEXT NOT NULL
	);
	CREATE INDEX person_audit_owner ON person_audit(owner_id, id);
	CREATE TABLE asset_faces (
		id TEXT PRIMARY KEY,
		asset_id TEXT NOT NULL REFERENCES assets(id) ON DELETE CASCADE,
		owner_id TEXT NOT NULL,
		person_id TEXT REFERENCES people(id),
		image_width INTEGER NOT NULL,
		image_height INTEGER NOT NULL,
		x1 INTEGER NOT NULL,
		y1 INTEGER NOT NULL,
		x2 INTEGER NOT NULL,
		y2 INTEGER NOT NULL,
		score REAL NOT NULL,
		embedding BLOB NOT NULL,
		source_type TEXT NOT NULL DEFAULT 'machine-learning',
		update_id TEXT NOT NULL
	);
	CREATE INDEX asset_faces_asset ON asset_faces(asset_id);
	CREATE INDEX asset_faces_person ON asset_faces(person_id);
	CREATE INDEX asset_faces_owner_update ON asset_faces(owner_id, update_id);
	CREATE TABLE asset_face_audit (
		id TEXT PRIMARY KEY,
		face_id TEXT NOT NULL,
		owner_id TEXT NOT NULL,
		deleted_at TEXT NOT NULL
	);
	CREATE INDEX asset_face_audit_owner ON asset_face_audit(owner_id, id);
	CREATE TABLE asset_ocr (
		id TEXT PRIMARY KEY,
		asset_id TEXT NOT NULL REFERENCES assets(id) ON DELETE CASCADE,
		owner_id TEXT NOT NULL,
		x1 REAL NOT NULL, y1 REAL NOT NULL,
		x2 REAL NOT NULL, y2 REAL NOT NULL,
		x3 REAL NOT NULL, y3 REAL NOT NULL,
		x4 REAL NOT NULL, y4 REAL NOT NULL,
		box_score REAL NOT NULL,
		text_score REAL NOT NULL,
		text TEXT NOT NULL,
		update_id TEXT NOT NULL
	);
	CREATE INDEX asset_ocr_asset ON asset_ocr(asset_id);
	CREATE INDEX asset_ocr_owner_update ON asset_ocr(owner_id, update_id);
	CREATE TABLE asset_ocr_audit (
		id TEXT PRIMARY KEY,
		ocr_id TEXT NOT NULL,
		asset_id TEXT NOT NULL,
		owner_id TEXT NOT NULL,
		deleted_at TEXT NOT NULL
	);
	CREATE INDEX asset_ocr_audit_owner ON asset_ocr_audit(owner_id, id);`,
	`ALTER TABLE asset_analysis ADD COLUMN hash_model TEXT NOT NULL DEFAULT '';
	ALTER TABLE asset_analysis ADD COLUMN phash INTEGER;`,
	`ALTER TABLE assets ADD COLUMN city TEXT;
	ALTER TABLE assets ADD COLUMN state TEXT;
	ALTER TABLE assets ADD COLUMN country TEXT;
	ALTER TABLE assets ADD COLUMN geocoded INTEGER NOT NULL DEFAULT 0;
	CREATE INDEX assets_pending_geocode ON assets(id) WHERE latitude IS NOT NULL AND geocoded = 0;`,
	`CREATE TABLE albums (
		id TEXT PRIMARY KEY,
		owner_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		name TEXT NOT NULL,
		description TEXT NOT NULL DEFAULT '',
		thumbnail_asset_id TEXT,
		is_activity_enabled INTEGER NOT NULL DEFAULT 1,
		asset_order TEXT NOT NULL DEFAULT 'desc',
		created_at TEXT NOT NULL,
		updated_at TEXT NOT NULL,
		create_id TEXT NOT NULL,
		update_id TEXT NOT NULL
	);
	CREATE INDEX albums_owner_update ON albums(owner_id, update_id);
	CREATE INDEX albums_owner_create ON albums(owner_id, create_id);
	CREATE TABLE album_audit (
		id TEXT PRIMARY KEY,
		album_id TEXT NOT NULL,
		owner_id TEXT NOT NULL,
		deleted_at TEXT NOT NULL
	);
	CREATE INDEX album_audit_owner ON album_audit(owner_id, id);
	CREATE TABLE album_assets (
		album_id TEXT NOT NULL REFERENCES albums(id) ON DELETE CASCADE,
		asset_id TEXT NOT NULL REFERENCES assets(id) ON DELETE CASCADE,
		owner_id TEXT NOT NULL,
		created_at TEXT NOT NULL,
		update_id TEXT NOT NULL,
		PRIMARY KEY (album_id, asset_id)
	);
	CREATE INDEX album_assets_asset ON album_assets(asset_id);
	CREATE INDEX album_assets_owner_update ON album_assets(owner_id, update_id);
	CREATE TABLE album_asset_audit (
		id TEXT PRIMARY KEY,
		album_id TEXT NOT NULL,
		asset_id TEXT NOT NULL,
		owner_id TEXT NOT NULL,
		deleted_at TEXT NOT NULL
	);
	CREATE INDEX album_asset_audit_owner ON album_asset_audit(owner_id, id);`,
	`ALTER TABLE assets ADD COLUMN sidecar_path TEXT;`,
	`ALTER TABLE assets ADD COLUMN encoded_video_path TEXT;
	ALTER TABLE assets ADD COLUMN transcode_key TEXT;`,
	`CREATE TABLE shared_links (
		id TEXT PRIMARY KEY,
		user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		key TEXT NOT NULL UNIQUE,
		slug TEXT UNIQUE,
		type TEXT NOT NULL,
		album_id TEXT REFERENCES albums(id) ON DELETE CASCADE,
		description TEXT,
		password TEXT,
		expires_at TEXT,
		allow_download INTEGER NOT NULL,
		show_metadata INTEGER NOT NULL,
		created_at TEXT NOT NULL
	);
	CREATE INDEX shared_links_user ON shared_links(user_id);
	CREATE INDEX shared_links_album ON shared_links(album_id);
	CREATE TABLE shared_link_assets (
		link_id TEXT NOT NULL REFERENCES shared_links(id) ON DELETE CASCADE,
		asset_id TEXT NOT NULL REFERENCES assets(id) ON DELETE CASCADE,
		PRIMARY KEY (link_id, asset_id)
	);
	CREATE INDEX shared_link_assets_asset ON shared_link_assets(asset_id);`,
}

func (s *Store) migrate(ctx context.Context) error {
	var version int
	if err := s.db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	for i := version; i < len(migrations); i++ {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, migrations[i]); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("migration %d: %w", i+1, err)
		}
		if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", i+1)); err != nil {
			_ = tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

// Writes that assign update IDs must use write.
func (s *Store) write(ctx context.Context, fn func(tx *sql.Tx) error) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

// newUpdateID callers must be inside write.
func newUpdateID() string {
	return uuid.NewV7().String()
}

func formatTime(t time.Time) string {
	return t.UTC().Format(timeFormat)
}

func parseTime(s string) time.Time {
	t, _ := time.Parse(timeFormat, s)
	return t
}

func parseNullTime(s sql.NullString) *time.Time {
	if !s.Valid {
		return nil
	}
	t := parseTime(s.String)
	return &t
}

type rowScanner interface{ Scan(...any) error }

// eachRow takes the result of QueryContext directly and closes rows.
func eachRow[T any](rows *sql.Rows, err error, scan func(rowScanner) (T, error), fn func(T) error) error {
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return err
		}
		if err := fn(v); err != nil {
			return err
		}
	}
	return rows.Err()
}

// scanAll returns nil when there are no rows.
func scanAll[T any](rows *sql.Rows, err error, scan func(rowScanner) (T, error)) ([]T, error) {
	var out []T
	err = eachRow(rows, err, scan, func(v T) error {
		out = append(out, v)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func scanString(row rowScanner) (string, error) {
	var s string
	err := row.Scan(&s)
	return s, err
}

func scanStrings(rows *sql.Rows, err error) ([]string, error) {
	return scanAll(rows, err, scanString)
}

// scanStringMap reads two string columns as key and value.
func scanStringMap(rows *sql.Rows, err error) (map[string]string, error) {
	m := map[string]string{}
	type kv struct{ k, v string }
	err = eachRow(rows, err, func(row rowScanner) (kv, error) {
		var p kv
		err := row.Scan(&p.k, &p.v)
		return p, err
	}, func(p kv) error {
		m[p.k] = p.v
		return nil
	})
	if err != nil {
		return nil, err
	}
	return m, nil
}

type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

func queryAll[T any](ctx context.Context, q querier, scan func(rowScanner) (T, error), query string, args ...any) ([]T, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	return scanAll(rows, err, scan)
}

func queryEach[T any](ctx context.Context, q querier, scan func(rowScanner) (T, error), fn func(T) error, query string, args ...any) error {
	rows, err := q.QueryContext(ctx, query, args...)
	return eachRow(rows, err, scan, fn)
}
