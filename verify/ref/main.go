// ref: float64 reference HaldCLUT application (trilinear and tetrahedral),
// written independently of rawroom, and error statistics of tool outputs.
// usage: ref in.png hald.png interp out1.png [out2.png ...]
package main

import (
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
	"strconv"
	"strings"
)

func load(p string) image.Image {
	f, err := os.Open(p)
	if err != nil {
		panic(err)
	}
	defer f.Close()
	img, err := png.Decode(f)
	if err != nil {
		panic(err)
	}
	return img
}

func px(img image.Image, x, y int) [3]float64 {
	c := color.NRGBA64Model.Convert(img.At(x, y)).(color.NRGBA64)
	return [3]float64{float64(c.R) / 65535, float64(c.G) / 65535, float64(c.B) / 65535}
}

func main() {
	in, interp := load(os.Args[1]), os.Args[3]
	var N int
	var tab [][3]float64
	dmin, dmax := [3]float64{0, 0, 0}, [3]float64{1, 1, 1}
	oneD := false
	if strings.HasSuffix(os.Args[2], ".cube") {
		data, _ := os.ReadFile(os.Args[2])
		for _, line := range strings.Split(strings.ReplaceAll(string(data), "\r", "\n"), "\n") {
			f := strings.Fields(line)
			if len(f) == 0 || strings.HasPrefix(f[0], "#") || f[0] == "TITLE" {
				continue
			}
			num := func(i int) float64 { v, _ := strconv.ParseFloat(f[i], 64); return v }
			switch f[0] {
			case "LUT_3D_SIZE":
				N = int(num(1))
			case "LUT_1D_SIZE":
				N, oneD = int(num(1)), true
			case "DOMAIN_MIN":
				dmin = [3]float64{num(1), num(2), num(3)}
			case "DOMAIN_MAX":
				dmax = [3]float64{num(1), num(2), num(3)}
			default:
				tab = append(tab, [3]float64{num(0), num(1), num(2)})
			}
		}
	} else {
		hald := load(os.Args[2])
		w := hald.Bounds().Dx()
		L := int(math.Round(math.Cbrt(float64(w))))
		N = L * L
		tab = make([][3]float64, N*N*N)
		for i := range tab {
			tab[i] = px(hald, i%w, i/w)
		}
	}
	at := func(r, g, b int) [3]float64 { return tab[r+N*g+N*N*b] }
	apply := func(c [3]float64) [3]float64 {
		for k := 0; k < 3; k++ { // domain mapping and clamping (Cube spec 5.6, 7.1)
			c[k] = math.Min(math.Max((c[k]-dmin[k])/(dmax[k]-dmin[k]), 0), 1)
		}
		if oneD {
			var out [3]float64
			for k := 0; k < 3; k++ {
				s := c[k] * float64(N-1)
				i := min(int(s), N-2)
				out[k] = tab[i][k] + (tab[i+1][k]-tab[i][k])*(s-float64(i))
			}
			return out
		}
		var i0, i1 [3]int
		var f [3]float64
		for k := 0; k < 3; k++ {
			s := c[k] * float64(N-1)
			i0[k] = int(math.Floor(s))
			if i0[k] >= N-1 {
				i0[k] = N - 1
			}
			i1[k] = min(i0[k]+1, N-1)
			f[k] = s - float64(i0[k])
		}
		var out [3]float64
		if interp == "trilinear" {
			for k := 0; k < 3; k++ {
				var v float64
				for corner := 0; corner < 8; corner++ {
					wgt := 1.0
					idx := [3]int{}
					for a := 0; a < 3; a++ {
						if corner>>a&1 == 1 {
							wgt *= f[a]
							idx[a] = i1[a]
						} else {
							wgt *= 1 - f[a]
							idx[a] = i0[a]
						}
					}
					v += wgt * at(idx[0], idx[1], idx[2])[k]
				}
				out[k] = v
			}
			return out
		}
		// tetrahedral: sort fractions descending, walk the path
		order := [3]int{0, 1, 2}
		for a := 0; a < 3; a++ {
			for b := a + 1; b < 3; b++ {
				if f[order[b]] > f[order[a]] {
					order[a], order[b] = order[b], order[a]
				}
			}
		}
		cur := i0
		prev := 1.0
		for k := 0; k < 3; k++ {
			out[k] = 0
		}
		weights := []float64{}
		corners := [][3]int{cur}
		for _, a := range order {
			weights = append(weights, prev-f[a])
			prev = f[a]
			cur[a] = i1[a]
			corners = append(corners, cur)
		}
		weights = append(weights, prev)
		for j, cn := range corners {
			v := at(cn[0], cn[1], cn[2])
			for k := 0; k < 3; k++ {
				out[k] += weights[j] * v[k]
			}
		}
		return out
	}
	b := in.Bounds()
	ref := make([][3]float64, b.Dx()*b.Dy())
	for y := 0; y < b.Dy(); y++ {
		for x := 0; x < b.Dx(); x++ {
			ref[y*b.Dx()+x] = apply(px(in, x, y))
		}
	}
	for _, o := range os.Args[4:] {
		img := load(o)
		var sum, abs, maxe float64
		n := 0
		for y := 0; y < b.Dy(); y++ {
			for x := 0; x < b.Dx(); x++ {
				got := px(img, x, y)
				for k := 0; k < 3; k++ {
					e := got[k]*255 - math.Min(math.Max(ref[y*b.Dx()+x][k], 0), 1)*255
					sum += e
					abs += math.Abs(e)
					maxe = math.Max(maxe, math.Abs(e))
					n++
				}
			}
		}
		fmt.Printf("%-40s vs float64 %s: mean %+.3f  mean|e| %.3f  max %.3f levels\n", o, interp, sum/float64(n), abs/float64(n), maxe)
	}
}
