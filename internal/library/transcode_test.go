package library

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"g5d.dev/fotomi/internal/media"
	"g5d.dev/fotomi/internal/store"
)

func TestTranscoderProcess(t *testing.T) {
	ffmpeg := media.FindFFmpeg("ffmpeg")
	if ffmpeg == "" {
		t.Skip("ffmpeg unavailable")
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "src.mkv")
	if out, err := exec.Command(ffmpeg, "-hide_banner", "-loglevel", "error", "-nostdin",
		"-f", "lavfi", "-i", "testsrc=duration=1:size=320x240:rate=10",
		"-c:v", "mpeg4", "-y", src).CombinedOutput(); err != nil {
		t.Skipf("unable to encode sample (%v): %s", err, out)
	}
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}

	db, err := store.Open(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	user, err := db.CreateUser(t.Context(), "a@example.com", "A", "sub-a", true)
	if err != nil {
		t.Fatal(err)
	}
	lib, err := New(db, filepath.Join(dir, "data"), ffmpeg)
	if err != nil {
		t.Fatal(err)
	}
	staged, err := lib.Stage(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	a, _, err := lib.Commit(t.Context(), staged, Upload{OwnerID: user.ID, DeviceAssetID: "d", DeviceID: "d",
		Filename: "clip.mkv", FileCreatedAt: time.Now(), FileModifiedAt: time.Now()})
	if err != nil {
		t.Fatal(err)
	}

	cfg := media.TranscodeConfig{Policy: media.TranscodeRequired, Resolution: 720, CRF: 23, Preset: "ultrafast"}
	tr := lib.NewTranscoder(cfg)
	if ids, err := db.VideosNeedingTranscode(t.Context(), cfg.Key()); err != nil || len(ids) != 1 {
		t.Fatalf("pending before: %v %v", ids, err)
	}
	if err := tr.Process(t.Context(), a.ID); err != nil {
		t.Fatalf("Process: %v", err)
	}
	a, err = db.AssetByID(t.Context(), a.ID)
	if err != nil || a.EncodedVideoPath == nil {
		t.Fatalf("encoded path: %v %v", a.EncodedVideoPath, err)
	}
	encoded := lib.Path(*a.EncodedVideoPath)
	if _, err := os.Stat(encoded); err != nil {
		t.Fatalf("encoded file: %v", err)
	}
	if ids, err := db.VideosNeedingTranscode(t.Context(), cfg.Key()); err != nil || len(ids) != 0 {
		t.Fatalf("pending after: %v %v", ids, err)
	}

	// Disabling transcoding for this asset's container removes the stale file.
	cfg.Policy = media.TranscodeDisabled
	if err := lib.NewTranscoder(cfg).Process(t.Context(), a.ID); err != nil {
		t.Fatalf("Process disabled: %v", err)
	}
	a, _ = db.AssetByID(t.Context(), a.ID)
	if a.EncodedVideoPath != nil {
		t.Fatalf("encoded path not cleared: %v", *a.EncodedVideoPath)
	}
	if _, err := os.Stat(encoded); !os.IsNotExist(err) {
		t.Fatalf("stale encoded file: %v", err)
	}
}
