package library

import (
	"context"
	"crypto/sha1" //nolint:gosec // Immich clients identify assets by SHA-1.
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"uuid"

	"g5d.dev/fotomi/internal/media"
	"g5d.dev/fotomi/internal/store"
)

var ErrUnsupported = errors.New("unsupported file type")

type Library struct {
	store   *store.Store
	dataDir string
	gen     *media.Generator
	queue   chan string
	locks   keyedMutex
	onReady []func(*store.Asset)
}

// OnReady must be called before Run.
func (l *Library) OnReady(fn func(*store.Asset)) {
	l.onReady = append(l.onReady, fn)
}

func New(s *store.Store, dataDir, ffmpegPath string) (*Library, error) {
	for _, d := range []string{"upload", "thumbs", "tmp"} {
		if err := os.MkdirAll(filepath.Join(dataDir, d), 0o750); err != nil {
			return nil, err
		}
	}
	return &Library{
		store:   s,
		dataDir: dataDir,
		gen:     &media.Generator{FFmpegPath: ffmpegPath, TempDir: filepath.Join(dataDir, "tmp")},
		queue:   make(chan string, 10_000),
		locks:   keyedMutex{m: map[string]*keyedEntry{}},
	}, nil
}

func (l *Library) Path(rel string) string {
	return filepath.Join(l.dataDir, filepath.FromSlash(rel))
}

type Upload struct {
	OwnerID        string
	DeviceAssetID  string
	DeviceID       string
	Filename       string
	FileCreatedAt  time.Time
	FileModifiedAt time.Time
	// Client-reported duration in milliseconds, used if the file has none.
	Duration         *int64
	IsFavorite       bool
	Visibility       string
	LivePhotoVideoID string
	// Sidecar is an optional XMP sidecar, consumed by Commit.
	Sidecar *Staged
}

type Staged struct {
	path     string
	size     int64
	checksum []byte
	sha256   []byte
}

func (s *Staged) Size() int64 {
	return s.size
}

func (s *Staged) Checksum() []byte {
	return s.checksum
}

func (s *Staged) Discard() {
	if s.path != "" {
		_ = os.Remove(s.path)
		s.path = ""
	}
}

func (l *Library) Stage(r io.Reader) (*Staged, error) {
	tmp, err := os.CreateTemp(filepath.Join(l.dataDir, "tmp"), "upload-*")
	if err != nil {
		return nil, err
	}
	sha1Hash, sha256Hash := sha1.New(), sha256.New() //nolint:gosec
	size, err := io.Copy(io.MultiWriter(tmp, sha1Hash, sha256Hash), r)
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
		return nil, fmt.Errorf("writing upload: %w", err)
	}
	return &Staged{path: tmp.Name(), size: size, checksum: sha1Hash.Sum(nil), sha256: sha256Hash.Sum(nil)}, nil
}

// Commit returns the existing asset and duplicate=true if the owner already has the file. The staged file is always consumed.
func (l *Library) Commit(ctx context.Context, staged *Staged, u Upload) (asset *store.Asset, duplicate bool, err error) {
	defer staged.Discard()
	if u.Sidecar != nil {
		defer u.Sidecar.Discard()
	}

	if existing, err := l.store.AssetByChecksum(ctx, u.OwnerID, staged.checksum); err == nil {
		return existing, true, nil
	} else if !errors.Is(err, store.ErrNotFound) {
		return nil, false, err
	}

	mimeType, kind := media.Identify(u.Filename, staged.path)
	if kind == media.KindUnknown {
		return nil, false, fmt.Errorf("%w: %s", ErrUnsupported, mimeType)
	}

	md, err := media.ExtractMetadata(staged.path, mimeType)
	if err != nil {
		slog.Debug("Unable to extract metadata", "filename", u.Filename, "error", err)
	}
	if u.Sidecar != nil {
		if sm, err := media.ReadSidecar(u.Sidecar.path); err != nil {
			slog.Warn("Unable to read sidecar", "filename", u.Filename, "error", err)
		} else {
			md.Override(sm)
		}
	}

	id := uuid.NewV4().String()
	ext := strings.ToLower(filepath.Ext(u.Filename))
	rel := filepath.ToSlash(filepath.Join("upload", u.OwnerID, id[:2], id[2:4], id+ext))
	if err := os.MkdirAll(filepath.Dir(l.Path(rel)), 0o750); err != nil {
		return nil, false, err
	}
	if err := os.Rename(staged.path, l.Path(rel)); err != nil {
		return nil, false, fmt.Errorf("moving upload into place: %w", err)
	}
	staged.path = ""

	var sidecar *string
	if u.Sidecar != nil {
		sc := rel + ".xmp"
		if err := os.Rename(u.Sidecar.path, l.Path(sc)); err != nil {
			_ = os.Remove(l.Path(rel))
			return nil, false, fmt.Errorf("moving sidecar into place: %w", err)
		}
		u.Sidecar.path = ""
		sidecar = &sc
	}

	a := &store.Asset{
		ID:               id,
		OwnerID:          u.OwnerID,
		DeviceAssetID:    u.DeviceAssetID,
		DeviceID:         u.DeviceID,
		Type:             store.AssetTypeImage,
		OriginalPath:     rel,
		OriginalFilename: u.Filename,
		MimeType:         mimeType,
		FileSize:         staged.size,
		Checksum:         staged.checksum,
		SHA256:           staged.sha256,
		FileCreatedAt:    u.FileCreatedAt.UTC(),
		FileModifiedAt:   u.FileModifiedAt.UTC(),
		LocalDateTime:    u.FileCreatedAt.UTC(),
		IsFavorite:       u.IsFavorite,
		Visibility:       u.Visibility,
		SidecarPath:      sidecar,
	}
	if u.LivePhotoVideoID != "" {
		a.LivePhotoVideoID = &u.LivePhotoVideoID
	}
	applyMetadata(a, md, kind, u.Duration)

	created, err := l.store.CreateAsset(ctx, a)
	if err != nil {
		_ = os.Remove(l.Path(rel))
		if sidecar != nil {
			_ = os.Remove(l.Path(*sidecar))
		}
		if errors.Is(err, store.ErrDuplicate) {
			return created, true, nil
		}
		return nil, false, err
	}
	l.Enqueue(created.ID)
	return created, false, nil
}

func applyMetadata(a *store.Asset, md media.Metadata, kind media.Kind, uploadedDuration *int64) {
	if t := md.CapturedAt; t != nil {
		a.FileCreatedAt = t.UTC()
		// Keep the wall-clock time at the capture location, labelled as UTC.
		a.LocalDateTime = time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), time.UTC)
	}
	if md.Width > 0 && md.Height > 0 {
		a.Width, a.Height = &md.Width, &md.Height
	}
	if md.Make != "" {
		a.Make = &md.Make
	}
	if md.Model != "" {
		a.Model = &md.Model
	}
	a.Latitude, a.Longitude = md.Latitude, md.Longitude

	if kind == media.KindVideo {
		a.Type = store.AssetTypeVideo
		a.Duration = uploadedDuration
		if md.Duration > 0 {
			ms := md.Duration.Milliseconds()
			a.Duration = &ms
		}
	}
}

func Kind(a *store.Asset) media.Kind {
	switch a.Type {
	case store.AssetTypeImage:
		return media.KindImage
	case store.AssetTypeVideo:
		return media.KindVideo
	}
	return media.KindUnknown
}

// Enqueue drops the request if the queue is full; the startup scan or on-demand generation covers it.
func (l *Library) Enqueue(id string) {
	select {
	case l.queue <- id:
	default:
		slog.Warn("Derivative queue full, deferring", "asset", id)
	}
}

func (l *Library) Run(ctx context.Context, workers int) {
	go func() {
		ids, err := l.store.AssetIDsMissingDerivatives(ctx)
		if err != nil {
			slog.Error("Unable to find assets missing thumbnails", "error", err)
			return
		}
		if len(ids) > 0 {
			slog.Info("Queueing assets missing thumbnails", "count", len(ids))
		}
		for _, id := range ids {
			select {
			case l.queue <- id:
			case <-ctx.Done():
				return
			}
		}
	}()

	var wg sync.WaitGroup
	for range max(workers, 1) {
		wg.Go(func() {
			for {
				select {
				case <-ctx.Done():
					return
				case id := <-l.queue:
					if _, err := l.EnsureDerivatives(ctx, id); err != nil {
						slog.Error("Unable to generate thumbnails", "asset", id, "error", err)
					}
				}
			}
		})
	}
	wg.Wait()
}

func (l *Library) EnsureDerivatives(ctx context.Context, id string) (*store.Asset, error) {
	unlock := l.locks.lock(id)
	defer unlock()

	a, err := l.store.AssetByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if a.ThumbnailPath != nil && a.PreviewPath != nil {
		return a, nil
	}
	kind := Kind(a)
	if kind == media.KindUnknown {
		return a, nil
	}

	start := time.Now()
	d, err := l.gen.Generate(ctx, l.Path(a.OriginalPath), a.MimeType, kind)
	if err != nil {
		return nil, err
	}

	base := filepath.ToSlash(filepath.Join("thumbs", a.OwnerID, a.ID[:2], a.ID[2:4], a.ID))
	preview, thumb := base+"-preview.jpeg", base+"-thumbnail.webp"
	if err := os.MkdirAll(filepath.Dir(l.Path(base)), 0o750); err != nil {
		return nil, err
	}
	if err := writeFileAtomic(l.Path(preview), d.Preview); err != nil {
		return nil, err
	}
	if err := writeFileAtomic(l.Path(thumb), d.Thumbnail); err != nil {
		return nil, err
	}

	width, height := d.Width, d.Height
	if a.Width != nil && a.Height != nil {
		width, height = *a.Width, *a.Height
	}
	if err := l.store.SetDerivatives(ctx, a.ID, store.Derivatives{
		ThumbnailPath: thumb,
		PreviewPath:   preview,
		Thumbhash:     d.Thumbhash,
		Width:         width,
		Height:        height,
	}); err != nil {
		return nil, err
	}
	slog.Debug("Generated thumbnails", "asset", a.ID, "duration", time.Since(start))
	a, err = l.store.AssetByID(ctx, id)
	if err == nil {
		for _, fn := range l.onReady {
			fn(a)
		}
	}
	return a, err
}

func (l *Library) Remove(a *store.Asset) {
	for _, p := range []*string{&a.OriginalPath, a.ThumbnailPath, a.PreviewPath, a.SidecarPath, a.EncodedVideoPath} {
		if p == nil || *p == "" {
			continue
		}
		if err := os.Remove(l.Path(*p)); err != nil && !errors.Is(err, os.ErrNotExist) {
			slog.Warn("Unable to remove asset file", "asset", a.ID, "path", *p, "error", err)
		}
	}
	l.removeStripped(a)
}

// WriteSidecarLocation records the location in the asset's XMP sidecar, creating one beside the original if needed.
func (l *Library) WriteSidecarLocation(ctx context.Context, a *store.Asset, lat, lon float64) error {
	unlock := l.locks.lock("sidecar:" + a.ID)
	defer unlock()
	rel := a.OriginalPath + ".xmp"
	if a.SidecarPath != nil {
		rel = *a.SidecarPath
	}
	if err := media.WriteSidecarLocation(l.Path(rel), lat, lon); err != nil {
		return err
	}
	if a.SidecarPath == nil {
		return l.store.SetSidecarPath(ctx, a.ID, rel)
	}
	return nil
}

func writeFileAtomic(path string, data []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o640); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

type keyedEntry struct {
	mu   sync.Mutex
	refs int
}

type keyedMutex struct {
	mu sync.Mutex
	m  map[string]*keyedEntry
}

func (k *keyedMutex) lock(key string) func() {
	k.mu.Lock()
	e, ok := k.m[key]
	if !ok {
		e = &keyedEntry{}
		k.m[key] = e
	}
	e.refs++
	k.mu.Unlock()

	e.mu.Lock()
	return func() {
		e.mu.Unlock()
		k.mu.Lock()
		e.refs--
		if e.refs == 0 {
			delete(k.m, key)
		}
		k.mu.Unlock()
	}
}
