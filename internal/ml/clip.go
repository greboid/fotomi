package ml

import (
	"encoding/json"
	"fmt"
	"image"
	"math"
	"os"
	"path/filepath"

	"g5d.dev/fotomi/internal/onnx"
)

type CLIP struct {
	visual    *onnx.Session
	textual   *onnx.Session
	tokenizer *tokenizer
	size      int
	mean, std [3]float64
	textType  onnx.ElementType
}

// LoadCLIP expects an Immich-format directory with visual/ and textual/.
func LoadCLIP(dir string, opts onnx.Options) (*CLIP, error) {
	var pre struct {
		Size []int     `json:"size"`
		Mean []float64 `json:"mean"`
		Std  []float64 `json:"std"`
	}
	if err := readJSON(filepath.Join(dir, "visual", "preprocess_cfg.json"), &pre); err != nil {
		return nil, err
	}
	if len(pre.Size) == 0 || len(pre.Mean) != 3 || len(pre.Std) != 3 {
		return nil, fmt.Errorf("unexpected preprocessing config in %s", dir)
	}
	var cfg struct {
		TextCfg struct {
			ContextLength int `json:"context_length"`
		} `json:"text_cfg"`
	}
	if err := readJSON(filepath.Join(dir, "config.json"), &cfg); err != nil {
		return nil, err
	}
	if cfg.TextCfg.ContextLength == 0 {
		cfg.TextCfg.ContextLength = 77
	}
	tok, err := loadTokenizer(filepath.Join(dir, "textual", "tokenizer.json"), cfg.TextCfg.ContextLength)
	if err != nil {
		return nil, err
	}

	c := &CLIP{tokenizer: tok, size: pre.Size[0]}
	copy(c.mean[:], pre.Mean)
	copy(c.std[:], pre.Std)
	if c.visual, err = onnx.NewSession(filepath.Join(dir, "visual", "model.onnx"), opts); err != nil {
		return nil, err
	}
	if c.textual, err = onnx.NewSession(filepath.Join(dir, "textual", "model.onnx"), opts); err != nil {
		c.visual.Close()
		return nil, err
	}
	c.textType = c.textual.Inputs[0].Type
	return c, nil
}

func (c *CLIP) Close() {
	c.visual.Close()
	c.textual.Close()
}

func (c *CLIP) EncodeImage(img *RGB) ([]float32, error) {
	// Resize the shortest side to the model size, then centre crop.
	scale := float64(c.size) / float64(min(img.W, img.H))
	w, h := max(int(math.Round(float64(img.W)*scale)), c.size), max(int(math.Round(float64(img.H)*scale)), c.size)
	resized := img.Resize(w, h, Bicubic)
	left, top := int(math.Round(float64(w-c.size)/2)), int(math.Round(float64(h-c.size)/2))
	cropped := resized.Crop(image.Rect(left, top, left+c.size, top+c.size))

	input := cropped.planar(1.0/255, c.mean, c.std)
	out, err := c.visual.Run(onnx.NewFloat32(input, 1, 3, int64(c.size), int64(c.size)))
	if err != nil {
		return nil, err
	}
	return normalise(out[0].Float32), nil
}

func (c *CLIP) EncodeText(text string) ([]float32, error) {
	ids := c.tokenizer.Encode(text)
	var input onnx.Tensor
	if c.textType == onnx.Int64 {
		ids64 := make([]int64, len(ids))
		for i, id := range ids {
			ids64[i] = int64(id)
		}
		input = onnx.NewInt64(ids64, 1, int64(len(ids)))
	} else {
		input = onnx.NewInt32(ids, 1, int64(len(ids)))
	}
	out, err := c.textual.Run(input)
	if err != nil {
		return nil, err
	}
	return normalise(out[0].Float32), nil
}

func normalise(v []float32) []float32 {
	var sum float64
	for _, f := range v {
		sum += float64(f) * float64(f)
	}
	if sum == 0 {
		return v
	}
	n := float32(1 / math.Sqrt(sum))
	for i := range v {
		v[i] *= n
	}
	return v
}

// Distance is the cosine distance between normalised vectors.
func Distance(a, b []float32) float32 {
	var dot float32
	for i := range min(len(a), len(b)) {
		dot += a[i] * b[i]
	}
	return 1 - dot
}

func readJSON(path string, v any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, v); err != nil {
		return fmt.Errorf("parsing %s: %w", path, err)
	}
	return nil
}
