package ml

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func synthetic(w, h int, f func(x, y float64) (r, g, b float64)) *RGB {
	img := NewRGB(w, h)
	for y := range h {
		for x := range w {
			r, g, b := f(float64(x)/float64(w), float64(y)/float64(h))
			p := img.Pix[(y*w+x)*3:]
			p[0], p[1], p[2] = clamp8(r), clamp8(g), clamp8(b)
		}
	}
	return img
}

func TestPerceptualHashSynthetic(t *testing.T) {
	scene := func(brightness float64) func(x, y float64) (float64, float64, float64) {
		return func(x, y float64) (float64, float64, float64) {
			v := 60 + 120*x*y
			if (x-0.3)*(x-0.3)+(y-0.6)*(y-0.6) < 0.04 {
				v = 230
			}
			v *= brightness
			return v, v * 0.9, v * 0.7
		}
	}
	original := PerceptualHash(synthetic(640, 480, scene(1)))
	if d := HashDistance(original, PerceptualHash(synthetic(320, 240, scene(1)))); d > 4 {
		t.Errorf("resized copy differs by %d bits", d)
	}
	if d := HashDistance(original, PerceptualHash(synthetic(640, 480, scene(1.1)))); d > 4 {
		t.Errorf("brightened copy differs by %d bits", d)
	}
	stripes := synthetic(640, 480, func(x, _ float64) (float64, float64, float64) {
		v := 255 * float64(int(x*12)%2)
		return v, v, v
	})
	if d := HashDistance(original, PerceptualHash(stripes)); d < 16 {
		t.Errorf("unrelated image differs by only %d bits", d)
	}
}

// Uses the ML test set, which needs no models.
func TestPerceptualHashNearDuplicates(t *testing.T) {
	const maxBits = 8
	root := filepath.Join("..", "..", "testdata", "ml")
	attribution, err := os.ReadFile(filepath.Join(root, "attribution.jsonl"))
	if err != nil {
		t.Skip("no ML test set")
	}
	// Images with the same title or source are copies of one photo, so are not counted as unrelated.
	group := map[string]string{}
	for line := range strings.Lines(string(attribution)) {
		var a struct {
			Path        string `json:"path"`
			Title       string `json:"title"`
			DerivedFrom string `json:"derived_from"`
		}
		if json.Unmarshal([]byte(line), &a) == nil {
			group[a.Path] = a.Title
			if a.DerivedFrom != "" {
				group[a.Path] = "derived:" + filepath.Base(filepath.Dir(a.Path))
			}
		}
	}

	type entry struct {
		path, group string
		hash        uint64
	}
	var entries []entry
	for _, pattern := range []string{"near-duplicates/*/*", "general/*", "objects/*/*", "faces/*/*"} {
		for _, f := range testdata(t, pattern) {
			img, err := LoadImage(f)
			if err != nil {
				continue
			}
			rel, _ := filepath.Rel(root, f)
			g := group[filepath.ToSlash(rel)]
			// Near-duplicate sets are named after the first 8 characters of the source image's name.
			if prefix := filepath.Base(f)[:min(8, len(filepath.Base(f)))]; prefix != "" {
				if _, err := os.Stat(filepath.Join(root, "near-duplicates", prefix)); err == nil {
					g = "derived:" + prefix
				}
			}
			entries = append(entries, entry{rel, g, PerceptualHash(img)})
		}
	}

	originals := map[string]uint64{}
	for _, e := range entries {
		if strings.Contains(e.path, "-original.") {
			originals[e.group] = e.hash
		}
	}
	for _, e := range entries {
		orig, ok := originals[e.group]
		if !ok || strings.Contains(e.path, "-original.") {
			continue
		}
		d := HashDistance(orig, e.hash)
		t.Logf("%s: %d bits", e.path, d)
		if !strings.Contains(e.path, "-crop.") && d > maxBits {
			t.Errorf("%s differs from its original by %d bits", e.path, d)
		}
	}

	closest := 64
	for i, a := range entries {
		for _, b := range entries[i+1:] {
			if a.group == b.group && a.group != "" {
				continue
			}
			d := HashDistance(a.hash, b.hash)
			closest = min(closest, d)
			if d <= maxBits {
				t.Errorf("unrelated images %s and %s differ by only %d bits", a.path, b.path, d)
			}
		}
	}
	t.Logf("closest unrelated pair: %d bits", closest)
}
