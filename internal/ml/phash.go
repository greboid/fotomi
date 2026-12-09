package ml

import (
	"math"
	"math/bits"
	"slices"
)

const (
	phashSize = 32
	phashLow  = 8
)

// phashCos holds the DCT-II basis for the low frequencies kept by PerceptualHash.
var phashCos = func() [phashLow][phashSize]float64 {
	var c [phashLow][phashSize]float64
	for u := range phashLow {
		for x := range phashSize {
			c[u][x] = math.Cos(float64(2*x+1) * float64(u) * math.Pi / (2 * phashSize))
		}
	}
	return c
}()

func PerceptualHash(img *RGB) uint64 {
	small := img.Resize(phashSize, phashSize, Bilinear)
	var grey [phashSize][phashSize]float64
	for y := range phashSize {
		for x := range phashSize {
			p := small.Pix[(y*phashSize+x)*3:]
			grey[y][x] = 0.299*float64(p[0]) + 0.587*float64(p[1]) + 0.114*float64(p[2])
		}
	}
	var rows [phashSize][phashLow]float64
	for y := range phashSize {
		for u := range phashLow {
			for x := range phashSize {
				rows[y][u] += grey[y][x] * phashCos[u][x]
			}
		}
	}
	var coeffs [phashLow * phashLow]float64
	for v := range phashLow {
		for u := range phashLow {
			for y := range phashSize {
				coeffs[v*phashLow+u] += rows[y][u] * phashCos[v][y]
			}
		}
	}
	// The DC term only reflects overall brightness, so it is left out of the median.
	sorted := slices.Clone(coeffs[1:])
	slices.Sort(sorted)
	median := (sorted[len(sorted)/2-1] + sorted[len(sorted)/2]) / 2
	var h uint64
	for i, c := range coeffs {
		if c > median {
			h |= 1 << i
		}
	}
	return h
}

func HashDistance(a, b uint64) int {
	return bits.OnesCount64(a ^ b)
}
