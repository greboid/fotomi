package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"time"
	"uuid"
)

type User struct {
	ID    string
	Email string
	Name  string
	// OAuthID identifies the user at the OIDC provider, as "<issuer>|<subject>".
	OAuthID   string
	IsAdmin   bool
	CreatedAt time.Time
	UpdatedAt time.Time
	UpdateID  string
}

type Session struct {
	ID         string
	UserID     string
	DeviceType string
	DeviceOS   string
	CreatedAt  time.Time
	UpdatedAt  time.Time
	// IsPendingSyncReset makes the next sync stream tell the client to discard its synced data.
	IsPendingSyncReset bool
}

const userColumns = "id, email, name, COALESCE(oauth_id, ''), is_admin, created_at, updated_at, update_id"

func scanUser(row interface{ Scan(...any) error }) (*User, error) {
	var u User
	var created, updated string
	if err := row.Scan(&u.ID, &u.Email, &u.Name, &u.OAuthID, &u.IsAdmin, &created, &updated, &u.UpdateID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	u.CreatedAt = parseTime(created)
	u.UpdatedAt = parseTime(updated)
	return &u, nil
}

func (s *Store) CountUsers(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM users").Scan(&n)
	return n, err
}

func (s *Store) CreateUser(ctx context.Context, email, name, oauthID string, isAdmin bool) (*User, error) {
	now := time.Now().UTC().Truncate(time.Millisecond)
	u := &User{
		ID:        uuid.NewV4().String(),
		Email:     email,
		Name:      name,
		OAuthID:   oauthID,
		IsAdmin:   isAdmin,
		CreatedAt: now,
		UpdatedAt: now,
	}
	err := s.write(ctx, func(tx *sql.Tx) error {
		u.UpdateID = newUpdateID()
		_, err := tx.ExecContext(ctx, `INSERT INTO users (id, email, name, oauth_id, is_admin, created_at, updated_at,
			update_id) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			u.ID, u.Email, u.Name, sql.NullString{String: oauthID, Valid: oauthID != ""}, u.IsAdmin, formatTime(now),
			formatTime(now), u.UpdateID,
		)
		return err
	})
	if err != nil {
		return nil, err
	}
	return u, nil
}

func (s *Store) UserByOAuthID(ctx context.Context, oauthID string) (*User, error) {
	return scanUser(s.db.QueryRowContext(ctx, "SELECT "+userColumns+" FROM users WHERE oauth_id = ?", oauthID))
}

func (s *Store) LinkOAuthID(ctx context.Context, userID, oauthID string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE users SET oauth_id = ?, updated_at = ?, update_id = ? WHERE id = ?",
			oauthID, formatTime(time.Now()), newUpdateID(), userID)
		return err
	})
}

func (s *Store) UserByEmail(ctx context.Context, email string) (*User, error) {
	return scanUser(s.db.QueryRowContext(ctx, "SELECT "+userColumns+" FROM users WHERE email = ?", email))
}

func (s *Store) UserByID(ctx context.Context, id string) (*User, error) {
	return scanUser(s.db.QueryRowContext(ctx, "SELECT "+userColumns+" FROM users WHERE id = ?", id))
}

func (s *Store) ListUsers(ctx context.Context) ([]*User, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+userColumns+" FROM users ORDER BY created_at")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var users []*User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		users = append(users, u)
	}
	return users, rows.Err()
}

func hashToken(token string) []byte {
	h := sha256.Sum256([]byte(token))
	return h[:]
}

// Only a hash of the token is persisted.
func (s *Store) CreateSession(ctx context.Context, token, userID, deviceType, deviceOS string) (*Session, error) {
	now := time.Now().UTC().Truncate(time.Millisecond)
	sess := &Session{
		ID:         uuid.NewV4().String(),
		UserID:     userID,
		DeviceType: deviceType,
		DeviceOS:   deviceOS,
		CreatedAt:  now,
		UpdatedAt:  now,
	}
	_, err := s.db.ExecContext(ctx,
		"INSERT INTO sessions (token_hash, id, user_id, device_type, device_os, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?)",
		hashToken(token), sess.ID, userID, deviceType, deviceOS, formatTime(now), formatTime(now),
	)
	if err != nil {
		return nil, err
	}
	return sess, nil
}

func (s *Store) UserForToken(ctx context.Context, token string) (*Session, *User, error) {
	var sess Session
	var created, updated string
	err := s.db.QueryRowContext(ctx,
		`SELECT id, user_id, device_type, device_os, created_at, updated_at, is_pending_sync_reset FROM sessions
		WHERE token_hash = ?`, hashToken(token),
	).Scan(&sess.ID, &sess.UserID, &sess.DeviceType, &sess.DeviceOS, &created, &updated, &sess.IsPendingSyncReset)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil, ErrNotFound
		}
		return nil, nil, err
	}
	sess.CreatedAt = parseTime(created)
	sess.UpdatedAt = parseTime(updated)
	u, err := s.UserByID(ctx, sess.UserID)
	if err != nil {
		return nil, nil, err
	}
	return &sess, u, nil
}

func (s *Store) DeleteSession(ctx context.Context, token string) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM sessions WHERE token_hash = ?", hashToken(token))
	return err
}
