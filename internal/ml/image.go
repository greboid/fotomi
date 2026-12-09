package ml

import (
	"fmt"
	"image"
	"image/draw"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"math"
	"os"
)

// RGB rows are packed without padding.
type RGB struct {
	W, H int
	Pix  []uint8
}

func NewRGB(w, h int) *RGB {
	return &RGB{W: w, H: h, Pix: make([]uint8, w*h*3)}
}

func LoadImage(path string) (*RGB, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return DecodeImage(f)
}

func DecodeImage(r io.Reader) (*RGB, error) {
	img, _, err := image.Decode(r)
	if err != nil {
		return nil, fmt.Errorf("decoding image: %w", err)
	}
	return FromImage(img), nil
}

// FromImage composites transparency onto black.
func FromImage(img image.Image) *RGB {
	b := img.Bounds()
	out := NewRGB(b.Dx(), b.Dy())
	switch src := img.(type) {
	case *image.YCbCr:
		for y := range out.H {
			for x := range out.W {
				c := src.YCbCrAt(b.Min.X+x, b.Min.Y+y)
				r, g, bl := ycbcrToRGB(c.Y, c.Cb, c.Cr)
				i := (y*out.W + x) * 3
				out.Pix[i], out.Pix[i+1], out.Pix[i+2] = r, g, bl
			}
		}
	default:
		rgba := image.NewRGBA(image.Rect(0, 0, out.W, out.H))
		draw.Draw(rgba, rgba.Bounds(), img, b.Min, draw.Src)
		for i := range out.W * out.H {
			out.Pix[i*3] = rgba.Pix[i*4]
			out.Pix[i*3+1] = rgba.Pix[i*4+1]
			out.Pix[i*3+2] = rgba.Pix[i*4+2]
		}
	}
	return out
}

func ycbcrToRGB(y, cb, cr uint8) (uint8, uint8, uint8) {
	yy := int32(y) * 0x10101
	cb1 := int32(cb) - 128
	cr1 := int32(cr) - 128
	r := clampShift(yy + 91881*cr1)
	g := clampShift(yy - 22554*cb1 - 46802*cr1)
	b := clampShift(yy + 116130*cb1)
	return r, g, b
}

func clampShift(v int32) uint8 {
	if uint32(v)&0xff000000 == 0 {
		return uint8(v >> 16)
	}
	if v < 0 {
		return 0
	}
	return 255
}

func (m *RGB) Image() *image.RGBA {
	out := image.NewRGBA(image.Rect(0, 0, m.W, m.H))
	for i := range m.W * m.H {
		out.Pix[i*4] = m.Pix[i*3]
		out.Pix[i*4+1] = m.Pix[i*3+1]
		out.Pix[i*4+2] = m.Pix[i*3+2]
		out.Pix[i*4+3] = 255
	}
	return out
}

// Crop clips r to the image bounds.
func (m *RGB) Crop(r image.Rectangle) *RGB {
	r = r.Intersect(image.Rect(0, 0, m.W, m.H))
	out := NewRGB(r.Dx(), r.Dy())
	for y := range out.H {
		copy(out.Pix[y*out.W*3:(y+1)*out.W*3], m.Pix[((r.Min.Y+y)*m.W+r.Min.X)*3:])
	}
	return out
}

// Paste clips to m's bounds.
func (m *RGB) Paste(src *RGB, x, y int) {
	for sy := range src.H {
		dy := y + sy
		if dy < 0 || dy >= m.H {
			continue
		}
		for sx := range src.W {
			dx := x + sx
			if dx < 0 || dx >= m.W {
				continue
			}
			copy(m.Pix[(dy*m.W+dx)*3:(dy*m.W+dx)*3+3], src.Pix[(sy*src.W+sx)*3:])
		}
	}
}

type Filter struct {
	support float64
	kernel  func(float64) float64
}

var (
	Bilinear = Filter{support: 1, kernel: func(x float64) float64 {
		x = math.Abs(x)
		if x < 1 {
			return 1 - x
		}
		return 0
	}}
	// Bicubic matches Pillow's BICUBIC (a = -0.5).
	Bicubic = Filter{support: 2, kernel: func(x float64) float64 {
		const a = -0.5
		x = math.Abs(x)
		switch {
		case x < 1:
			return ((a+2)*x-(a+3))*x*x + 1
		case x < 2:
			return (((x-5)*x+8)*x - 4) * a
		}
		return 0
	}}
)

// Resize widens the filter when shrinking, as Pillow does.
func (m *RGB) Resize(w, h int, f Filter) *RGB {
	if w == m.W && h == m.H {
		return &RGB{W: w, H: h, Pix: append([]uint8(nil), m.Pix...)}
	}
	tmp := resample(m.Pix, m.W, m.H, w, f, true)
	return &RGB{W: w, H: h, Pix: resample(tmp, w, m.H, h, f, false)}
}

type contribution struct {
	start   int
	weights []float64
}

func contributions(in, out int, f Filter) []contribution {
	scale := float64(in) / float64(out)
	support := f.support
	filterScale := 1.0
	if scale > 1 {
		filterScale = scale
		support *= scale
	}
	cs := make([]contribution, out)
	for i := range out {
		center := (float64(i) + 0.5) * scale
		lo := max(int(center-support+0.5), 0)
		hi := min(int(center+support+0.5), in)
		ws := make([]float64, hi-lo)
		total := 0.0
		for j := range ws {
			ws[j] = f.kernel((float64(lo+j) - center + 0.5) / filterScale)
			total += ws[j]
		}
		if total != 0 {
			for j := range ws {
				ws[j] /= total
			}
		}
		cs[i] = contribution{start: lo, weights: ws}
	}
	return cs
}

func resample(pix []uint8, inW, inH, out int, f Filter, horizontal bool) []uint8 {
	if horizontal {
		cs := contributions(inW, out, f)
		dst := make([]uint8, out*inH*3)
		for y := range inH {
			row := pix[y*inW*3:]
			for x, c := range cs {
				var r, g, b float64
				for k, w := range c.weights {
					p := (c.start + k) * 3
					r += float64(row[p]) * w
					g += float64(row[p+1]) * w
					b += float64(row[p+2]) * w
				}
				o := (y*out + x) * 3
				dst[o], dst[o+1], dst[o+2] = clamp8(r), clamp8(g), clamp8(b)
			}
		}
		return dst
	}
	cs := contributions(inH, out, f)
	dst := make([]uint8, inW*out*3)
	for y, c := range cs {
		for x := range inW {
			var r, g, b float64
			for k, w := range c.weights {
				p := ((c.start+k)*inW + x) * 3
				r += float64(pix[p]) * w
				g += float64(pix[p+1]) * w
				b += float64(pix[p+2]) * w
			}
			o := (y*inW + x) * 3
			dst[o], dst[o+1], dst[o+2] = clamp8(r), clamp8(g), clamp8(b)
		}
	}
	return dst
}

func clamp8(v float64) uint8 {
	v = math.Round(v)
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return uint8(v)
}

// Affine is a 2x3 affine transform mapping (x, y) to (A*x + B*y + C, D*x + E*y + F).
type Affine struct {
	A, B, C, D, E, F float64
}

func (t Affine) Apply(x, y float64) (float64, float64) {
	return t.A*x + t.B*y + t.C, t.D*x + t.E*y + t.F
}

func (t Affine) Invert() Affine {
	det := t.A*t.E - t.B*t.D
	a, b, d, e := t.E/det, -t.B/det, -t.D/det, t.A/det
	return Affine{A: a, B: b, C: -(a*t.C + b*t.F), D: d, E: e, F: -(d*t.C + e*t.F)}
}

// Warp renders a w x h image where each output pixel p takes the bilinearly sampled source pixel at
// t.Invert().Apply(p). Pixels outside the source are black.
func (m *RGB) Warp(t Affine, w, h int) *RGB {
	inv := t.Invert()
	out := NewRGB(w, h)
	for y := range h {
		for x := range w {
			sx, sy := inv.Apply(float64(x), float64(y))
			o := (y*w + x) * 3
			m.bilinear(sx, sy, false, out.Pix[o:o+3])
		}
	}
	return out
}

// bilinear writes the RGB value at (sx, sy) to dst. Samples outside the image are black, or the
// nearest edge pixel if clampEdges is set.
func (m *RGB) bilinear(sx, sy float64, clampEdges bool, dst []uint8) {
	x0, y0 := int(math.Floor(sx)), int(math.Floor(sy))
	fx, fy := sx-float64(x0), sy-float64(y0)
	for c := range 3 {
		v := (1-fx)*(1-fy)*m.sample(x0, y0, c, clampEdges) + fx*(1-fy)*m.sample(x0+1, y0, c, clampEdges) +
			(1-fx)*fy*m.sample(x0, y0+1, c, clampEdges) + fx*fy*m.sample(x0+1, y0+1, c, clampEdges)
		dst[c] = clamp8(v)
	}
}

func (m *RGB) sample(x, y, c int, clampEdges bool) float64 {
	if clampEdges {
		x = min(max(x, 0), m.W-1)
		y = min(max(y, 0), m.H-1)
	} else if x < 0 || y < 0 || x >= m.W || y >= m.H {
		return 0
	}
	return float64(m.Pix[(y*m.W+x)*3+c])
}

// planar returns a 1x3xHxW tensor of (v/255 - mean) / std.
func (m *RGB) planar(scale float64, mean, std [3]float64) []float32 {
	n := m.W * m.H
	out := make([]float32, 3*n)
	for i := range n {
		for c := range 3 {
			out[c*n+i] = float32((float64(m.Pix[i*3+c])*scale - mean[c]) / std[c])
		}
	}
	return out
}
