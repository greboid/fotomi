package store

import (
	"context"
	"slices"
	"time"
)

// SyncNow returns an update ID that is greater than that of every committed change and less than that of every
// future one, bounding a sync stream.
func (s *Store) SyncNow() string {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return newUpdateID()
}

// SyncRange selects changes with after < update ID < before. An empty After selects from the beginning.
type SyncRange struct {
	After  string
	Before string
}

func (s *Store) SyncAssets(ctx context.Context, ownerID string, r SyncRange, fn func(*Asset) error) error {
	rows, err := s.db.QueryContext(ctx, "SELECT "+assetColumns+
		" FROM assets WHERE owner_id = ? AND update_id > ? AND update_id < ? ORDER BY update_id",
		ownerID, r.After, r.Before)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		a, err := scanAsset(rows)
		if err != nil {
			return err
		}
		if err := fn(a); err != nil {
			return err
		}
	}
	return rows.Err()
}

type AssetDeletion struct {
	ID      string
	AssetID string
}

func (s *Store) SyncAssetDeletions(ctx context.Context, ownerID string, r SyncRange, fn func(AssetDeletion) error) error {
	rows, err := s.db.QueryContext(ctx,
		"SELECT id, asset_id FROM asset_audit WHERE owner_id = ? AND id > ? AND id < ? ORDER BY id",
		ownerID, r.After, r.Before)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var d AssetDeletion
		if err := rows.Scan(&d.ID, &d.AssetID); err != nil {
			return err
		}
		if err := fn(d); err != nil {
			return err
		}
	}
	return rows.Err()
}

// If userID is set only that user is considered.
func (s *Store) SyncUsers(ctx context.Context, userID string, r SyncRange, fn func(*User) error) error {
	rows, err := s.db.QueryContext(ctx, "SELECT "+userColumns+
		" FROM users WHERE (? = '' OR id = ?) AND update_id > ? AND update_id < ? ORDER BY update_id",
		userID, userID, r.After, r.Before)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return err
		}
		if err := fn(u); err != nil {
			return err
		}
	}
	return rows.Err()
}

func (s *Store) SyncCheckpoints(ctx context.Context, sessionID string) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT type, ack FROM sync_checkpoints WHERE session_id = ?", sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	checkpoints := map[string]string{}
	for rows.Next() {
		var typ, ack string
		if err := rows.Scan(&typ, &ack); err != nil {
			return nil, err
		}
		checkpoints[typ] = ack
	}
	return checkpoints, rows.Err()
}

func (s *Store) SetSyncCheckpoints(ctx context.Context, sessionID string, acks map[string]string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for typ, ack := range acks {
		if _, err := tx.ExecContext(ctx, `INSERT INTO sync_checkpoints (session_id, type, ack) VALUES (?, ?, ?)
			ON CONFLICT (session_id, type) DO UPDATE SET ack = excluded.ack`, sessionID, typ, ack); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// A nil types deletes all checkpoints.
func (s *Store) DeleteSyncCheckpoints(ctx context.Context, sessionID string, types []string) error {
	if types == nil {
		_, err := s.db.ExecContext(ctx, "DELETE FROM sync_checkpoints WHERE session_id = ?", sessionID)
		return err
	}
	for chunk := range slices.Chunk(types, 500) {
		args := []any{sessionID}
		for _, t := range chunk {
			args = append(args, t)
		}
		if _, err := s.db.ExecContext(ctx, "DELETE FROM sync_checkpoints WHERE session_id = ? AND type IN ("+
			placeholders(len(chunk))+")", args...); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) ResetSyncProgress(ctx context.Context, sessionID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, "DELETE FROM sync_checkpoints WHERE session_id = ?", sessionID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE sessions SET is_pending_sync_reset = 0, updated_at = ? WHERE id = ?",
		formatTime(time.Now()), sessionID); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) SyncPeople(ctx context.Context, ownerID string, r SyncRange, fn func(*Person) error) error {
	rows, err := s.db.QueryContext(ctx, "SELECT "+personColumns+personFrom+
		" WHERE p.owner_id = ? AND p.update_id > ? AND p.update_id < ? ORDER BY p.update_id", ownerID, r.After, r.Before)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		p, err := scanPerson(rows)
		if err != nil {
			return err
		}
		if err := fn(p); err != nil {
			return err
		}
	}
	return rows.Err()
}

// Deletion is an audited removal: ID orders it for sync and EntityID is the removed row.
type Deletion struct {
	ID       string
	EntityID string
	AssetID  string
	At       time.Time
}

func (s *Store) syncDeletions(ctx context.Context, query string, args []any, fn func(Deletion) error) error {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var d Deletion
		var at string
		if err := rows.Scan(&d.ID, &d.EntityID, &d.AssetID, &at); err != nil {
			return err
		}
		d.At = parseTime(at)
		if err := fn(d); err != nil {
			return err
		}
	}
	return rows.Err()
}

func (s *Store) SyncPersonDeletions(ctx context.Context, ownerID string, r SyncRange, fn func(Deletion) error) error {
	return s.syncDeletions(ctx, "SELECT id, person_id, '', deleted_at FROM person_audit WHERE owner_id = ? AND id > ? AND id < ? ORDER BY id",
		[]any{ownerID, r.After, r.Before}, fn)
}

func (s *Store) SyncFaces(ctx context.Context, ownerID string, r SyncRange, fn func(*AssetFace) error) error {
	rows, err := s.db.QueryContext(ctx, "SELECT "+faceColumns+
		" FROM asset_faces WHERE owner_id = ? AND update_id > ? AND update_id < ? ORDER BY update_id", ownerID, r.After, r.Before)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		f, err := scanFace(rows)
		if err != nil {
			return err
		}
		if err := fn(f); err != nil {
			return err
		}
	}
	return rows.Err()
}

func (s *Store) SyncFaceDeletions(ctx context.Context, ownerID string, r SyncRange, fn func(Deletion) error) error {
	return s.syncDeletions(ctx, "SELECT id, face_id, '', deleted_at FROM asset_face_audit WHERE owner_id = ? AND id > ? AND id < ? ORDER BY id",
		[]any{ownerID, r.After, r.Before}, fn)
}

func (s *Store) SyncOCR(ctx context.Context, ownerID string, r SyncRange, fn func(*OCRText) error) error {
	texts, err := scanOCR(s.db.QueryContext(ctx, "SELECT "+ocrColumns+
		" FROM asset_ocr WHERE owner_id = ? AND update_id > ? AND update_id < ? ORDER BY update_id", ownerID, r.After, r.Before))
	if err != nil {
		return err
	}
	for _, t := range texts {
		if err := fn(t); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) SyncOCRDeletions(ctx context.Context, ownerID string, r SyncRange, fn func(Deletion) error) error {
	return s.syncDeletions(ctx, "SELECT id, ocr_id, asset_id, deleted_at FROM asset_ocr_audit WHERE owner_id = ? AND id > ? AND id < ? ORDER BY id",
		[]any{ownerID, r.After, r.Before}, fn)
}
