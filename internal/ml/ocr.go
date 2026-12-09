package ml

import (
	"bufio"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"g5d.dev/fotomi/internal/onnx"
)

// Box corners run clockwise from top left, as fractions of the image size.
type Text struct {
	Box       [4][2]float64
	BoxScore  float64
	Text      string
	TextScore float64
}

// OCR detects and reads text using PP-OCR models whose graphs take uint8 NHWC images, as published in
// Immich's v2 model repositories.
type OCR struct {
	detector   *onnx.Session
	recogniser *onnx.Session
	charset    []string
	// MaxResolution limits the shortest side of the detector input.
	MaxResolution int
	// MinDetectionScore is the minimum mean probability within a text box.
	MinDetectionScore float64
	// MinRecognitionScore is the minimum mean character confidence for text to be returned.
	MinRecognitionScore float64
}

const (
	recHeight     = 48
	recMinWidth   = 48
	recMaxWidth   = 1920
	dbThreshold   = 0.3
	dbUnclipRatio = 1.6
	dbMinSize     = 3
	dbMaxBoxes    = 1000
)

// LoadOCR expects detection/ and recognition/ (with charset.txt).
func LoadOCR(dir string, opts onnx.Options) (*OCR, error) {
	charset, err := readLines(filepath.Join(dir, "recognition", "charset.txt"))
	if err != nil {
		return nil, err
	}
	det, err := onnx.NewSession(filepath.Join(dir, "detection", "model.onnx"), opts)
	if err != nil {
		return nil, err
	}
	rec, err := onnx.NewSession(filepath.Join(dir, "recognition", "model.onnx"), opts)
	if err != nil {
		det.Close()
		return nil, err
	}
	if det.Inputs[0].Type != onnx.Uint8 || rec.Inputs[0].Type != onnx.Uint8 || len(rec.Outputs) != 2 {
		det.Close()
		rec.Close()
		return nil, fmt.Errorf("OCR models in %s do not take uint8 images and return CTC indices", dir)
	}
	return &OCR{
		detector:            det,
		recogniser:          rec,
		charset:             append(append([]string{""}, charset...), " "),
		MaxResolution:       736,
		MinDetectionScore:   0.5,
		MinRecognitionScore: 0.8,
	}, nil
}

func readLines(path string) ([]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var lines []string
	s := bufio.NewScanner(f)
	for s.Scan() {
		lines = append(lines, strings.TrimSuffix(s.Text(), "\r"))
	}
	return lines, s.Err()
}

func (o *OCR) Close() {
	o.detector.Close()
	o.recogniser.Close()
}

func (o *OCR) Read(img *RGB) ([]Text, error) {
	if img.W < 32 || img.H < 32 {
		return nil, nil
	}
	boxes, scores, err := o.detect(img)
	if err != nil {
		return nil, err
	}
	var texts []Text
	for i, box := range boxes {
		text, score, err := o.recognise(img, box)
		if err != nil {
			return nil, err
		}
		if score <= o.MinRecognitionScore || strings.TrimSpace(text) == "" {
			continue
		}
		t := Text{BoxScore: scores[i], Text: text, TextScore: score}
		for k := range 4 {
			t.Box[k] = [2]float64{box[k][0] / float64(img.W), box[k][1] / float64(img.H)}
		}
		texts = append(texts, t)
	}
	return texts, nil
}

func round32(v float64) int {
	return max(int(math.Round(v/32))*32, 32)
}

type quad [4][2]float64

func (o *OCR) detect(img *RGB) ([]quad, []float64, error) {
	ratio := min(float64(o.MaxResolution)/float64(min(img.W, img.H)), 1)
	h, w := round32(float64(img.H)*ratio), round32(float64(img.W)*ratio)
	resized := img.Resize(w, h, Bicubic)
	out, err := o.detector.Run(onnx.NewUint8(resized.Pix, 1, int64(h), int64(w), 3))
	if err != nil {
		return nil, nil, err
	}
	probs := out[0].Float32
	if len(probs) != w*h {
		return nil, nil, fmt.Errorf("text detector returned %d values for a %dx%d image", len(probs), w, h)
	}

	mask := make([]bool, w*h)
	for i, p := range probs {
		mask[i] = p > dbThreshold
	}
	mask = dilate(mask, w, h)

	sx, sy := float64(img.W)/float64(w), float64(img.H)/float64(h)
	var boxes []quad
	var scores []float64
	for _, region := range components(mask, w, h, dbMaxBoxes) {
		r := minAreaRect(convexHull(region))
		if min(r.w, r.h) < dbMinSize {
			continue
		}
		score := meanInside(probs, w, h, r.points())
		if score < o.MinDetectionScore {
			continue
		}
		grow := r.w * r.h * dbUnclipRatio / (r.w + r.h)
		if min(r.w, r.h)+grow < dbMinSize+2 {
			continue
		}
		r.w += grow
		r.h += grow
		pts := r.points()
		for k := range pts {
			pts[k][0] = clampF(math.Round(pts[k][0]*sx), 0, float64(img.W-1))
			pts[k][1] = clampF(math.Round(pts[k][1]*sy), 0, float64(img.H-1))
		}
		pts = orderClockwise(pts)
		if dist(pts[0], pts[1]) <= 3 || dist(pts[0], pts[3]) <= 3 {
			continue
		}
		boxes = append(boxes, pts)
		scores = append(scores, score)
	}
	order := readingOrder(boxes)
	sortedBoxes, sortedScores := make([]quad, len(order)), make([]float64, len(order))
	for i, j := range order {
		sortedBoxes[i], sortedScores[i] = boxes[j], scores[j]
	}
	return sortedBoxes, sortedScores, nil
}

func dist(a, b [2]float64) float64 {
	return math.Hypot(a[0]-b[0], a[1]-b[1])
}

// dilate grows the mask with a 2x2 kernel anchored at its centre, as OpenCV does.
func dilate(mask []bool, w, h int) []bool {
	out := make([]bool, len(mask))
	for y := range h {
		for x := range w {
			out[y*w+x] = mask[y*w+x] ||
				(x > 0 && mask[y*w+x-1]) ||
				(y > 0 && mask[(y-1)*w+x]) ||
				(x > 0 && y > 0 && mask[(y-1)*w+x-1])
		}
	}
	return out
}

// components returns 8-connected regions, up to limit.
func components(mask []bool, w, h, limit int) [][][2]float64 {
	seen := make([]bool, len(mask))
	var regions [][][2]float64
	var stack []int
	for start, on := range mask {
		if !on || seen[start] {
			continue
		}
		if len(regions) == limit {
			break
		}
		var region [][2]float64
		seen[start] = true
		stack = append(stack[:0], start)
		for len(stack) > 0 {
			i := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			x, y := i%w, i/w
			region = append(region, [2]float64{float64(x), float64(y)})
			for dy := -1; dy <= 1; dy++ {
				for dx := -1; dx <= 1; dx++ {
					nx, ny := x+dx, y+dy
					if nx < 0 || ny < 0 || nx >= w || ny >= h {
						continue
					}
					j := ny*w + nx
					if mask[j] && !seen[j] {
						seen[j] = true
						stack = append(stack, j)
					}
				}
			}
		}
		regions = append(regions, region)
	}
	return regions
}

func convexHull(points [][2]float64) [][2]float64 {
	pts := slices.Clone(points)
	slices.SortFunc(pts, func(a, b [2]float64) int {
		if a[0] != b[0] {
			return cmpF(a[0], b[0])
		}
		return cmpF(a[1], b[1])
	})
	pts = slices.Compact(pts)
	if len(pts) < 3 {
		return pts
	}
	cross := func(o, a, b [2]float64) float64 {
		return (a[0]-o[0])*(b[1]-o[1]) - (a[1]-o[1])*(b[0]-o[0])
	}
	hull := make([][2]float64, 0, 2*len(pts))
	for _, p := range pts {
		for len(hull) >= 2 && cross(hull[len(hull)-2], hull[len(hull)-1], p) <= 0 {
			hull = hull[:len(hull)-1]
		}
		hull = append(hull, p)
	}
	lower := len(hull) + 1
	for i := len(pts) - 2; i >= 0; i-- {
		for len(hull) >= lower && cross(hull[len(hull)-2], hull[len(hull)-1], pts[i]) <= 0 {
			hull = hull[:len(hull)-1]
		}
		hull = append(hull, pts[i])
	}
	return hull[:len(hull)-1]
}

func cmpF(a, b float64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

type rotatedRect struct {
	cx, cy, w, h float64
	// ux, uy is the unit direction of the width edge.
	ux, uy float64
}

func (r rotatedRect) points() quad {
	hx, hy := r.ux*r.w/2, r.uy*r.w/2
	vx, vy := -r.uy*r.h/2, r.ux*r.h/2
	return quad{
		{r.cx - hx - vx, r.cy - hy - vy},
		{r.cx + hx - vx, r.cy + hy - vy},
		{r.cx + hx + vx, r.cy + hy + vy},
		{r.cx - hx + vx, r.cy - hy + vy},
	}
}

// minAreaRect tries each hull edge's orientation.
func minAreaRect(hull [][2]float64) rotatedRect {
	if len(hull) == 0 {
		return rotatedRect{}
	}
	if len(hull) < 3 {
		a, b := hull[0], hull[len(hull)-1]
		r := rotatedRect{cx: (a[0] + b[0]) / 2, cy: (a[1] + b[1]) / 2, w: dist(a, b), ux: 1}
		if r.w > 0 {
			r.ux, r.uy = (b[0]-a[0])/r.w, (b[1]-a[1])/r.w
		}
		return r
	}
	best := rotatedRect{}
	bestArea := math.Inf(1)
	for i := range hull {
		a, b := hull[i], hull[(i+1)%len(hull)]
		l := dist(a, b)
		if l == 0 {
			continue
		}
		ux, uy := (b[0]-a[0])/l, (b[1]-a[1])/l
		minU, maxU, minV, maxV := math.Inf(1), math.Inf(-1), math.Inf(1), math.Inf(-1)
		for _, p := range hull {
			u := p[0]*ux + p[1]*uy
			v := -p[0]*uy + p[1]*ux
			minU, maxU = math.Min(minU, u), math.Max(maxU, u)
			minV, maxV = math.Min(minV, v), math.Max(maxV, v)
		}
		if area := (maxU - minU) * (maxV - minV); area < bestArea {
			bestArea = area
			cu, cv := (minU+maxU)/2, (minV+maxV)/2
			best = rotatedRect{cx: cu*ux - cv*uy, cy: cu*uy + cv*ux, w: maxU - minU, h: maxV - minV, ux: ux, uy: uy}
		}
	}
	return best
}

func meanInside(probs []float32, w, h int, q quad) float64 {
	minX, maxX, minY, maxY := q[0][0], q[0][0], q[0][1], q[0][1]
	for _, p := range q[1:] {
		minX, maxX = math.Min(minX, p[0]), math.Max(maxX, p[0])
		minY, maxY = math.Min(minY, p[1]), math.Max(maxY, p[1])
	}
	x0, x1 := max(int(math.Floor(minX)), 0), min(int(math.Ceil(maxX)), w-1)
	y0, y1 := max(int(math.Floor(minY)), 0), min(int(math.Ceil(maxY)), h-1)
	var sum float64
	var n int
	for y := y0; y <= y1; y++ {
		for x := x0; x <= x1; x++ {
			if inQuad(q, float64(x), float64(y)) {
				sum += float64(probs[y*w+x])
				n++
			}
		}
	}
	if n == 0 {
		return 0
	}
	return sum / float64(n)
}

func inQuad(q quad, x, y float64) bool {
	var pos, neg bool
	for i := range 4 {
		a, b := q[i], q[(i+1)%4]
		c := (b[0]-a[0])*(y-a[1]) - (b[1]-a[1])*(x-a[0])
		pos = pos || c > 1e-9
		neg = neg || c < -1e-9
	}
	return !(pos && neg)
}

func orderClockwise(q quad) quad {
	pts := q
	sort.SliceStable(pts[:], func(i, j int) bool { return pts[i][0] < pts[j][0] })
	left, right := [2][2]float64{pts[0], pts[1]}, [2][2]float64{pts[2], pts[3]}
	tl, bl := left[0], left[1]
	if tl[1] > bl[1] {
		tl, bl = bl, tl
	}
	tr, br := right[0], right[1]
	if tr[1] > br[1] {
		tr, br = br, tr
	}
	return quad{tl, tr, br, bl}
}

// Boxes whose tops are within 10 pixels share a line.
func readingOrder(boxes []quad) []int {
	byY := make([]int, len(boxes))
	for i := range byY {
		byY[i] = i
	}
	sort.SliceStable(byY, func(a, b int) bool { return boxes[byY[a]][0][1] < boxes[byY[b]][0][1] })
	lines := make(map[int]int, len(boxes))
	line := 0
	for i, idx := range byY {
		if i > 0 && boxes[idx][0][1]-boxes[byY[i-1]][0][1] >= 10 {
			line++
		}
		lines[idx] = line
	}
	order := slices.Clone(byY)
	sort.SliceStable(order, func(a, b int) bool {
		la, lb := lines[order[a]], lines[order[b]]
		if la != lb {
			return la < lb
		}
		return boxes[order[a]][0][0] < boxes[order[b]][0][0]
	})
	return order
}

func (o *OCR) recognise(img *RGB, box quad) (string, float64, error) {
	cw := int(math.Max(dist(box[0], box[1]), dist(box[3], box[2])))
	ch := int(math.Max(dist(box[0], box[3]), dist(box[1], box[2])))
	if cw < 1 || ch < 1 {
		return "", 0, nil
	}
	crop := perspectiveCrop(img, box, cw, ch)
	if ch*2 >= cw*3 {
		crop = crop.rotate90()
	}
	ratio := float64(crop.W) / float64(crop.H)
	width := min(recMaxWidth, max(recMinWidth, int(math.Ceil(float64(int(recHeight*ratio))*1.25))))
	resizedW := max(1, min(width, int(math.Ceil(recHeight*ratio))))
	line := crop.Resize(resizedW, recHeight, Bilinear)

	input := make([]uint8, recHeight*width*3)
	for i := range input {
		input[i] = 127
	}
	for y := range recHeight {
		copy(input[y*width*3:], line.Pix[y*resizedW*3:(y+1)*resizedW*3])
	}
	out, err := o.recogniser.Run(onnx.NewUint8(input, 1, recHeight, int64(width), 3))
	if err != nil {
		return "", 0, err
	}
	indices, confidence := out[0], out[1].Float32
	var ids []int64
	switch indices.Type {
	case onnx.Int32:
		for _, v := range indices.Int32 {
			ids = append(ids, int64(v))
		}
	case onnx.Int64:
		ids = indices.Int64
	default:
		return "", 0, fmt.Errorf("unexpected CTC index type %d", indices.Type)
	}

	var sb strings.Builder
	var total float64
	var kept int
	for t, id := range ids {
		if id == 0 || (t > 0 && ids[t-1] == id) {
			continue
		}
		if id > 0 && int(id) < len(o.charset) {
			sb.WriteString(o.charset[id])
		}
		total += float64(confidence[t])
		kept++
	}
	if kept == 0 {
		return "", 0, nil
	}
	return sb.String(), total / float64(kept), nil
}

func perspectiveCrop(img *RGB, box quad, w, h int) *RGB {
	src := quad{{0, 0}, {float64(w), 0}, {float64(w), float64(h)}, {0, float64(h)}}
	c := perspectiveCoefficients(src, box)
	out := NewRGB(w, h)
	for y := range h {
		for x := range w {
			fx, fy := float64(x)+0.5, float64(y)+0.5
			d := c[6]*fx + c[7]*fy + 1
			sx := (c[0]*fx+c[1]*fy+c[2])/d - 0.5
			sy := (c[3]*fx+c[4]*fy+c[5])/d - 0.5
			x0, y0 := int(math.Floor(sx)), int(math.Floor(sy))
			ax, ay := sx-float64(x0), sy-float64(y0)
			o := (y*w + x) * 3
			for ch := range 3 {
				v := (1-ax)*(1-ay)*img.edge(x0, y0, ch) + ax*(1-ay)*img.edge(x0+1, y0, ch) +
					(1-ax)*ay*img.edge(x0, y0+1, ch) + ax*ay*img.edge(x0+1, y0+1, ch)
				out.Pix[o+ch] = clamp8(v)
			}
		}
	}
	return out
}

func (m *RGB) edge(x, y, c int) float64 {
	x = min(max(x, 0), m.W-1)
	y = min(max(y, 0), m.H-1)
	return float64(m.Pix[(y*m.W+x)*3+c])
}

// rotate90 rotates anticlockwise.
func (m *RGB) rotate90() *RGB {
	out := NewRGB(m.H, m.W)
	for y := range m.H {
		for x := range m.W {
			nx, ny := y, m.W-1-x
			copy(out.Pix[(ny*out.W+nx)*3:(ny*out.W+nx)*3+3], m.Pix[(y*m.W+x)*3:])
		}
	}
	return out
}

func perspectiveCoefficients(src, dst quad) [8]float64 {
	var a [8][9]float64
	for i := range 4 {
		x, y, u, v := src[i][0], src[i][1], dst[i][0], dst[i][1]
		a[2*i] = [9]float64{x, y, 1, 0, 0, 0, -u * x, -u * y, u}
		a[2*i+1] = [9]float64{0, 0, 0, x, y, 1, -v * x, -v * y, v}
	}
	for col := range 8 {
		pivot := col
		for r := col + 1; r < 8; r++ {
			if math.Abs(a[r][col]) > math.Abs(a[pivot][col]) {
				pivot = r
			}
		}
		a[col], a[pivot] = a[pivot], a[col]
		if a[col][col] == 0 {
			continue
		}
		for r := range 8 {
			if r == col {
				continue
			}
			f := a[r][col] / a[col][col]
			for k := col; k < 9; k++ {
				a[r][k] -= f * a[col][k]
			}
		}
	}
	var c [8]float64
	for i := range 8 {
		if a[i][i] != 0 {
			c[i] = a[i][8] / a[i][i]
		}
	}
	return c
}
