package develop

import (
	"encoding/binary"
	"image"
	"math"
	"testing"

	"github.com/lostsh/pixclia/internal/raw"
)

// opList builds a big-endian DNG opcode list.
func opList(ops ...[]byte) []byte {
	be := binary.BigEndian
	b := be.AppendUint32(nil, uint32(len(ops)))
	for _, o := range ops {
		id, par := o[:4], o[4:]
		b = append(b, id...)
		b = be.AppendUint32(b, 0x01030000)
		b = be.AppendUint32(b, 1) // optional
		b = be.AppendUint32(b, uint32(len(par)))
		b = append(b, par...)
	}
	return b
}

func opBytes(id uint32, u32s []uint32, f64s []float64) []byte {
	be := binary.BigEndian
	b := be.AppendUint32(nil, id)
	for _, v := range u32s {
		b = be.AppendUint32(b, v)
	}
	for _, v := range f64s {
		b = be.AppendUint64(b, math.Float64bits(v))
	}
	return b
}

func flatLinear(w, h int, v uint16) *raw.Image {
	im := &raw.Image{W: w, H: h, Channels: 3, White: 1000, Crop: image.Rect(0, 0, w, h),
		ActiveArea: image.Rect(0, 0, w, h), WB: [3]float32{1, 1, 1}}
	im.Data = make([]uint16, w*h*3)
	for i := range im.Data {
		im.Data[i] = v
	}
	return im
}

func TestOpcodes3IdentityWarp(t *testing.T) {
	im := flatLinear(64, 48, 0)
	for y := range 48 {
		for x := range 64 {
			for c := range 3 {
				im.Data[(y*64+x)*3+c] = uint16(100 + 5*x + 3*y + 50*c)
			}
		}
	}
	opt := Options{Base: "linear"}
	ref, err := Develop(im, opt)
	if err != nil {
		t.Fatal(err)
	}
	im.Opcodes3 = opList(opBytes(opWarpRectilinear, []uint32{1}, []float64{1, 0, 0, 0, 0, 0, 0.5, 0.5}))
	got, err := Develop(im, opt)
	if err != nil {
		t.Fatal(err)
	}
	for i := range ref.Pix {
		if d := math.Abs(float64(ref.Pix[i] - got.Pix[i])); d > 1e-4 {
			t.Fatalf("pixel value %d: %g vs %g", i, got.Pix[i], ref.Pix[i])
		}
	}
}

func TestOpcodes3VignetteAndWarp(t *testing.T) {
	im := flatLinear(101, 81, 200)
	opt := Options{Base: "linear"}
	// Gain 1 + r²: corners (r = 1) double, the centre is unchanged.
	im.Opcodes3 = opList(opBytes(opFixVignetteRadial, nil, []float64{1, 0, 0, 0, 0, 0.5, 0.5}))
	out, err := Develop(im, opt)
	if err != nil {
		t.Fatal(err)
	}
	c := out.Pix[3*(40*101+50)+1]
	k := out.Pix[1]
	if r := k / c; r < 1.9 || r > 2.05 {
		t.Errorf("corner/centre = %g, want ~2", r)
	}
	// A zooming warp (k0 = 0.5) magnifies a gradient around the centre.
	for y := range 81 {
		for x := range 101 {
			for ch := range 3 {
				im.Data[(y*101+x)*3+ch] = uint16(10 * x)
			}
		}
	}
	im.Opcodes3 = opList(opBytes(opWarpRectilinear, []uint32{1}, []float64{0.5, 0, 0, 0, 0, 0, 0.5, 0.5}))
	z, err := Develop(im, opt)
	if err != nil {
		t.Fatal(err)
	}
	im.Opcodes3 = nil
	n, _ := Develop(im, opt)
	// Output column 0 samples source column ~25.
	row := 40 * 101
	if d := math.Abs(float64(z.Pix[3*row+1] - n.Pix[3*(row+25)+1])); d > 0.01*float64(n.Pix[3*(row+25)+1]) {
		t.Errorf("zoomed column 0 = %g, want source column 25 = %g", z.Pix[3*row+1], n.Pix[3*(row+25)+1])
	}
}

func TestDNGProfile(t *testing.T) {
	if got := xyToCCT(cctToXY(3000, 0)); math.Abs(got-3000) > 15 {
		t.Errorf("CCT(3000 K) = %g", got)
	}
	if got := xyToCCT(0.31271, 0.32902); math.Abs(got-6504) > 40 {
		t.Errorf("CCT(D65) = %g", got)
	}
	b := bradford(d65, d65)
	for i := range 3 {
		for j := range 3 {
			want := 0.0
			if i == j {
				want = 1
			}
			if math.Abs(b[i][j]-want) > 1e-9 {
				t.Fatalf("bradford(d65, d65) = %v", b)
			}
		}
	}
	// Bradford maps the source white to the destination white.
	w := bradford(xyToXYZ(0.4476, 0.4074), d50).apply(xyToXYZ(0.4476, 0.4074))
	for c := range 3 {
		if math.Abs(w[c]-d50[c]) > 1e-3 {
			t.Fatalf("adapted white %v, want %v", w, d50)
		}
	}
	// A two-illuminant profile: the neutral of a white found back, and the
	// rendering maps that neutral to sRGB white.
	cm, _ := lookupMatrix("Canon", "EOS R6")
	a := cm
	for j := range 3 {
		a[0][j] *= 0.6 // a different "StdA" matrix
		a[2][j] *= 1.4
	}
	im := &raw.Image{Calibrations: []raw.Calibration{
		{Illuminant: 17, Temperature: 2856, ColorMatrix: a},
		{Illuminant: 21, Temperature: 6504, ColorMatrix: cm},
	}}
	pr := newDNGProfile(im)
	x0, y0 := cctToXY(4000, 0)
	n := pr.xyzToCam(x0, y0).apply(xyToXYZ(x0, y0))
	x, y, ok := pr.neutralToXY(n)
	if !ok || math.Abs(x-x0) > 1e-5 || math.Abs(y-y0) > 1e-5 {
		t.Errorf("neutral → xy = %g,%g, want %g,%g", x, y, x0, y0)
	}
	m, ok := pr.rgbFromCam([3]float64{1 / n[0], 1 / n[1], 1 / n[2]})
	if !ok {
		t.Fatal("rgbFromCam failed")
	}
	if wv := m.apply([3]float64{1, 1, 1}); math.Abs(wv[0]-1) > 1e-6 || math.Abs(wv[1]-1) > 1e-6 || math.Abs(wv[2]-1) > 1e-6 {
		t.Errorf("white → %v", wv)
	}
}
