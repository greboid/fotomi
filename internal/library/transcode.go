package library

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"g5d.dev/fotomi/internal/media"
	"g5d.dev/fotomi/internal/store"
)

// Transcoder converts videos that browsers can't play into H.264/AAC MP4s.
type Transcoder struct {
	lib   *Library
	cfg   media.TranscodeConfig
	queue chan string
}

func (l *Library) NewTranscoder(cfg media.TranscodeConfig) *Transcoder {
	return &Transcoder{lib: l, cfg: cfg, queue: make(chan string, 10_000)}
}

// Enqueue drops the request if the queue is full; the startup scan covers it.
func (t *Transcoder) Enqueue(id string) {
	select {
	case t.queue <- id:
	default:
		slog.Warn("Transcode queue full, deferring", "asset", id)
	}
}

func (t *Transcoder) Run(ctx context.Context, workers int) {
	go func() {
		ids, err := t.lib.store.VideosNeedingTranscode(ctx, t.cfg.Key())
		if err != nil {
			slog.Error("Unable to find videos needing transcoding", "error", err)
			return
		}
		if len(ids) > 0 {
			slog.Info("Queueing videos for transcoding", "count", len(ids))
		}
		for _, id := range ids {
			select {
			case t.queue <- id:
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
				case id := <-t.queue:
					if err := t.Process(ctx, id); err != nil && ctx.Err() == nil {
						slog.Error("Unable to transcode video", "asset", id, "error", err)
					}
				}
			}
		})
	}
	wg.Wait()
}

// Process transcodes the video if the policy requires it, and removes any stale transcode if not.
// A failed transcode is recorded so it isn't retried until the settings change.
func (t *Transcoder) Process(ctx context.Context, id string) error {
	l := t.lib
	unlock := l.locks.lock("transcode:" + id)
	defer unlock()

	a, err := l.store.AssetByID(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	} else if err != nil {
		return err
	}
	key := t.cfg.Key()
	if a.Type != store.AssetTypeVideo || (a.TranscodeKey != nil && *a.TranscodeKey == key) {
		return nil
	}

	src := l.Path(a.OriginalPath)
	action, err := media.NeedsTranscode(src, a.MimeType, t.cfg)
	if err != nil {
		slog.Debug("Unable to inspect video, transcoding it", "asset", id, "error", err)
	}
	if action == media.TranscodeNone {
		if err := l.store.SetEncodedVideo(ctx, id, nil, key); err != nil {
			return ignoreNotFound(err)
		}
		l.removeEncoded(a)
		return nil
	}

	start := time.Now()
	rel := filepath.ToSlash(filepath.Join("encoded-video", a.OwnerID, a.ID[:2], a.ID[2:4], a.ID+".mp4"))
	if err := t.transcode(ctx, src, l.Path(rel), action); err != nil {
		if ctx.Err() == nil {
			if err := l.store.SetEncodedVideo(ctx, id, a.EncodedVideoPath, key); err != nil {
				return ignoreNotFound(err)
			}
		}
		return err
	}
	if err := l.store.SetEncodedVideo(ctx, id, &rel, key); err != nil {
		// The asset was deleted while transcoding.
		_ = os.Remove(l.Path(rel))
		return ignoreNotFound(err)
	}
	slog.Debug("Transcoded video", "asset", id, "remux", action == media.TranscodeRemux, "duration", time.Since(start))
	return nil
}

func (t *Transcoder) transcode(ctx context.Context, src, dst string, action media.TranscodeAction) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Join(t.lib.dataDir, "tmp"), "transcode-*.mp4")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_ = f.Close()
	defer func() { _ = os.Remove(tmp) }()

	if action == media.TranscodeRemux {
		err = t.lib.gen.Remux(ctx, src, tmp)
	} else {
		err = t.lib.gen.Transcode(ctx, src, tmp, t.cfg)
	}
	if err != nil {
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		return fmt.Errorf("moving transcode into place: %w", err)
	}
	return nil
}

// PlaybackPath returns the transcoded video if there is one, and the original otherwise.
func (l *Library) PlaybackPath(a *store.Asset) (path, contentType string) {
	if a.EncodedVideoPath != nil {
		if p := l.Path(*a.EncodedVideoPath); fileExists(p) {
			return p, "video/mp4"
		}
	}
	return l.Path(a.OriginalPath), a.MimeType
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func (l *Library) removeEncoded(a *store.Asset) {
	if a.EncodedVideoPath == nil {
		return
	}
	if err := os.Remove(l.Path(*a.EncodedVideoPath)); err != nil && !errors.Is(err, os.ErrNotExist) {
		slog.Warn("Unable to remove transcoded video", "asset", a.ID, "error", err)
	}
}

func ignoreNotFound(err error) error {
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	return err
}
