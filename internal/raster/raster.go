// Package raster defines the float32 image buffers shared by the decoder,
// the renderer and the encoder, plus a helper to spread row work over all
// CPU cores.
package raster

import (
	"runtime"
	"sync"
)

// Image is an interleaved RGB float32 image (3 values per pixel).
type Image struct {
	W, H int
	Pix  []float32
}

// NewImage allocates a black image.
func NewImage(w, h int) *Image {
	return &Image{W: w, H: h, Pix: make([]float32, w*h*3)}
}

// Plane is a single-channel float32 image.
type Plane struct {
	W, H int
	Pix  []float32
}

// NewPlane allocates a zero plane.
func NewPlane(w, h int) *Plane {
	return &Plane{W: w, H: h, Pix: make([]float32, w*h)}
}

// At returns the value at (x, y) with coordinates clamped to the edges.
func (p *Plane) At(x, y int) float32 {
	x = min(max(x, 0), p.W-1)
	y = min(max(y, 0), p.H-1)
	return p.Pix[y*p.W+x]
}

// Bilinear samples the plane at fractional coordinates (pixel centres at
// integer positions), clamping at the edges.
func (p *Plane) Bilinear(x, y float32) float32 {
	x = min(max(x, 0), float32(p.W-1))
	y = min(max(y, 0), float32(p.H-1))
	x0, y0 := int(x), int(y)
	x1, y1 := min(x0+1, p.W-1), min(y0+1, p.H-1)
	fx, fy := x-float32(x0), y-float32(y0)
	top := p.Pix[y0*p.W+x0]*(1-fx) + p.Pix[y0*p.W+x1]*fx
	bot := p.Pix[y1*p.W+x0]*(1-fx) + p.Pix[y1*p.W+x1]*fx
	return top*(1-fy) + bot*fy
}

// Workers is the number of goroutines used for parallel loops.
var Workers = runtime.NumCPU()

// ParallelRows calls fn on disjoint row ranges [y0, y1) covering [0, h),
// using all workers. Ranges are small enough to balance uneven rows.
func ParallelRows(h int, fn func(y0, y1 int)) {
	chunks := Workers * 4
	if chunks > h {
		chunks = h
	}
	if chunks <= 1 {
		fn(0, h)
		return
	}
	step := (h + chunks - 1) / chunks
	var wg sync.WaitGroup
	next := make(chan int, chunks)
	for y := 0; y < h; y += step {
		next <- y
	}
	close(next)
	for w := 0; w < Workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for y0 := range next {
				fn(y0, min(y0+step, h))
			}
		}()
	}
	wg.Wait()
}
