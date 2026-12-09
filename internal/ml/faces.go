package ml

import (
	"fmt"
	"math"
	"path/filepath"
	"slices"

	"g5d.dev/fotomi/internal/onnx"
)

// Face coordinates are in image pixels.
type Face struct {
	X1, Y1, X2, Y2 float64
	Score          float64
	Landmarks      [5][2]float64
	Embedding      []float32
}

// Faces detects faces with SCRFD and embeds them with ArcFace, as in InsightFace's model packs.
type Faces struct {
	detector   *onnx.Session
	recogniser *onnx.Session
	inputSize  int
	MinScore   float64
}

// LoadFaces expects an Immich-format directory with detection/ and recognition/.
func LoadFaces(dir string, opts onnx.Options) (*Faces, error) {
	det, err := onnx.NewSession(filepath.Join(dir, "detection", "model.onnx"), opts)
	if err != nil {
		return nil, err
	}
	if len(det.Outputs) != 9 {
		det.Close()
		return nil, fmt.Errorf("face detector has %d outputs, expected 9 (SCRFD with landmarks)", len(det.Outputs))
	}
	rec, err := onnx.NewSession(filepath.Join(dir, "recognition", "model.onnx"), opts)
	if err != nil {
		det.Close()
		return nil, err
	}
	return &Faces{detector: det, recogniser: rec, inputSize: 640, MinScore: 0.7}, nil
}

func (f *Faces) Close() {
	f.detector.Close()
	f.recogniser.Close()
}

func (f *Faces) Detect(img *RGB) ([]Face, error) {
	faces, err := f.detect(img)
	if err != nil {
		return nil, err
	}
	for i := range faces {
		emb, err := f.embed(img, &faces[i])
		if err != nil {
			return nil, err
		}
		faces[i].Embedding = emb
	}
	return faces, nil
}

func (f *Faces) detect(img *RGB) ([]Face, error) {
	size := f.inputSize
	scale := min(float64(size)/float64(img.W), float64(size)/float64(img.H))
	w, h := max(int(float64(img.W)*scale), 1), max(int(float64(img.H)*scale), 1)
	canvas := NewRGB(size, size)
	canvas.Paste(img.Resize(w, h, Bilinear), 0, 0)
	input := canvas.planar(1, [3]float64{127.5, 127.5, 127.5}, [3]float64{128, 128, 128})

	out, err := f.detector.Run(onnx.NewFloat32(input, 1, 3, int64(size), int64(size)))
	if err != nil {
		return nil, err
	}

	var faces []Face
	for level, stride := range []int{8, 16, 32} {
		scores, boxes, kps := out[level].Float32, out[level+3].Float32, out[level+6].Float32
		grid := size / stride
		anchors := len(scores) / (grid * grid)
		for i, score := range scores {
			if float64(score) < f.MinScore {
				continue
			}
			cell := i / anchors
			cx, cy := float64(cell%grid*stride), float64(cell/grid*stride)
			s := float64(stride)
			face := Face{
				X1:    (cx - float64(boxes[i*4])*s) / scale,
				Y1:    (cy - float64(boxes[i*4+1])*s) / scale,
				X2:    (cx + float64(boxes[i*4+2])*s) / scale,
				Y2:    (cy + float64(boxes[i*4+3])*s) / scale,
				Score: float64(score),
			}
			for k := range 5 {
				face.Landmarks[k] = [2]float64{
					(cx + float64(kps[i*10+k*2])*s) / scale,
					(cy + float64(kps[i*10+k*2+1])*s) / scale,
				}
			}
			faces = append(faces, face)
		}
	}
	faces = nms(faces, 0.4)
	for i := range faces {
		faces[i].X1 = clampF(faces[i].X1, 0, float64(img.W))
		faces[i].Y1 = clampF(faces[i].Y1, 0, float64(img.H))
		faces[i].X2 = clampF(faces[i].X2, 0, float64(img.W))
		faces[i].Y2 = clampF(faces[i].Y2, 0, float64(img.H))
	}
	return faces, nil
}

func clampF(v, lo, hi float64) float64 {
	return math.Max(lo, math.Min(hi, v))
}

func nms(faces []Face, threshold float64) []Face {
	slices.SortFunc(faces, func(a, b Face) int {
		switch {
		case a.Score > b.Score:
			return -1
		case a.Score < b.Score:
			return 1
		}
		return 0
	})
	var kept []Face
	for _, f := range faces {
		if !slices.ContainsFunc(kept, func(k Face) bool { return iou(f, k) > threshold }) {
			kept = append(kept, f)
		}
	}
	return kept
}

func iou(a, b Face) float64 {
	area := func(f Face) float64 { return math.Max(0, f.X2-f.X1+1) * math.Max(0, f.Y2-f.Y1+1) }
	ix := math.Max(0, math.Min(a.X2, b.X2)-math.Max(a.X1, b.X1)+1)
	iy := math.Max(0, math.Min(a.Y2, b.Y2)-math.Max(a.Y1, b.Y1)+1)
	inter := ix * iy
	return inter / (area(a) + area(b) - inter)
}

// arcfaceTemplate is where ArcFace expects the eyes, nose and mouth corners in a 112x112 crop.
var arcfaceTemplate = [5][2]float64{
	{38.2946, 51.6963}, {73.5318, 51.5014}, {56.0252, 71.7366}, {41.5493, 92.3655}, {70.7299, 92.2041},
}

func (f *Faces) embed(img *RGB, face *Face) ([]float32, error) {
	aligned := img.Warp(similarity(face.Landmarks, arcfaceTemplate), 112, 112)
	input := aligned.planar(1, [3]float64{127.5, 127.5, 127.5}, [3]float64{127.5, 127.5, 127.5})
	out, err := f.recogniser.Run(onnx.NewFloat32(input, 1, 3, 112, 112))
	if err != nil {
		return nil, err
	}
	return normalise(out[0].Float32), nil
}

// similarity returns the least-squares similarity transform (rotation, uniform scale, translation) mapping
// src onto dst.
func similarity(src, dst [5][2]float64) Affine {
	var sx, sy, dx, dy float64
	for i := range 5 {
		sx += src[i][0]
		sy += src[i][1]
		dx += dst[i][0]
		dy += dst[i][1]
	}
	sx, sy, dx, dy = sx/5, sy/5, dx/5, dy/5
	var num1, num2, den float64
	for i := range 5 {
		px, py := src[i][0]-sx, src[i][1]-sy
		qx, qy := dst[i][0]-dx, dst[i][1]-dy
		num1 += px*qx + py*qy
		num2 += px*qy - py*qx
		den += px*px + py*py
	}
	if den == 0 {
		return Affine{A: 1, E: 1}
	}
	a, b := num1/den, num2/den
	return Affine{A: a, B: -b, C: dx - (a*sx - b*sy), D: b, E: a, F: dy - (b*sx + a*sy)}
}
