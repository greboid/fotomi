package analysis

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"sync"
	"time"

	"g5d.dev/fotomi/internal/library"
	"g5d.dev/fotomi/internal/ml"
	"g5d.dev/fotomi/internal/onnx"
	"g5d.dev/fotomi/internal/store"
)

// ErrUnavailable means the model is disabled or still loading.
var ErrUnavailable = errors.New("the model needed for this search is not available")

type Config struct {
	ModelDir string
	// ModelURL is a Hugging Face organisation. Empty disables downloads.
	ModelURL string
	// An empty model name disables that analysis.
	CLIPModel string
	FaceModel string
	OCRModel  string
	Workers   int
	// Zero uses ONNX Runtime's default.
	Threads int
	// Zero disables CLIP duplicate detection.
	DuplicateMaxDistance float32
	// Maximum differing hash bits. Zero disables hash duplicate detection.
	DuplicateMaxHashDistance int
	FaceMaxDistance          float32
	MinFaces                 int
	MinFaceScore             float64
}

type Features struct {
	SmartSearch bool
	Faces       bool
	OCR         bool
	Duplicates  bool
}

type Analyser struct {
	config  Config
	store   *store.Store
	library *library.Library

	modelsMu sync.RWMutex
	loaded   bool
	clip     *ml.CLIP
	faces    *ml.Faces
	ocr      *ml.OCR

	embeddings   *index
	hashes       *hashIndex
	faceIndex    *index
	assetFacesMu sync.Mutex
	assetFaces   map[string][]string

	queue    chan string
	maintain chan struct{}
	// personMu serialises thumbnail generation and clustering.
	personMu sync.Mutex
}

func New(s *store.Store, l *library.Library, config Config) *Analyser {
	return &Analyser{
		config:     config,
		store:      s,
		library:    l,
		embeddings: newIndex(),
		hashes:     newHashIndex(),
		faceIndex:  newIndex(),
		assetFaces: map[string][]string{},
		queue:      make(chan string, 10_000),
		maintain:   make(chan struct{}, 1),
	}
}

// Features reports the configured analyses while models are loading.
func (a *Analyser) Features() Features {
	m := store.AnalysisModels{CLIP: a.config.CLIPModel, Faces: a.config.FaceModel, OCR: a.config.OCRModel, Hash: a.hashAlgorithm()}
	a.modelsMu.RLock()
	loaded := a.loaded
	a.modelsMu.RUnlock()
	if loaded {
		m = a.models()
	}
	return Features{
		SmartSearch: m.CLIP != "",
		Faces:       m.Faces != "",
		OCR:         m.OCR != "",
		Duplicates:  (m.CLIP != "" && a.config.DuplicateMaxDistance > 0) || m.Hash != "",
	}
}

// hashAlgorithm must change if PerceptualHash changes.
func (a *Analyser) hashAlgorithm() string {
	if a.config.DuplicateMaxHashDistance <= 0 {
		return ""
	}
	return "phash-dct64"
}

func (a *Analyser) models() store.AnalysisModels {
	a.modelsMu.RLock()
	defer a.modelsMu.RUnlock()
	m := store.AnalysisModels{Hash: a.hashAlgorithm()}
	if a.clip != nil {
		m.CLIP = a.config.CLIPModel
	}
	if a.faces != nil {
		m.Faces = a.config.FaceModel
	}
	if a.ocr != nil {
		m.OCR = a.config.OCRModel
	}
	return m
}

// Enqueue drops the request if the queue is full; the asset is picked up on next startup.
func (a *Analyser) Enqueue(id string) {
	select {
	case a.queue <- id:
	default:
		slog.Warn("Analysis queue full, deferring", "asset", id)
	}
}

func (a *Analyser) Run(ctx context.Context) {
	a.load(ctx)
	if ctx.Err() != nil {
		return
	}
	models := a.models()
	if models == (store.AnalysisModels{}) {
		return
	}
	if err := a.loadIndexes(ctx, models); err != nil {
		slog.Error("Unable to load stored embeddings", "error", err)
		return
	}

	var wg sync.WaitGroup
	wg.Go(func() { a.maintenanceLoop(ctx) })
	wg.Go(func() {
		ids, err := a.store.AssetIDsNeedingAnalysis(ctx, models)
		if err != nil {
			slog.Error("Unable to find assets needing analysis", "error", err)
			return
		}
		if len(ids) > 0 {
			slog.Info("Queueing assets for analysis", "count", len(ids))
		}
		for _, id := range ids {
			select {
			case a.queue <- id:
			case <-ctx.Done():
				return
			}
		}
	})
	a.scheduleMaintenance()
	for range max(a.config.Workers, 1) {
		wg.Go(func() {
			for {
				select {
				case <-ctx.Done():
					return
				case id := <-a.queue:
					if err := a.process(ctx, id); err != nil && ctx.Err() == nil {
						slog.Error("Unable to analyse asset", "asset", id, "error", err)
					}
				}
			}
		})
	}
	wg.Wait()
	a.modelsMu.Lock()
	defer a.modelsMu.Unlock()
	if a.clip != nil {
		a.clip.Close()
		a.clip = nil
	}
	if a.faces != nil {
		a.faces.Close()
		a.faces = nil
	}
	if a.ocr != nil {
		a.ocr.Close()
		a.ocr = nil
	}
}

func (a *Analyser) load(ctx context.Context) {
	opts := onnx.Options{Threads: a.config.Threads}
	loadModel := func(kind, name string, fn func(dir string) error) {
		if name == "" {
			return
		}
		dir, err := ensureModel(ctx, a.config.ModelDir, a.config.ModelURL, kind, name)
		if err == nil {
			err = fn(dir)
		}
		if err != nil {
			if ctx.Err() == nil {
				slog.Error("Unable to load model, disabling it", "model", name, "error", err)
			}
			return
		}
		slog.Info("Loaded model", "model", name)
	}
	loadModel("clip", a.config.CLIPModel, func(dir string) error {
		c, err := ml.LoadCLIP(dir, opts)
		a.modelsMu.Lock()
		a.clip = c
		a.modelsMu.Unlock()
		return err
	})
	loadModel("faces", a.config.FaceModel, func(dir string) error {
		f, err := ml.LoadFaces(dir, opts)
		if f != nil && a.config.MinFaceScore > 0 {
			f.MinScore = a.config.MinFaceScore
		}
		a.modelsMu.Lock()
		a.faces = f
		a.modelsMu.Unlock()
		return err
	})
	loadModel("ocr", a.config.OCRModel, func(dir string) error {
		o, err := ml.LoadOCR(dir, opts)
		a.modelsMu.Lock()
		a.ocr = o
		a.modelsMu.Unlock()
		return err
	})
	a.modelsMu.Lock()
	a.loaded = ctx.Err() == nil
	a.modelsMu.Unlock()
}

func (a *Analyser) loadIndexes(ctx context.Context, models store.AnalysisModels) error {
	if models.CLIP != "" {
		if err := a.store.DeleteEmbeddingsExcept(ctx, models.CLIP); err != nil {
			return err
		}
		if err := a.store.Embeddings(ctx, func(id, owner string, emb []float32) {
			a.embeddings.add(owner, id, emb)
		}); err != nil {
			return err
		}
	}
	if models.Hash != "" {
		if err := a.store.PerceptualHashes(ctx, models.Hash, func(id, owner string, h uint64) {
			a.hashes.add(owner, id, h)
		}); err != nil {
			return err
		}
	}
	return a.store.FaceEmbeddings(ctx, func(f *store.AssetFace) {
		a.faceIndex.add(f.OwnerID, f.ID, f.Embedding)
		a.assetFaces[f.AssetID] = append(a.assetFaces[f.AssetID], f.ID)
	})
}

func (a *Analyser) process(ctx context.Context, id string) error {
	asset, err := a.store.AssetByID(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if asset.PreviewPath == nil {
		return nil
	}
	state, err := a.store.AnalysisState(ctx, id)
	if err != nil {
		return err
	}
	want := a.models()
	needCLIP := want.CLIP != "" && state.CLIP != want.CLIP
	needFaces := want.Faces != "" && state.Faces != want.Faces
	needOCR := want.OCR != "" && state.OCR != want.OCR
	needHash := want.Hash != "" && state.Hash != want.Hash
	if !needCLIP && !needFaces && !needOCR && !needHash {
		return nil
	}

	start := time.Now()
	img, err := ml.LoadImage(a.library.Path(*asset.PreviewPath))
	if err != nil {
		return err
	}
	a.modelsMu.RLock()
	clip, faces, ocr := a.clip, a.faces, a.ocr
	a.modelsMu.RUnlock()

	var emb []float32
	if needCLIP {
		emb, err = clip.EncodeImage(img)
		if err != nil {
			return fmt.Errorf("smart search: %w", err)
		}
		if err := a.store.SetEmbedding(ctx, id, want.CLIP, emb); err != nil {
			return err
		}
		a.embeddings.add(asset.OwnerID, id, emb)
	}
	if needHash {
		h := ml.PerceptualHash(img)
		if err := a.store.SetPerceptualHash(ctx, id, want.Hash, h); err != nil {
			return err
		}
		a.hashes.add(asset.OwnerID, id, h)
	}
	if needCLIP || needHash {
		if err := a.detectDuplicates(ctx, asset, emb); err != nil {
			return fmt.Errorf("duplicate detection: %w", err)
		}
	}
	if needFaces {
		if err := a.detectFaces(ctx, faces, asset, img, want.Faces); err != nil {
			return fmt.Errorf("face detection: %w", err)
		}
	}
	if needOCR {
		texts, err := ocr.Read(img)
		if err != nil {
			return fmt.Errorf("OCR: %w", err)
		}
		rows := make([]*store.OCRText, len(texts))
		for i, t := range texts {
			r := &store.OCRText{BoxScore: t.BoxScore, TextScore: t.TextScore, Text: t.Text}
			for k := range 4 {
				r.X[k], r.Y[k] = t.Box[k][0], t.Box[k][1]
			}
			rows[i] = r
		}
		if err := a.store.SetOCR(ctx, id, asset.OwnerID, want.OCR, rows); err != nil {
			return err
		}
	}
	slog.Debug("Analysed asset", "asset", id, "duration", time.Since(start))
	return nil
}

// emb is nil if the embedding was not recalculated.
func (a *Analyser) detectDuplicates(ctx context.Context, asset *store.Asset, emb []float32) error {
	if asset.Visibility == store.VisibilityHidden {
		return nil
	}
	if emb == nil {
		emb = a.embeddings.get(asset.ID)
	}
	seen := map[string]bool{asset.ID: true}
	var candidates []string
	addCandidate := func(id string) {
		if !seen[id] {
			seen[id] = true
			candidates = append(candidates, id)
		}
	}
	if emb != nil && a.config.DuplicateMaxDistance > 0 {
		for _, m := range a.embeddings.search(asset.OwnerID, emb, a.config.DuplicateMaxDistance) {
			addCandidate(m.ID)
		}
	}
	if h, ok := a.hashes.get(asset.ID); ok && a.config.DuplicateMaxHashDistance > 0 {
		for _, id := range a.hashes.search(asset.OwnerID, h, a.config.DuplicateMaxHashDistance) {
			addCandidate(id)
		}
	}
	if len(candidates) == 0 {
		return nil
	}
	others, err := a.store.AssetsByIDs(ctx, candidates)
	if err != nil {
		return err
	}
	group := []string{asset.ID}
	for _, o := range others {
		if o.Type == asset.Type && o.DeletedAt == nil && o.Visibility != store.VisibilityHidden {
			group = append(group, o.ID)
		}
	}
	if len(group) < 2 {
		return nil
	}
	_, err = a.store.SetDuplicateGroup(ctx, asset.OwnerID, group)
	return err
}

func (a *Analyser) detectFaces(ctx context.Context, model *ml.Faces, asset *store.Asset, img *ml.RGB, modelName string) error {
	found, err := model.Detect(img)
	if err != nil {
		return err
	}
	rows := make([]*store.AssetFace, len(found))
	for i, f := range found {
		rows[i] = &store.AssetFace{
			OwnerID:     asset.OwnerID,
			ImageWidth:  img.W,
			ImageHeight: img.H,
			X1:          int(math.Round(f.X1)),
			Y1:          int(math.Round(f.Y1)),
			X2:          int(math.Round(f.X2)),
			Y2:          int(math.Round(f.Y2)),
			Score:       f.Score,
			Embedding:   f.Embedding,
		}
	}
	stored, affected, err := a.store.SetFaces(ctx, asset.ID, modelName, rows)
	if err != nil {
		return err
	}

	a.assetFacesMu.Lock()
	a.faceIndex.remove(a.assetFaces[asset.ID]...)
	ids := make([]string, len(stored))
	for i, f := range stored {
		a.faceIndex.add(f.OwnerID, f.ID, f.Embedding)
		ids[i] = f.ID
	}
	a.assetFaces[asset.ID] = ids
	a.assetFacesMu.Unlock()

	if len(stored) > 0 || len(affected) > 0 {
		a.scheduleMaintenance()
	}
	return nil
}

func (a *Analyser) AssetsRemoved(ids []string) {
	a.embeddings.remove(ids...)
	a.hashes.remove(ids...)
	a.assetFacesMu.Lock()
	for _, id := range ids {
		a.faceIndex.remove(a.assetFaces[id]...)
		delete(a.assetFaces, id)
	}
	a.assetFacesMu.Unlock()
	a.scheduleMaintenance()
}

func (a *Analyser) PeopleChanged() {
	a.scheduleMaintenance()
}

func (a *Analyser) scheduleMaintenance() {
	select {
	case a.maintain <- struct{}{}:
	default:
	}
}

// maintenanceLoop spaces out runs so a backlog is clustered in batches.
func (a *Analyser) maintenanceLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-a.maintain:
		}
		if err := a.maintainPeople(ctx); err != nil && ctx.Err() == nil {
			slog.Error("Unable to update people", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(10 * time.Second):
		}
	}
}

func (a *Analyser) maintainPeople(ctx context.Context) error {
	a.personMu.Lock()
	defer a.personMu.Unlock()

	if a.config.FaceModel != "" {
		owners, err := a.store.OwnersWithUnassignedFaces(ctx)
		if err != nil {
			return err
		}
		for _, owner := range owners {
			if err := a.cluster(ctx, owner); err != nil {
				return err
			}
		}
	}

	if err := a.store.ClearMissingFeatureFaces(ctx); err != nil {
		return err
	}
	removed, err := a.store.DeleteEmptyPeople(ctx)
	if err != nil {
		return err
	}
	for _, p := range removed {
		a.removeThumbnail(p)
	}
	ids, err := a.store.PeopleWithoutFeatureFace(ctx)
	if err != nil {
		return err
	}
	for _, id := range ids {
		face, err := a.store.BestFace(ctx, id)
		if err != nil {
			return err
		}
		if err := a.store.UpdatePerson(ctx, id, store.PersonUpdate{FaceID: &face.ID}); err != nil {
			return err
		}
	}
	people, err := a.store.PeopleMissingThumbnails(ctx)
	if err != nil {
		return err
	}
	for _, p := range people {
		if err := a.generateThumbnail(ctx, p); err != nil {
			slog.Warn("Unable to generate person thumbnail", "person", p.ID, "error", err)
		}
	}
	return nil
}

// A face with enough similar faces but no matching person starts a new person.
func (a *Analyser) cluster(ctx context.Context, owner string) error {
	for range 3 {
		faces, err := a.store.UnassignedFaces(ctx, owner)
		if err != nil {
			return err
		}
		people, err := a.store.FacePeople(ctx, owner)
		if err != nil {
			return err
		}
		changed := false
		for _, f := range faces {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			person, similar := "", 0
			for _, m := range a.faceIndex.search(owner, f.Embedding, a.config.FaceMaxDistance) {
				if m.ID == f.ID {
					continue
				}
				similar++
				if p, ok := people[m.ID]; ok && person == "" {
					person = p
				}
			}
			switch {
			case person != "":
				if err := a.store.AssignFaces(ctx, owner, []string{f.ID}, &person); err != nil {
					return err
				}
			case similar+1 >= a.config.MinFaces:
				p, err := a.store.CreatePerson(ctx, owner, &f.ID)
				if err != nil {
					return err
				}
				person = p.ID
			default:
				continue
			}
			people[f.ID] = person
			changed = true
		}
		if !changed {
			break
		}
	}
	return nil
}

// PersonThumbnail generates the thumbnail if needed.
func (a *Analyser) PersonThumbnail(ctx context.Context, p *store.Person) (string, error) {
	if p.ThumbnailPath != "" {
		if _, err := os.Stat(a.library.Path(p.ThumbnailPath)); err == nil {
			return a.library.Path(p.ThumbnailPath), nil
		}
	}
	a.personMu.Lock()
	defer a.personMu.Unlock()
	if p.FaceID == nil {
		face, err := a.store.BestFace(ctx, p.ID)
		if err != nil {
			return "", err
		}
		if err := a.store.UpdatePerson(ctx, p.ID, store.PersonUpdate{FaceID: &face.ID}); err != nil {
			return "", err
		}
		p.FaceID = &face.ID
	}
	if err := a.generateThumbnail(ctx, p); err != nil {
		return "", err
	}
	return a.library.Path(p.ThumbnailPath), nil
}

func thumbnailPath(p *store.Person) string {
	return filepath.ToSlash(filepath.Join("thumbs", p.OwnerID, "people", p.ID+".jpeg"))
}

const personThumbnailSize = 250

// generateThumbnail callers must hold personMu.
func (a *Analyser) generateThumbnail(ctx context.Context, p *store.Person) error {
	if p.FaceID == nil {
		return errors.New("person has no feature face")
	}
	face, err := a.store.FaceByID(ctx, *p.FaceID)
	if err != nil {
		return err
	}
	asset, err := a.store.AssetByID(ctx, face.AssetID)
	if err != nil {
		return err
	}
	if asset.PreviewPath == nil {
		return errors.New("feature face's asset has no preview")
	}
	img, err := ml.LoadImage(a.library.Path(*asset.PreviewPath))
	if err != nil {
		return err
	}
	// Face boxes are relative to the image that was analysed, which may differ if the preview was regenerated.
	sx, sy := float64(img.W)/float64(face.ImageWidth), float64(img.H)/float64(face.ImageHeight)
	cx, cy := float64(face.X1+face.X2)/2*sx, float64(face.Y1+face.Y2)/2*sy
	side := math.Max(float64(face.X2-face.X1)*sx, float64(face.Y2-face.Y1)*sy) * 1.5
	side = math.Min(side, float64(min(img.W, img.H)))
	x0 := math.Max(0, math.Min(cx-side/2, float64(img.W)-side))
	y0 := math.Max(0, math.Min(cy-side/2, float64(img.H)-side))
	crop := img.Crop(image.Rect(int(x0), int(y0), int(x0+side), int(y0+side)))
	size := min(personThumbnailSize, crop.W, crop.H)
	thumb := crop.Resize(size, size, ml.Bicubic)

	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, thumb.Image(), &jpeg.Options{Quality: 90}); err != nil {
		return err
	}
	rel := thumbnailPath(p)
	path := a.library.Path(rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, buf.Bytes(), 0o640); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	p.ThumbnailPath = rel
	return a.store.SetPersonThumbnail(ctx, p.ID, rel)
}

func (a *Analyser) removeThumbnail(p *store.Person) {
	if p.ThumbnailPath == "" {
		return
	}
	if err := os.Remove(a.library.Path(p.ThumbnailPath)); err != nil && !errors.Is(err, os.ErrNotExist) {
		slog.Warn("Unable to remove person thumbnail", "person", p.ID, "error", err)
	}
}

func (a *Analyser) RemovePersonThumbnails(people []*store.Person) {
	for _, p := range people {
		a.removeThumbnail(p)
	}
}

func (a *Analyser) SearchText(owner, query string) ([]Match, error) {
	a.modelsMu.RLock()
	clip := a.clip
	a.modelsMu.RUnlock()
	if clip == nil {
		return nil, ErrUnavailable
	}
	emb, err := clip.EncodeText(query)
	if err != nil {
		return nil, err
	}
	return a.embeddings.search(owner, emb, 0), nil
}

func (a *Analyser) SearchSimilar(owner, assetID string) ([]Match, error) {
	emb := a.embeddings.get(assetID)
	if emb == nil {
		return nil, ErrUnavailable
	}
	return a.embeddings.search(owner, emb, 0), nil
}

// MinFaces is also the face count an unnamed person needs to be listed.
func (a *Analyser) MinFaces() int {
	return max(a.config.MinFaces, 1)
}

type Status struct {
	// Loading is true until every configured model has been loaded or has failed to load.
	Loading bool
	Models  store.AnalysisModels
	Pending int
}

func (a *Analyser) Status(ctx context.Context, owner string) (Status, error) {
	a.modelsMu.RLock()
	loaded := a.loaded
	a.modelsMu.RUnlock()
	if !loaded {
		return Status{Loading: true}, nil
	}
	st := Status{Models: a.models()}
	if st.Models == (store.AnalysisModels{}) {
		return st, nil
	}
	var err error
	st.Pending, err = a.store.CountAssetsNeedingAnalysis(ctx, owner, st.Models)
	return st, err
}
