// Generates synthetic test charts for LUT verification.
package main

import (
	"image"
	"image/color"
	"image/png"
	"math"
	"math/rand"
	"os"
	"path/filepath"
)

func save(dir, name string, img image.Image) {
	f, _ := os.Create(filepath.Join(dir, name))
	png.Encode(f, img)
	f.Close()
}

func main() {
	dir := os.Args[1]
	// 1. Lattice: every combination of 52 levels (0,5,...,255) = 140608 colours.
	lat := image.NewRGBA(image.Rect(0, 0, 512, 275))
	i := 0
	for b := 0; b < 52; b++ {
		for g := 0; g < 52; g++ {
			for r := 0; r < 52; r++ {
				lat.Set(i%512, i/512, color.RGBA{uint8(r * 5), uint8(g * 5), uint8(b * 5), 255})
				i++
			}
		}
	}
	for ; i < 512*275; i++ {
		lat.Set(i%512, i/512, color.RGBA{128, 128, 128, 255})
	}
	save(dir, "chart_lattice.png", lat)
	// 2. Ramps: hue across, value/saturation down, plus grey ramp rows.
	rp := image.NewRGBA(image.Rect(0, 0, 1024, 512))
	for y := 0; y < 512; y++ {
		for x := 0; x < 1024; x++ {
			h := float64(x) / 1024 * 6
			v := 1 - float64(y%256)/255
			s := 1.0
			if y >= 256 {
				s, v = float64(y-256)/255, 0.85
			}
			if y >= 480 {
				s, v = 0, float64(x)/1023
			}
			c := v * s
			xx := c * (1 - math.Abs(math.Mod(h, 2)-1))
			var r, g, b float64
			switch int(h) {
			case 0:
				r, g = c, xx
			case 1:
				r, g = xx, c
			case 2:
				g, b = c, xx
			case 3:
				g, b = xx, c
			case 4:
				r, b = xx, c
			default:
				r, b = c, xx
			}
			m := v - c
			q := func(f float64) uint8 { return uint8(math.Round((f + m) * 255)) }
			rp.Set(x, y, color.RGBA{q(r), q(g), q(b), 255})
		}
	}
	save(dir, "chart_ramps.png", rp)
	// 3. Random colours.
	rnd := rand.New(rand.NewSource(1))
	rd := image.NewRGBA(image.Rect(0, 0, 512, 512))
	for j := 0; j < len(rd.Pix); j += 4 {
		rd.Pix[j], rd.Pix[j+1], rd.Pix[j+2], rd.Pix[j+3] = uint8(rnd.Intn(256)), uint8(rnd.Intn(256)), uint8(rnd.Intn(256)), 255
	}
	save(dir, "chart_random.png", rd)
}
