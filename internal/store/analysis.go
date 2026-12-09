package store

import (
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"math"
	"slices"
	"strings"
	"time"
	"uuid"
)

// An empty model name means that analysis is disabled.
type AnalysisModels struct {
	CLIP  string
	Faces string
	OCR   string
	Hash  string
}

func (s *Store) AssetIDsNeedingAnalysis(ctx context.Context, m AnalysisModels) ([]string, error) {
	return scanStrings(s.db.QueryContext(ctx, `SELECT a.id FROM assets a LEFT JOIN asset_analysis j ON j.asset_id = a.id
		WHERE a.preview_path IS NOT NULL AND (
			(? != '' AND COALESCE(j.clip_model, '') != ?) OR
			(? != '' AND COALESCE(j.face_model, '') != ?) OR
			(? != '' AND COALESCE(j.ocr_model, '') != ?) OR
			(? != '' AND COALESCE(j.hash_model, '') != ?))
		ORDER BY a.created_at`, m.CLIP, m.CLIP, m.Faces, m.Faces, m.OCR, m.OCR, m.Hash, m.Hash))
}

func (s *Store) CountAssetsNeedingAnalysis(ctx context.Context, ownerID string, m AnalysisModels) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM assets a LEFT JOIN asset_analysis j ON j.asset_id = a.id
		WHERE a.owner_id = ? AND a.preview_path IS NOT NULL AND (
			(? != '' AND COALESCE(j.clip_model, '') != ?) OR
			(? != '' AND COALESCE(j.face_model, '') != ?) OR
			(? != '' AND COALESCE(j.ocr_model, '') != ?) OR
			(? != '' AND COALESCE(j.hash_model, '') != ?))`, ownerID, m.CLIP, m.CLIP, m.Faces, m.Faces, m.OCR, m.OCR, m.Hash, m.Hash).Scan(&n)
	return n, err
}

func (s *Store) AnalysisState(ctx context.Context, assetID string) (AnalysisModels, error) {
	var m AnalysisModels
	err := s.db.QueryRowContext(ctx,
		"SELECT clip_model, face_model, ocr_model, hash_model FROM asset_analysis WHERE asset_id = ?", assetID).
		Scan(&m.CLIP, &m.Faces, &m.OCR, &m.Hash)
	if errors.Is(err, sql.ErrNoRows) {
		return m, nil
	}
	return m, err
}

func markAnalysed(ctx context.Context, tx *sql.Tx, assetID, column, model string) error {
	_, err := tx.ExecContext(ctx, "INSERT INTO asset_analysis (asset_id, "+column+") VALUES (?, ?) "+
		"ON CONFLICT (asset_id) DO UPDATE SET "+column+" = excluded."+column, assetID, model)
	return err
}

// EncodeVector uses little-endian float32s.
func EncodeVector(v []float32) []byte {
	b := make([]byte, 4*len(v))
	for i, f := range v {
		binary.LittleEndian.PutUint32(b[i*4:], math.Float32bits(f))
	}
	return b
}

func DecodeVector(b []byte) []float32 {
	v := make([]float32, len(b)/4)
	for i := range v {
		v[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[i*4:]))
	}
	return v
}

func (s *Store) SetEmbedding(ctx context.Context, assetID, model string, embedding []float32) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `INSERT INTO asset_embeddings (asset_id, model, embedding) VALUES (?, ?, ?)
		ON CONFLICT (asset_id) DO UPDATE SET model = excluded.model, embedding = excluded.embedding`,
		assetID, model, EncodeVector(embedding)); err != nil {
		return err
	}
	if err := markAnalysed(ctx, tx, assetID, "clip_model", model); err != nil {
		return err
	}
	return tx.Commit()
}

// Embeddings from other models cannot be compared with it.
func (s *Store) DeleteEmbeddingsExcept(ctx context.Context, model string) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM asset_embeddings WHERE model != ?", model)
	return err
}

func (s *Store) Embeddings(ctx context.Context, fn func(assetID, ownerID string, embedding []float32)) error {
	rows, err := s.db.QueryContext(ctx,
		"SELECT e.asset_id, a.owner_id, e.embedding FROM asset_embeddings e JOIN assets a ON a.id = e.asset_id")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id, owner string
		var b []byte
		if err := rows.Scan(&id, &owner, &b); err != nil {
			return err
		}
		fn(id, owner, DecodeVector(b))
	}
	return rows.Err()
}

func (s *Store) Embedding(ctx context.Context, assetID string) ([]float32, error) {
	var b []byte
	err := s.db.QueryRowContext(ctx, "SELECT embedding FROM asset_embeddings WHERE asset_id = ?", assetID).Scan(&b)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return DecodeVector(b), err
}

func (s *Store) SetPerceptualHash(ctx context.Context, assetID, algorithm string, hash uint64) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO asset_analysis (asset_id, hash_model, phash) VALUES (?, ?, ?)
		ON CONFLICT (asset_id) DO UPDATE SET hash_model = excluded.hash_model, phash = excluded.phash`,
		assetID, algorithm, int64(hash))
	return err
}

func (s *Store) PerceptualHashes(ctx context.Context, algorithm string, fn func(assetID, ownerID string, hash uint64)) error {
	rows, err := s.db.QueryContext(ctx, `SELECT j.asset_id, a.owner_id, j.phash FROM asset_analysis j
		JOIN assets a ON a.id = j.asset_id WHERE j.hash_model = ? AND j.phash IS NOT NULL`, algorithm)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id, owner string
		var h int64
		if err := rows.Scan(&id, &owner, &h); err != nil {
			return err
		}
		fn(id, owner, uint64(h))
	}
	return rows.Err()
}

// SetDuplicateGroup also merges any groups the assets are already in.
func (s *Store) SetDuplicateGroup(ctx context.Context, ownerID string, assetIDs []string) (string, error) {
	var groupID string
	err := s.write(ctx, func(tx *sql.Tx) error {
		args := []any{ownerID}
		for _, id := range assetIDs {
			args = append(args, id)
		}
		existing, err := scanStrings(tx.QueryContext(ctx, "SELECT DISTINCT duplicate_id FROM assets WHERE owner_id = ? AND id IN ("+
			placeholders(len(assetIDs))+") AND duplicate_id IS NOT NULL ORDER BY duplicate_id", args...))
		if err != nil {
			return err
		}
		if len(existing) > 0 {
			groupID = existing[0]
		} else {
			groupID = uuid.NewV4().String()
		}
		now := formatTime(time.Now())
		for _, old := range existing[min(1, len(existing)):] {
			if _, err := tx.ExecContext(ctx, "UPDATE assets SET duplicate_id = ?, updated_at = ? WHERE owner_id = ? AND duplicate_id = ?",
				groupID, now, ownerID, old); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, "UPDATE assets SET duplicate_id = ?, updated_at = ? WHERE owner_id = ? AND id IN ("+
			placeholders(len(assetIDs))+")", append([]any{groupID, now}, args...)...)
		return err
	})
	return groupID, err
}

// Only groups with at least two untrashed assets are returned.
func (s *Store) DuplicateGroups(ctx context.Context, ownerID string) (map[string][]*Asset, error) {
	assets, err := scanAssets(s.db.QueryContext(ctx, "SELECT "+assetColumns+
		" FROM assets WHERE owner_id = ? AND duplicate_id IS NOT NULL AND deleted_at IS NULL ORDER BY local_date_time, id",
		ownerID))
	if err != nil {
		return nil, err
	}
	groups := map[string][]*Asset{}
	for _, a := range assets {
		groups[*a.DuplicateID] = append(groups[*a.DuplicateID], a)
	}
	for id, g := range groups {
		if len(g) < 2 {
			delete(groups, id)
		}
	}
	return groups, nil
}

func (s *Store) ClearDuplicateGroups(ctx context.Context, ownerID string, groupIDs []string) error {
	if len(groupIDs) == 0 {
		return nil
	}
	args := []any{formatTime(time.Now()), ownerID}
	for _, id := range groupIDs {
		args = append(args, id)
	}
	_, err := s.db.ExecContext(ctx, "UPDATE assets SET duplicate_id = NULL, updated_at = ? WHERE owner_id = ? AND duplicate_id IN ("+
		placeholders(len(groupIDs))+")", args...)
	return err
}

// Bounding boxes are in pixels of an ImageWidth x ImageHeight image.
type AssetFace struct {
	ID          string
	AssetID     string
	OwnerID     string
	PersonID    *string
	ImageWidth  int
	ImageHeight int
	X1, Y1      int
	X2, Y2      int
	Score       float64
	Embedding   []float32
	SourceType  string
	UpdateID    string
}

const faceColumns = `id, asset_id, owner_id, person_id, image_width, image_height, x1, y1, x2, y2, score, embedding,
	source_type, update_id`

func scanFace(row interface{ Scan(...any) error }) (*AssetFace, error) {
	var f AssetFace
	var emb []byte
	if err := row.Scan(&f.ID, &f.AssetID, &f.OwnerID, &f.PersonID, &f.ImageWidth, &f.ImageHeight, &f.X1, &f.Y1,
		&f.X2, &f.Y2, &f.Score, &emb, &f.SourceType, &f.UpdateID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	f.Embedding = DecodeVector(emb)
	return &f, nil
}

func scanFaces(rows *sql.Rows, err error) ([]*AssetFace, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var faces []*AssetFace
	for rows.Next() {
		f, err := scanFace(rows)
		if err != nil {
			return nil, err
		}
		faces = append(faces, f)
	}
	return faces, rows.Err()
}

// SetFaces returns the stored faces and the IDs of people who lost faces.
func (s *Store) SetFaces(ctx context.Context, assetID, model string, faces []*AssetFace) ([]*AssetFace, []string, error) {
	var affected []string
	err := s.write(ctx, func(tx *sql.Tx) error {
		removed, err := scanFaces(tx.QueryContext(ctx, "DELETE FROM asset_faces WHERE asset_id = ? AND source_type = 'machine-learning' RETURNING "+
			faceColumns, assetID))
		if err != nil {
			return err
		}
		now := formatTime(time.Now())
		for _, f := range removed {
			if f.PersonID != nil && !slices.Contains(affected, *f.PersonID) {
				affected = append(affected, *f.PersonID)
			}
			if err := auditFace(ctx, tx, f, now); err != nil {
				return err
			}
		}
		for _, f := range faces {
			f.ID = uuid.NewV4().String()
			f.AssetID = assetID
			f.SourceType = "machine-learning"
			f.UpdateID = newUpdateID()
			if _, err := tx.ExecContext(ctx, "INSERT INTO asset_faces ("+faceColumns+") VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
				f.ID, f.AssetID, f.OwnerID, f.PersonID, f.ImageWidth, f.ImageHeight, f.X1, f.Y1, f.X2, f.Y2, f.Score,
				EncodeVector(f.Embedding), f.SourceType, f.UpdateID); err != nil {
				return err
			}
		}
		if len(affected) > 0 {
			if err := clearRemovedFeatureFaces(ctx, tx, affected); err != nil {
				return err
			}
		}
		return markAnalysed(ctx, tx, assetID, "face_model", model)
	})
	return faces, affected, err
}

func auditFace(ctx context.Context, tx *sql.Tx, f *AssetFace, now string) error {
	_, err := tx.ExecContext(ctx, "INSERT INTO asset_face_audit (id, face_id, owner_id, deleted_at) VALUES (?, ?, ?, ?)",
		newUpdateID(), f.ID, f.OwnerID, now)
	return err
}

func clearRemovedFeatureFaces(ctx context.Context, tx *sql.Tx, people []string) error {
	for _, id := range people {
		if _, err := tx.ExecContext(ctx, `UPDATE people SET face_id = NULL, thumbnail_path = '', updated_at = ?,
			update_id = ? WHERE id = ? AND face_id IS NOT NULL AND face_id NOT IN (SELECT id FROM asset_faces)`,
			formatTime(time.Now()), newUpdateID(), id); err != nil {
			return err
		}
	}
	return nil
}

// FaceEmbeddings skips manually added faces, which have no embedding.
func (s *Store) FaceEmbeddings(ctx context.Context, fn func(*AssetFace)) error {
	rows, err := s.db.QueryContext(ctx, "SELECT "+faceColumns+" FROM asset_faces WHERE length(embedding) > 0")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		f, err := scanFace(rows)
		if err != nil {
			return err
		}
		fn(f)
	}
	return rows.Err()
}

func (s *Store) FaceByID(ctx context.Context, id string) (*AssetFace, error) {
	return scanFace(s.db.QueryRowContext(ctx, "SELECT "+faceColumns+" FROM asset_faces WHERE id = ?", id))
}

// FacesForAsset returns faces largest first.
func (s *Store) FacesForAsset(ctx context.Context, assetID string) ([]*AssetFace, error) {
	return scanFaces(s.db.QueryContext(ctx, "SELECT "+faceColumns+
		" FROM asset_faces WHERE asset_id = ? ORDER BY (x2 - x1) * (y2 - y1) DESC", assetID))
}

// UnassignedFaces returns faces oldest asset first.
func (s *Store) UnassignedFaces(ctx context.Context, ownerID string) ([]*AssetFace, error) {
	return scanFaces(s.db.QueryContext(ctx, "SELECT f."+strings.ReplaceAll(faceColumns, ", ", ", f.")+
		` FROM asset_faces f JOIN assets a ON a.id = f.asset_id WHERE f.owner_id = ? AND f.person_id IS NULL
		AND length(f.embedding) > 0 ORDER BY a.local_date_time, f.id`, ownerID))
}

const SourceManual = "manual"

// AddManualFace stores a face drawn by the user, which has no embedding and is never clustered.
func (s *Store) AddManualFace(ctx context.Context, f *AssetFace) error {
	f.ID = uuid.NewV4().String()
	f.SourceType = SourceManual
	f.Score = 1
	return s.write(ctx, func(tx *sql.Tx) error {
		f.UpdateID = newUpdateID()
		_, err := tx.ExecContext(ctx, "INSERT INTO asset_faces ("+faceColumns+") VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
			f.ID, f.AssetID, f.OwnerID, f.PersonID, f.ImageWidth, f.ImageHeight, f.X1, f.Y1, f.X2, f.Y2, f.Score,
			[]byte{}, f.SourceType, f.UpdateID)
		return err
	})
}

// DeleteFace records the deletion for sync clients and clears the face from any person featuring it.
func (s *Store) DeleteFace(ctx context.Context, ownerID, id string) (*AssetFace, error) {
	var removed *AssetFace
	err := s.write(ctx, func(tx *sql.Tx) error {
		f, err := scanFace(tx.QueryRowContext(ctx, "DELETE FROM asset_faces WHERE owner_id = ? AND id = ? RETURNING "+faceColumns, ownerID, id))
		if err != nil {
			return err
		}
		removed = f
		if err := auditFace(ctx, tx, f, formatTime(time.Now())); err != nil {
			return err
		}
		if f.PersonID != nil {
			return clearRemovedFeatureFaces(ctx, tx, []string{*f.PersonID})
		}
		return nil
	})
	return removed, err
}

func (s *Store) FacePeople(ctx context.Context, ownerID string) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT id, person_id FROM asset_faces WHERE owner_id = ? AND person_id IS NOT NULL", ownerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	m := map[string]string{}
	for rows.Next() {
		var face, person string
		if err := rows.Scan(&face, &person); err != nil {
			return nil, err
		}
		m[face] = person
	}
	return m, rows.Err()
}

func (s *Store) OwnersWithUnassignedFaces(ctx context.Context) ([]string, error) {
	return scanStrings(s.db.QueryContext(ctx, "SELECT DISTINCT owner_id FROM asset_faces WHERE person_id IS NULL AND length(embedding) > 0"))
}

// A nil person unassigns the faces.
func (s *Store) AssignFaces(ctx context.Context, ownerID string, faceIDs []string, personID *string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		return assignFaces(ctx, tx, ownerID, faceIDs, personID)
	})
}

func assignFaces(ctx context.Context, tx *sql.Tx, ownerID string, faceIDs []string, personID *string) error {
	stmt, err := tx.PrepareContext(ctx, "UPDATE asset_faces SET person_id = ?, update_id = ? WHERE owner_id = ? AND id = ?")
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, id := range faceIDs {
		if _, err := stmt.ExecContext(ctx, personID, newUpdateID(), ownerID, id); err != nil {
			return err
		}
	}
	return nil
}

type Person struct {
	ID            string
	OwnerID       string
	Name          string
	BirthDate     *string
	Color         *string
	IsHidden      bool
	IsFavorite    bool
	FaceID        *string
	ThumbnailPath string
	CreatedAt     time.Time
	UpdatedAt     time.Time
	UpdateID      string
	// Only set by queries that join it.
	FaceAssetID *string
	// Only set by People.
	Faces int
}

const personColumns = `p.id, p.owner_id, p.name, p.birth_date, p.color, p.is_hidden, p.is_favorite, p.face_id,
	p.thumbnail_path, p.created_at, p.updated_at, p.update_id, f.asset_id`

const personFrom = " FROM people p LEFT JOIN asset_faces f ON f.id = p.face_id"

func scanPerson(row interface{ Scan(...any) error }, extra ...any) (*Person, error) {
	var p Person
	var created, updated string
	dest := append([]any{&p.ID, &p.OwnerID, &p.Name, &p.BirthDate, &p.Color, &p.IsHidden, &p.IsFavorite, &p.FaceID,
		&p.ThumbnailPath, &created, &updated, &p.UpdateID, &p.FaceAssetID}, extra...)
	if err := row.Scan(dest...); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	p.CreatedAt = parseTime(created)
	p.UpdatedAt = parseTime(updated)
	return &p, nil
}

// CreatePerson also assigns faceID to the new person.
func (s *Store) CreatePerson(ctx context.Context, ownerID string, faceID *string) (*Person, error) {
	now := time.Now().UTC().Truncate(time.Millisecond)
	p := &Person{ID: uuid.NewV4().String(), OwnerID: ownerID, FaceID: faceID, CreatedAt: now, UpdatedAt: now}
	err := s.write(ctx, func(tx *sql.Tx) error {
		p.UpdateID = newUpdateID()
		if _, err := tx.ExecContext(ctx, `INSERT INTO people (id, owner_id, face_id, created_at, updated_at, update_id)
			VALUES (?, ?, ?, ?, ?, ?)`, p.ID, ownerID, faceID, formatTime(now), formatTime(now), p.UpdateID); err != nil {
			return err
		}
		if faceID == nil {
			return nil
		}
		return assignFaces(ctx, tx, ownerID, []string{*faceID}, &p.ID)
	})
	if err != nil {
		return nil, err
	}
	return s.PersonByID(ctx, p.ID)
}

func (s *Store) PersonByID(ctx context.Context, id string) (*Person, error) {
	return scanPerson(s.db.QueryRowContext(ctx, "SELECT "+personColumns+personFrom+" WHERE p.id = ?", id))
}

type PeopleFilter struct {
	OwnerID    string
	WithHidden bool
	Name       string
	// MinFaces excludes unnamed people with fewer faces.
	MinFaces int
}

// People orders favourites and named people first, then by face count.
func (s *Store) People(ctx context.Context, f PeopleFilter) ([]*Person, error) {
	clauses := []string{"p.owner_id = ?"}
	args := []any{f.OwnerID}
	if !f.WithHidden {
		clauses = append(clauses, "p.is_hidden = 0")
	}
	if f.Name != "" {
		clauses = append(clauses, "p.name LIKE ? ESCAPE '\\'")
		args = append(args, "%"+escapeLike(f.Name)+"%")
	}
	args = append(args, max(f.MinFaces, 1))
	rows, err := s.db.QueryContext(ctx, "SELECT "+personColumns+`,
		(SELECT COUNT(*) FROM asset_faces c JOIN assets a ON a.id = c.asset_id WHERE c.person_id = p.id AND a.deleted_at IS NULL) AS faces
		`+personFrom+" WHERE "+strings.Join(clauses, " AND ")+`
		GROUP BY p.id HAVING faces >= ? OR (p.name != '' AND faces > 0)
		ORDER BY p.is_hidden, p.is_favorite DESC, p.name = '', faces DESC, p.created_at, p.id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var people []*Person
	for rows.Next() {
		var faces int
		p, err := scanPerson(rows, &faces)
		if err != nil {
			return nil, err
		}
		p.Faces = faces
		people = append(people, p)
	}
	return people, rows.Err()
}

func escapeLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

// Nil fields are left unchanged.
type PersonUpdate struct {
	Name       *string
	BirthDate  **string
	Color      **string
	IsHidden   *bool
	IsFavorite *bool
	FaceID     *string
}

func (s *Store) UpdatePerson(ctx context.Context, id string, u PersonUpdate) error {
	var sets []string
	var args []any
	add := func(col string, v any) {
		sets = append(sets, col+" = ?")
		args = append(args, v)
	}
	if u.Name != nil {
		add("name", *u.Name)
	}
	if u.BirthDate != nil {
		add("birth_date", *u.BirthDate)
	}
	if u.Color != nil {
		add("color", *u.Color)
	}
	if u.IsHidden != nil {
		add("is_hidden", *u.IsHidden)
	}
	if u.IsFavorite != nil {
		add("is_favorite", *u.IsFavorite)
	}
	if u.FaceID != nil {
		add("face_id", *u.FaceID)
		add("thumbnail_path", "")
	}
	return s.write(ctx, func(tx *sql.Tx) error {
		add("updated_at", formatTime(time.Now()))
		add("update_id", newUpdateID())
		_, err := tx.ExecContext(ctx, "UPDATE people SET "+strings.Join(sets, ", ")+" WHERE id = ?", append(args, id)...)
		return err
	})
}

// SetPersonThumbnail is not a sync-visible change.
func (s *Store) SetPersonThumbnail(ctx context.Context, id, path string) error {
	_, err := s.db.ExecContext(ctx, "UPDATE people SET thumbnail_path = ? WHERE id = ?", path, id)
	return err
}

func (s *Store) PeopleMissingThumbnails(ctx context.Context) ([]*Person, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+personColumns+personFrom+" WHERE p.thumbnail_path = '' AND p.face_id IS NOT NULL")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var people []*Person
	for rows.Next() {
		p, err := scanPerson(rows)
		if err != nil {
			return nil, err
		}
		people = append(people, p)
	}
	return people, rows.Err()
}

func (s *Store) PeopleWithoutFeatureFace(ctx context.Context) ([]string, error) {
	return scanStrings(s.db.QueryContext(ctx,
		"SELECT p.id FROM people p WHERE p.face_id IS NULL AND EXISTS (SELECT 1 FROM asset_faces f WHERE f.person_id = p.id)"))
}

// BestFace returns the person's largest, most confident face.
func (s *Store) BestFace(ctx context.Context, personID string) (*AssetFace, error) {
	return scanFace(s.db.QueryRowContext(ctx, "SELECT "+faceColumns+
		" FROM asset_faces WHERE person_id = ? ORDER BY score * (x2 - x1) * (y2 - y1) * 1.0 / (image_width * image_height) DESC LIMIT 1",
		personID))
}

func (s *Store) PersonFaceOnAsset(ctx context.Context, personID, assetID string) (*AssetFace, error) {
	return scanFace(s.db.QueryRowContext(ctx, "SELECT "+faceColumns+
		" FROM asset_faces WHERE person_id = ? AND asset_id = ? ORDER BY (x2 - x1) * (y2 - y1) DESC LIMIT 1", personID, assetID))
}

// PersonAssetCount counts untrashed assets only.
func (s *Store) PersonAssetCount(ctx context.Context, personID string) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(DISTINCT f.asset_id) FROM asset_faces f JOIN assets a ON a.id = f.asset_id
		WHERE f.person_id = ? AND a.deleted_at IS NULL`, personID).Scan(&n)
	return n, err
}

func (s *Store) PeopleForAssets(ctx context.Context, assetIDs []string) (map[string][]*Person, error) {
	result := map[string][]*Person{}
	for chunk := range slices.Chunk(assetIDs, 500) {
		args := make([]any, len(chunk))
		for i, id := range chunk {
			args[i] = id
		}
		rows, err := s.db.QueryContext(ctx, "SELECT DISTINCT "+personColumns+`, af.asset_id FROM asset_faces af
			JOIN people p ON p.id = af.person_id LEFT JOIN asset_faces f ON f.id = p.face_id
			WHERE af.asset_id IN (`+placeholders(len(chunk))+") ORDER BY p.name = '', p.name, p.created_at", args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var assetID string
			p, err := scanPerson(rows, &assetID)
			if err != nil {
				_ = rows.Close()
				return nil, err
			}
			result[assetID] = append(result[assetID], p)
		}
		if err := rows.Close(); err != nil {
			return nil, err
		}
	}
	return result, nil
}

func (s *Store) MergePeople(ctx context.Context, ownerID, target string, sources []string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		for _, src := range sources {
			faces, err := scanStrings(tx.QueryContext(ctx, "SELECT id FROM asset_faces WHERE owner_id = ? AND person_id = ?", ownerID, src))
			if err != nil {
				return err
			}
			if err := assignFaces(ctx, tx, ownerID, faces, &target); err != nil {
				return err
			}
		}
		return deletePeople(ctx, tx, ownerID, sources)
	})
}

func (s *Store) DeletePeople(ctx context.Context, ownerID string, ids []string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		for _, id := range ids {
			faces, err := scanStrings(tx.QueryContext(ctx, "SELECT id FROM asset_faces WHERE owner_id = ? AND person_id = ?", ownerID, id))
			if err != nil {
				return err
			}
			if err := assignFaces(ctx, tx, ownerID, faces, nil); err != nil {
				return err
			}
		}
		return deletePeople(ctx, tx, ownerID, ids)
	})
}

func deletePeople(ctx context.Context, tx *sql.Tx, ownerID string, ids []string) error {
	now := formatTime(time.Now())
	for _, id := range ids {
		res, err := tx.ExecContext(ctx, "DELETE FROM people WHERE owner_id = ? AND id = ?", ownerID, id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			continue
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO person_audit (id, person_id, owner_id, deleted_at) VALUES (?, ?, ?, ?)",
			newUpdateID(), id, ownerID, now); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) ClearMissingFeatureFaces(ctx context.Context) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		ids, err := scanStrings(tx.QueryContext(ctx,
			"SELECT id FROM people WHERE face_id IS NOT NULL AND face_id NOT IN (SELECT id FROM asset_faces)"))
		if err != nil {
			return err
		}
		return clearRemovedFeatureFaces(ctx, tx, ids)
	})
}

// DeleteEmptyPeople only removes unnamed people.
func (s *Store) DeleteEmptyPeople(ctx context.Context) ([]*Person, error) {
	var removed []*Person
	err := s.write(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, "SELECT "+personColumns+personFrom+
			" WHERE p.name = '' AND NOT EXISTS (SELECT 1 FROM asset_faces c WHERE c.person_id = p.id)")
		if err != nil {
			return err
		}
		for rows.Next() {
			p, err := scanPerson(rows)
			if err != nil {
				_ = rows.Close()
				return err
			}
			removed = append(removed, p)
		}
		if err := rows.Close(); err != nil {
			return err
		}
		for _, p := range removed {
			if err := deletePeople(ctx, tx, p.OwnerID, []string{p.ID}); err != nil {
				return err
			}
		}
		return nil
	})
	return removed, err
}

// Coordinates are fractions of the image size, clockwise from the top left corner.
type OCRText struct {
	ID        string
	AssetID   string
	OwnerID   string
	X         [4]float64
	Y         [4]float64
	BoxScore  float64
	TextScore float64
	Text      string
	UpdateID  string
}

const ocrColumns = "id, asset_id, owner_id, x1, y1, x2, y2, x3, y3, x4, y4, box_score, text_score, text, update_id"

func scanOCR(rows *sql.Rows, err error) ([]*OCRText, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var texts []*OCRText
	for rows.Next() {
		var t OCRText
		if err := rows.Scan(&t.ID, &t.AssetID, &t.OwnerID, &t.X[0], &t.Y[0], &t.X[1], &t.Y[1], &t.X[2], &t.Y[2],
			&t.X[3], &t.Y[3], &t.BoxScore, &t.TextScore, &t.Text, &t.UpdateID); err != nil {
			return nil, err
		}
		texts = append(texts, &t)
	}
	return texts, rows.Err()
}

func (s *Store) SetOCR(ctx context.Context, assetID, ownerID, model string, texts []*OCRText) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		removed, err := scanOCR(tx.QueryContext(ctx, "DELETE FROM asset_ocr WHERE asset_id = ? RETURNING "+ocrColumns, assetID))
		if err != nil {
			return err
		}
		now := formatTime(time.Now())
		for _, t := range removed {
			if _, err := tx.ExecContext(ctx, "INSERT INTO asset_ocr_audit (id, ocr_id, asset_id, owner_id, deleted_at) VALUES (?, ?, ?, ?, ?)",
				newUpdateID(), t.ID, t.AssetID, t.OwnerID, now); err != nil {
				return err
			}
		}
		for _, t := range texts {
			t.ID = uuid.NewV4().String()
			t.AssetID = assetID
			t.OwnerID = ownerID
			t.UpdateID = newUpdateID()
			if _, err := tx.ExecContext(ctx, "INSERT INTO asset_ocr ("+ocrColumns+") VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
				t.ID, t.AssetID, t.OwnerID, t.X[0], t.Y[0], t.X[1], t.Y[1], t.X[2], t.Y[2], t.X[3], t.Y[3], t.BoxScore,
				t.TextScore, t.Text, t.UpdateID); err != nil {
				return err
			}
		}
		return markAnalysed(ctx, tx, assetID, "ocr_model", model)
	})
}

// OCRForAsset returns text in reading order.
func (s *Store) OCRForAsset(ctx context.Context, assetID string) ([]*OCRText, error) {
	return scanOCR(s.db.QueryContext(ctx, "SELECT "+ocrColumns+" FROM asset_ocr WHERE asset_id = ? ORDER BY rowid", assetID))
}

type SearchFilter struct {
	OwnerID string
	// If not nil, limits results to these assets.
	IDs []string
	// Visibility defaults to the timeline; "all" includes every visibility except locked.
	Visibility   string
	WithDeleted  bool
	OnlyDeleted  bool
	IsFavorite   *bool
	Type         string
	PersonIDs    []string
	Text         string
	Filename     string
	TakenAfter   *time.Time
	TakenBefore  *time.Time
	Make         string
	Model        string
	City         string
	State        string
	Country      string
	AlbumIDs     []string
	IsDuplicated *bool
}

func (f SearchFilter) where() (string, []any) {
	clauses := []string{"owner_id = ?"}
	args := []any{f.OwnerID}
	switch {
	case f.OnlyDeleted:
		clauses = append(clauses, "deleted_at IS NOT NULL")
	case !f.WithDeleted:
		clauses = append(clauses, "deleted_at IS NULL")
	}
	switch f.Visibility {
	case "":
		clauses = append(clauses, "visibility IN (?, ?)")
		args = append(args, VisibilityTimeline, VisibilityArchive)
	case "all":
		clauses = append(clauses, "visibility != ?")
		args = append(args, VisibilityLocked)
	default:
		clauses = append(clauses, "visibility = ?")
		args = append(args, f.Visibility)
	}
	if f.IsFavorite != nil {
		clauses = append(clauses, "is_favorite = ?")
		args = append(args, *f.IsFavorite)
	}
	if f.Type != "" {
		clauses = append(clauses, "type = ?")
		args = append(args, f.Type)
	}
	for _, p := range f.PersonIDs {
		clauses = append(clauses, "id IN (SELECT asset_id FROM asset_faces WHERE person_id = ?)")
		args = append(args, p)
	}
	if f.Text != "" {
		clauses = append(clauses, "id IN (SELECT asset_id FROM asset_ocr WHERE owner_id = ? AND text LIKE ? ESCAPE '\\')")
		args = append(args, f.OwnerID, "%"+escapeLike(f.Text)+"%")
	}
	if f.Filename != "" {
		clauses = append(clauses, "original_filename LIKE ? ESCAPE '\\'")
		args = append(args, "%"+escapeLike(f.Filename)+"%")
	}
	if f.TakenAfter != nil {
		clauses = append(clauses, "file_created_at >= ?")
		args = append(args, formatTime(*f.TakenAfter))
	}
	if f.TakenBefore != nil {
		clauses = append(clauses, "file_created_at <= ?")
		args = append(args, formatTime(*f.TakenBefore))
	}
	if f.Make != "" {
		clauses = append(clauses, "make = ?")
		args = append(args, f.Make)
	}
	if f.Model != "" {
		clauses = append(clauses, "model = ?")
		args = append(args, f.Model)
	}
	for col, v := range map[string]string{"city": f.City, "state": f.State, "country": f.Country} {
		if v != "" {
			clauses = append(clauses, col+" = ?")
			args = append(args, v)
		}
	}
	for _, id := range f.AlbumIDs {
		clauses = append(clauses, "id IN (SELECT asset_id FROM album_assets WHERE album_id = ?)")
		args = append(args, id)
	}
	if f.IsDuplicated != nil {
		if *f.IsDuplicated {
			clauses = append(clauses, "duplicate_id IS NOT NULL")
		} else {
			clauses = append(clauses, "duplicate_id IS NULL")
		}
	}
	if f.IDs != nil {
		if len(f.IDs) == 0 {
			clauses = append(clauses, "0")
		} else {
			clauses = append(clauses, "id IN ("+placeholders(len(f.IDs))+")")
			for _, id := range f.IDs {
				args = append(args, id)
			}
		}
	}
	return strings.Join(clauses, " AND "), args
}

// SearchAssets returns newest first unless ascending.
func (s *Store) SearchAssets(ctx context.Context, f SearchFilter, ascending bool, offset, limit int) ([]*Asset, error) {
	where, args := f.where()
	order := "DESC"
	if ascending {
		order = "ASC"
	}
	return scanAssets(s.db.QueryContext(ctx, "SELECT "+assetColumns+" FROM assets WHERE "+where+
		" ORDER BY file_created_at "+order+", id LIMIT ? OFFSET ?", append(args, limit, offset)...))
}

// FilterAssetIDs preserves the order of ids.
func (s *Store) FilterAssetIDs(ctx context.Context, f SearchFilter, ids []string) ([]string, error) {
	matched := map[string]bool{}
	for chunk := range slices.Chunk(ids, 500) {
		f.IDs = chunk
		where, args := f.where()
		found, err := scanStrings(s.db.QueryContext(ctx, "SELECT id FROM assets WHERE "+where, args...))
		if err != nil {
			return nil, err
		}
		for _, id := range found {
			matched[id] = true
		}
	}
	result := make([]string, 0, len(matched))
	for _, id := range ids {
		if matched[id] {
			result = append(result, id)
		}
	}
	return result, nil
}

// AssetsByIDs preserves order and omits missing assets.
func (s *Store) AssetsByIDs(ctx context.Context, ids []string) ([]*Asset, error) {
	byID := map[string]*Asset{}
	for chunk := range slices.Chunk(ids, 500) {
		args := make([]any, len(chunk))
		for i, id := range chunk {
			args[i] = id
		}
		assets, err := scanAssets(s.db.QueryContext(ctx, "SELECT "+assetColumns+" FROM assets WHERE id IN ("+
			placeholders(len(chunk))+")", args...))
		if err != nil {
			return nil, err
		}
		for _, a := range assets {
			byID[a.ID] = a
		}
	}
	result := make([]*Asset, 0, len(byID))
	for _, id := range ids {
		if a, ok := byID[id]; ok {
			result = append(result, a)
		}
	}
	return result, nil
}

func scanStrings(rows *sql.Rows, err error) ([]string, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}
