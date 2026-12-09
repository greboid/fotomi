package analysis

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"g5d.dev/fotomi/internal/library"
	"g5d.dev/fotomi/internal/ml"
	"g5d.dev/fotomi/internal/onnx"
	"g5d.dev/fotomi/internal/store"
	"g5d.dev/fotomi/internal/vips"
)

func newTestStore(t *testing.T) (*store.Store, *library.Library, *store.User) {
	t.Helper()
	dir := t.TempDir()
	s, err := store.Open(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	lib, err := library.New(s, dir, "")
	if err != nil {
		t.Fatal(err)
	}
	u, err := s.CreateUser(context.Background(), "a@example.com", "A", "", true)
	if err != nil {
		t.Fatal(err)
	}
	return s, lib, u
}

func TestIndex(t *testing.T) {
	x := newIndex()
	x.add("o", "a", []float32{1, 0})
	x.add("o", "b", []float32{0, 1})
	x.add("o", "c", []float32{0.8, 0.6})
	x.add("p", "d", []float32{1, 0})

	got := x.search("o", []float32{1, 0}, 0.5)
	if len(got) != 2 || got[0].ID != "a" || got[1].ID != "c" {
		t.Errorf("search = %+v", got)
	}
	x.remove("a")
	if got := x.search("o", []float32{1, 0}, 0); len(got) != 2 || got[0].ID != "c" {
		t.Errorf("after remove = %+v", got)
	}
	if x.get("b") == nil || x.get("a") != nil {
		t.Error("get returned the wrong entries")
	}
}

func TestCluster(t *testing.T) {
	s, lib, u := newTestStore(t)
	ctx := context.Background()

	embeddings := [][]float32{
		{1, 0, 0}, {0.95, 0.31, 0}, {0.95, 0, 0.31},
		{0, 1, 0}, {0.31, 0.95, 0}, {0, 0.95, 0.31},
		{0, 0, 1},
	}
	for i, emb := range embeddings {
		a, err := s.CreateAsset(ctx, &store.Asset{
			ID: strings.Repeat(string(rune('a'+i)), 8) + "-0000-4000-8000-000000000000", OwnerID: u.ID,
			Type: store.AssetTypeImage, OriginalPath: "x", OriginalFilename: "x.jpg", MimeType: "image/jpeg",
			Checksum: []byte{byte(i)}, SHA256: []byte{byte(i)}, FileCreatedAt: time.Unix(int64(i), 0),
			FileModifiedAt: time.Unix(int64(i), 0), LocalDateTime: time.Unix(int64(i), 0),
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := s.SetFaces(ctx, a.ID, "test", []*store.AssetFace{{
			OwnerID: u.ID, ImageWidth: 10, ImageHeight: 10, X2: 5, Y2: 5, Score: 0.9, Embedding: emb,
		}}); err != nil {
			t.Fatal(err)
		}
	}

	a := New(s, lib, Config{FaceModel: "test", FaceMaxDistance: 0.5, MinFaces: 3})
	if err := a.loadIndexes(ctx, store.AnalysisModels{Faces: "test"}); err != nil {
		t.Fatal(err)
	}
	if err := a.maintainPeople(ctx); err != nil {
		t.Fatal(err)
	}

	people, err := s.People(ctx, store.PeopleFilter{OwnerID: u.ID, MinFaces: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(people) != 2 || people[0].Faces != 3 || people[1].Faces != 3 {
		t.Fatalf("got %d people: %+v", len(people), people)
	}
	unassigned, _ := s.UnassignedFaces(ctx, u.ID)
	if len(unassigned) != 1 {
		t.Errorf("%d unassigned faces, want 1", len(unassigned))
	}
	for _, p := range people {
		if p.FaceID == nil {
			t.Errorf("person %s has no feature face", p.ID)
		}
	}
}

// Needs libvips, ONNX Runtime and FOTOMI_ML_MODELS containing clip/, faces/ and ocr/.
func TestPipeline(t *testing.T) {
	models := os.Getenv("FOTOMI_ML_MODELS")
	if models == "" {
		t.Skip("FOTOMI_ML_MODELS is not set")
	}
	if err := vips.Init(); err != nil {
		t.Skip(err)
	}
	if err := onnx.Init(os.Getenv("FOTOMI_ONNXRUNTIME")); err != nil {
		t.Skip(err)
	}
	s, lib, u := newTestStore(t)
	ctx := context.Background()

	byGroup := map[string][]string{}
	add := func(group, pattern string) {
		files, _ := filepath.Glob(filepath.Join("..", "..", "testdata", "ml", pattern))
		if len(files) == 0 {
			t.Skipf("no test images match %s", pattern)
		}
		for _, f := range files {
			in, err := os.Open(f)
			if err != nil {
				t.Fatal(err)
			}
			staged, err := lib.Stage(in)
			_ = in.Close()
			if err != nil {
				t.Fatal(err)
			}
			now := time.Now()
			asset, _, err := lib.Commit(ctx, staged, library.Upload{OwnerID: u.ID, DeviceAssetID: f, DeviceID: "test",
				Filename: filepath.Base(f), FileCreatedAt: now, FileModifiedAt: now})
			if err != nil {
				t.Logf("skipping %s: %v", f, err)
				continue
			}
			if _, err := lib.EnsureDerivatives(ctx, asset.ID); err != nil {
				t.Logf("skipping %s: %v", f, err)
				continue
			}
			byGroup[group] = append(byGroup[group], asset.ID)
		}
	}
	add("obama", "faces/obama/*")
	add("williams", "faces/williams/*")
	add("dup", "near-duplicates/c1586986/*")
	add("sign", "general/6c06f602-*")
	add("eiffel", "objects/eiffel/*")
	add("mug", "objects/mug/*")
	add("cup", "near-duplicates/7dc70e60/*-original.jpg")
	add("cup", "near-duplicates/7dc70e60/*-dup-[bhq]*")

	a := New(s, lib, Config{
		ModelDir: models, CLIPModel: "clip", FaceModel: "faces", OCRModel: "ocr", Threads: 4,
		DuplicateMaxDistance: 0.02, DuplicateMaxHashDistance: 8, FaceMaxDistance: 0.5, MinFaces: 3, MinFaceScore: 0.7,
	})
	a.load(ctx)
	if a.models() != (store.AnalysisModels{CLIP: "clip", Faces: "faces", OCR: "ocr", Hash: a.hashAlgorithm()}) {
		t.Fatalf("models did not load: %+v", a.models())
	}
	if err := a.loadIndexes(ctx, a.models()); err != nil {
		t.Fatal(err)
	}
	ids, err := s.AssetIDsNeedingAnalysis(ctx, a.models())
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		if err := a.process(ctx, id); err != nil {
			t.Fatalf("analysing %s: %v", id, err)
		}
	}
	if remaining, _ := s.AssetIDsNeedingAnalysis(ctx, a.models()); len(remaining) != 0 {
		t.Errorf("%d assets still need analysis", len(remaining))
	}
	if err := a.maintainPeople(ctx); err != nil {
		t.Fatal(err)
	}

	matches, err := a.SearchText(u.ID, "the eiffel tower")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(byGroup["eiffel"], matches[0].ID) {
		t.Errorf("top result for the eiffel tower is not an eiffel photo")
	}

	groups, err := s.DuplicateGroups(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range groups {
		var names []string
		for _, asset := range g {
			names = append(names, asset.OriginalFilename)
		}
		t.Logf("duplicate group: %v", names)
	}
	dupFound := false
	for _, g := range groups {
		if len(g) >= 3 && slices.ContainsFunc(g, func(asset *store.Asset) bool { return slices.Contains(byGroup["dup"], asset.ID) }) {
			dupFound = true
		}
	}
	if !dupFound {
		t.Error("near-duplicates were not grouped")
	}
	// CLIP alone misses most of these; the perceptual hash should group every uncropped copy.
	cupGroups := map[string]bool{}
	for id, g := range groups {
		for _, asset := range g {
			if slices.Contains(byGroup["cup"], asset.ID) {
				cupGroups[id] = true
			}
		}
	}
	if len(cupGroups) != 1 || len(groups[slices.Collect(maps.Keys(cupGroups))[0]]) < len(byGroup["cup"]) {
		t.Errorf("cup copies were not grouped together: %d groups", len(cupGroups))
	}

	found, err := s.SearchAssets(ctx, store.SearchFilter{OwnerID: u.ID, Text: "kalverstraat"}, false, 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(found) != 1 || found[0].ID != byGroup["sign"][0] {
		t.Errorf("OCR search found %d assets", len(found))
	}

	people, err := s.People(ctx, store.PeopleFilter{OwnerID: u.ID, MinFaces: 3})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"obama", "williams"} {
		best := 0
		for _, p := range people {
			n := 0
			for _, id := range byGroup[name] {
				if _, err := s.PersonFaceOnAsset(ctx, p.ID, id); err == nil {
					n++
				}
			}
			best = max(best, n)
		}
		t.Logf("%s: one person appears in %d of %d photos", name, best, len(byGroup[name]))
		if best*2 < len(byGroup[name]) {
			t.Errorf("%s was not clustered: best person covers %d of %d photos", name, best, len(byGroup[name]))
		}
	}
	for _, p := range people {
		if p.ThumbnailPath == "" {
			t.Errorf("person %s has no thumbnail", p.ID)
			continue
		}
		img, err := ml.LoadImage(lib.Path(p.ThumbnailPath))
		if err != nil || img.W != img.H {
			t.Errorf("person %s thumbnail: %v", p.ID, err)
		}
	}
	t.Logf("%d people", len(people))
}
