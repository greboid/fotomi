package library

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"

	"g5d.dev/fotomi/internal/media"
	"g5d.dev/fotomi/internal/store"
)

// Metadata-free copies of assets, served by shared links that hide metadata.

func strippedBase(a *store.Asset) string {
	return filepath.Join("stripped", a.OwnerID, a.ID[:2], a.ID[2:4], a.ID)
}

// StrippedImage returns the path of a full-size JPEG of the image without metadata, creating it if needed.
func (l *Library) StrippedImage(ctx context.Context, a *store.Asset) (string, error) {
	if Kind(a) != media.KindImage {
		return "", fmt.Errorf("asset %s is not an image", a.ID)
	}
	return l.stripped(a, "-full.jpeg", func(dst string) error {
		data, err := media.FullSizeJPEG(l.Path(a.OriginalPath), a.MimeType)
		if err != nil {
			return err
		}
		return os.WriteFile(dst, data, 0o640)
	})
}

// StrippedVideo returns the path of an MP4 of the video without metadata, creating it if needed. It is made from
// the original if original is set, and from the playback version otherwise.
func (l *Library) StrippedVideo(ctx context.Context, a *store.Asset, original bool) (string, error) {
	if a.Type != store.AssetTypeVideo {
		return "", fmt.Errorf("asset %s is not a video", a.ID)
	}
	src, _ := l.PlaybackPath(a)
	suffix := "-playback.mp4"
	if original {
		src, suffix = l.Path(a.OriginalPath), "-original.mp4"
	}
	return l.stripped(a, suffix, func(dst string) error {
		return l.gen.StripMetadata(ctx, src, dst)
	})
}

func (l *Library) stripped(a *store.Asset, suffix string, create func(dst string) error) (string, error) {
	unlock := l.locks.lock("stripped:" + a.ID + suffix)
	defer unlock()
	path := l.Path(strippedBase(a) + suffix)
	if _, err := os.Stat(path); err == nil {
		return path, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return "", err
	}
	f, err := os.CreateTemp(filepath.Join(l.dataDir, "tmp"), "stripped-*"+filepath.Ext(suffix))
	if err != nil {
		return "", err
	}
	tmp := f.Name()
	_ = f.Close()
	defer func() { _ = os.Remove(tmp) }()
	if err := create(tmp); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, path); err != nil {
		return "", err
	}
	return path, nil
}

func (l *Library) removeStripped(a *store.Asset) {
	for _, suffix := range []string{"-full.jpeg", "-playback.mp4", "-original.mp4"} {
		if err := os.Remove(l.Path(strippedBase(a) + suffix)); err != nil && !errors.Is(err, os.ErrNotExist) {
			slog.Warn("Unable to remove stripped copy", "asset", a.ID, "error", err)
		}
	}
}
