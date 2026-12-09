package analysis

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/jpeg"
	"testing"
	"time"

	"g5d.dev/fotomi/internal/library"
	"g5d.dev/fotomi/internal/vips"
)

func sceneJPEG(t *testing.T, w, h int, stripes bool) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			fx, fy := float64(x)/float64(w), float64(y)/float64(h)
			v := 60 + 120*fx*fy
			if (fx-0.3)*(fx-0.3)+(fy-0.6)*(fy-0.6) < 0.04 {
				v = 230
			}
			if stripes {
				v = 255 * float64(int(fx*12)%2)
			}
			img.Set(x, y, color.RGBA{uint8(v), uint8(v * 0.9), uint8(v * 0.7), 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// No models are loaded, so only the perceptual hash is used.
func TestPerceptualHashDuplicates(t *testing.T) {
	if err := vips.Init(); err != nil {
		t.Skip(err)
	}
	s, lib, u := newTestStore(t)
	ctx := context.Background()
	upload := func(name string, data []byte) string {
		staged, err := lib.Stage(bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		now := time.Now()
		asset, _, err := lib.Commit(ctx, staged, library.Upload{OwnerID: u.ID, DeviceAssetID: name, DeviceID: "test",
			Filename: name, FileCreatedAt: now, FileModifiedAt: now})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := lib.EnsureDerivatives(ctx, asset.ID); err != nil {
			t.Fatal(err)
		}
		return asset.ID
	}
	original := upload("original.jpg", sceneJPEG(t, 800, 600, false))
	half := upload("half.jpg", sceneJPEG(t, 400, 300, false))
	other := upload("other.jpg", sceneJPEG(t, 800, 600, true))

	a := New(s, lib, Config{DuplicateMaxHashDistance: 8})
	if !a.Features().Duplicates {
		t.Fatal("duplicate detection is not enabled")
	}
	models := a.models()
	if err := a.loadIndexes(ctx, models); err != nil {
		t.Fatal(err)
	}
	ids, err := s.AssetIDsNeedingAnalysis(ctx, models)
	if err != nil || len(ids) != 3 {
		t.Fatalf("assets needing analysis: %v %v", ids, err)
	}
	for _, id := range ids {
		if err := a.process(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := s.CountAssetsNeedingAnalysis(ctx, u.ID, models); err != nil || n != 0 {
		t.Fatalf("assets still needing analysis: %d %v", n, err)
	}

	groups, err := s.DuplicateGroups(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(groups) != 1 {
		t.Fatalf("got %d duplicate groups, want 1", len(groups))
	}
	for _, g := range groups {
		got := map[string]bool{}
		for _, asset := range g {
			got[asset.ID] = true
		}
		if len(g) != 2 || !got[original] || !got[half] || got[other] {
			t.Errorf("unexpected duplicate group: %v", got)
		}
	}

	// Hashes are reloaded from the store on restart.
	b := New(s, lib, Config{DuplicateMaxHashDistance: 8})
	if err := b.loadIndexes(ctx, b.models()); err != nil {
		t.Fatal(err)
	}
	if _, ok := b.hashes.get(original); !ok {
		t.Error("stored hash was not loaded")
	}
}
