package ml

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"g5d.dev/fotomi/internal/onnx"
)

// modelDir skips unless FOTOMI_ML_MODELS is set. FOTOMI_ONNXRUNTIME may name the runtime library.
func modelDir(t *testing.T) string {
	t.Helper()
	dir := os.Getenv("FOTOMI_ML_MODELS")
	if dir == "" {
		t.Skip("FOTOMI_ML_MODELS is not set")
	}
	if err := onnx.Init(os.Getenv("FOTOMI_ONNXRUNTIME")); err != nil {
		t.Skip(err)
	}
	return dir
}

func testdata(t *testing.T, rel string) []string {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join("..", "..", "testdata", "ml", rel))
	if len(files) == 0 {
		t.Skipf("no test images match %s", rel)
	}
	return files
}

func load(t *testing.T, path string) *RGB {
	t.Helper()
	img, err := LoadImage(path)
	if err != nil {
		t.Fatal(err)
	}
	// Match the 1440px previews that the pipeline analyses.
	scale := min(1440/float64(img.W), 1440/float64(img.H), 1)
	return img.Resize(int(float64(img.W)*scale), int(float64(img.H)*scale), Bicubic)
}

func TestTokenizer(t *testing.T) {
	dir := modelDir(t)
	tok, err := loadTokenizer(filepath.Join(dir, "clip", "textual", "tokenizer.json"), 77)
	if err != nil {
		t.Fatal(err)
	}
	ids := tok.Encode("A photo of a  dog!")
	want := []int32{49406, 320, 1125, 539, 320, 1929, 256, 49407}
	if !slices.Equal(ids[:len(want)], want) || len(ids) != 77 || ids[76] != 49407 {
		t.Errorf("Encode = %v, want prefix %v", ids[:12], want)
	}
}

func TestCLIPSearch(t *testing.T) {
	dir := modelDir(t)
	clip, err := LoadCLIP(filepath.Join(dir, "clip"), onnx.Options{Threads: 4})
	if err != nil {
		t.Fatal(err)
	}
	defer clip.Close()

	type item struct {
		group string
		emb   []float32
	}
	var items []item
	for _, group := range []string{"eiffel", "retriever", "mug", "bicycle"} {
		for _, f := range testdata(t, "objects/"+group+"/*") {
			emb, err := clip.EncodeImage(load(t, f))
			if err != nil {
				t.Fatal(err)
			}
			items = append(items, item{group, emb})
		}
	}
	for group, query := range map[string]string{
		"eiffel": "the eiffel tower", "retriever": "a golden retriever", "mug": "a coffee mug", "bicycle": "a bike",
	} {
		q, err := clip.EncodeText(query)
		if err != nil {
			t.Fatal(err)
		}
		sort.SliceStable(items, func(i, j int) bool { return Distance(q, items[i].emb) < Distance(q, items[j].emb) })
		hits := 0
		for _, it := range items[:5] {
			if it.group == group {
				hits++
			}
		}
		t.Logf("%q: %d of top 5 are %s (best distance %.3f)", query, hits, group, Distance(q, items[0].emb))
		if hits < 4 {
			t.Errorf("%q: only %d of the top 5 results are %s", query, hits, group)
		}
	}
}

func TestNearDuplicates(t *testing.T) {
	dir := modelDir(t)
	clip, err := LoadCLIP(filepath.Join(dir, "clip"), onnx.Options{Threads: 4})
	if err != nil {
		t.Fatal(err)
	}
	defer clip.Close()

	originals := testdata(t, "near-duplicates/*/*-original.*")
	var dups []float32
	for _, orig := range originals {
		o, err := clip.EncodeImage(load(t, orig))
		if err != nil {
			t.Fatal(err)
		}
		variants, _ := filepath.Glob(filepath.Join(filepath.Dir(orig), "*-dup-*"))
		for _, v := range variants {
			e, err := clip.EncodeImage(load(t, v))
			if err != nil {
				t.Fatal(err)
			}
			d := Distance(o, e)
			t.Logf("%s: %.4f", filepath.Base(v), d)
			dups = append(dups, d)
		}
	}
	// Photos sharing a title are bursts of the same scene, so only the first of each title is used.
	titles := attributionTitles(t)
	seen := map[string]bool{}
	var others [][]float32
	for _, f := range testdata(t, "general/*") {
		title := titles[filepath.Base(f)]
		if title != "" && seen[title] {
			continue
		}
		seen[title] = true
		img, err := LoadImage(f)
		if err != nil {
			continue
		}
		e, err := clip.EncodeImage(img)
		if err != nil {
			t.Fatal(err)
		}
		others = append(others, e)
	}
	minOther := float32(2)
	for i := range others {
		for j := i + 1; j < len(others); j++ {
			minOther = min(minOther, Distance(others[i], others[j]))
		}
	}
	// Heavy crops can drift further than a burst of similar shots, so only the typical variant is checked.
	slices.Sort(dups)
	median := dups[len(dups)/2]
	t.Logf("median variant distance %.4f, smallest unrelated distance %.4f", median, minOther)
	if minOther <= median {
		t.Errorf("unrelated photos are closer (%.4f) than the median near-duplicate (%.4f)", minOther, median)
	}
}

func attributionTitles(t *testing.T) map[string]string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "testdata", "ml", "attribution.jsonl"))
	if err != nil {
		t.Skip(err)
	}
	titles := map[string]string{}
	for line := range strings.SplitSeq(string(data), "\n") {
		var a struct {
			Path  string `json:"path"`
			Title string `json:"title"`
		}
		if json.Unmarshal([]byte(line), &a) == nil {
			titles[filepath.Base(a.Path)] = a.Title
		}
	}
	return titles
}

func TestFaces(t *testing.T) {
	dir := modelDir(t)
	faces, err := LoadFaces(filepath.Join(dir, "faces"), onnx.Options{Threads: 4})
	if err != nil {
		t.Fatal(err)
	}
	defer faces.Close()

	// Group shots contain other people, so an image counts as recognised if any of its faces is within the
	// clustering distance of a face in another image of the same person.
	const maxDistance = 0.5
	for _, name := range []string{"obama", "michelle", "biden", "williams"} {
		var images [][]Face
		for _, f := range testdata(t, "faces/"+name+"/*") {
			found, err := faces.Detect(load(t, f))
			if err != nil {
				t.Fatal(err)
			}
			images = append(images, found)
		}
		linked := 0
		for i, a := range images {
			if slices.ContainsFunc(a, func(fa Face) bool {
				for j, b := range images {
					if i != j && slices.ContainsFunc(b, func(fb Face) bool { return Distance(fa.Embedding, fb.Embedding) < maxDistance }) {
						return true
					}
				}
				return false
			}) {
				linked++
			}
		}
		t.Logf("%s: %d of %d images linked", name, linked, len(images))
		if linked*2 < len(images) {
			t.Errorf("%s: only %d of %d images share a face with another", name, linked, len(images))
		}
	}

	var portraits [][]float32
	for _, f := range []string{"obama/c16355935.jpg", "biden/c1471908.jpg", "michelle/c24762728.jpg"} {
		found, err := faces.Detect(load(t, filepath.Join("..", "..", "testdata", "ml", "faces", f)))
		if err != nil || len(found) != 1 {
			t.Skipf("%s: %d faces, %v", f, len(found), err)
		}
		portraits = append(portraits, found[0].Embedding)
	}
	for i := range portraits {
		for j := i + 1; j < len(portraits); j++ {
			if d := Distance(portraits[i], portraits[j]); d < maxDistance {
				t.Errorf("portraits %d and %d of different people are %.3f apart", i, j, d)
			}
		}
	}
}

func TestOCR(t *testing.T) {
	dir := modelDir(t)
	ocr, err := LoadOCR(filepath.Join(dir, "ocr"), onnx.Options{Threads: 4})
	if err != nil {
		t.Fatal(err)
	}
	defer ocr.Close()
	total := 0
	for _, f := range testdata(t, "general/*") {
		img, err := LoadImage(f)
		if err != nil {
			continue
		}
		texts, err := ocr.Read(img)
		if err != nil {
			t.Fatal(err)
		}
		total += len(texts)
		for _, tx := range texts {
			if tx.Box[0][0] < 0 || tx.Box[2][0] > 1 || tx.Box[2][1] > 1 {
				t.Errorf("%s: box out of range: %v", f, tx.Box)
			}
		}
		if len(texts) > 0 && testing.Verbose() {
			var s []string
			for _, tx := range texts {
				s = append(s, tx.Text)
			}
			t.Logf("%s: %q", filepath.Base(f), s)
		}
	}
	if total == 0 {
		t.Error("no text found in any image")
	}
}
