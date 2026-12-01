// Package icc reads and writes ICC colour profiles of the matrix/TRC kind
// (ICC.1:2001-04 "v2" and ICC.1:2022 "v4"): the RGB display profiles that
// cameras, phones and editors embed in JPEG, PNG and TIFF files (sRGB,
// Display P3, Adobe RGB, ProPhoto, Rec. 2020) and grey profiles. It turns
// them into a conversion to rawroom's working space, linear sRGB (D65),
// and provides the colour-space matrices rawroom needs. LUT-based
// profiles (A2B0/B2A0 only), CMYK and Lab profiles are rejected with an
// error saying so; callers then fall back to assuming sRGB.
package icc

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"strings"
	"unicode/utf16"
)

// Curve is a tone reproduction curve (TRC): it maps an encoded value in
// [0,1] to linear light in [0,1].
type Curve struct {
	// Kind is "identity", "gamma", "table" or "para".
	Kind  string
	Gamma float64   // for "gamma"
	Table []float64 // for "table", values in [0,1], evenly spaced inputs
	// ParaType (0..4) and Params (g, a, b, c, d, e, f) for "para", as in
	// ICC.1 clause 10.18 (parametricCurveType).
	ParaType int
	Params   [7]float64
}

// Eval applies the curve. Inputs outside [0,1] are clamped, as the ICC
// curve types are only defined on that interval.
func (c *Curve) Eval(x float64) float64 {
	x = math.Min(math.Max(x, 0), 1)
	switch c.Kind {
	case "gamma":
		return math.Pow(x, c.Gamma)
	case "table":
		n := len(c.Table)
		f := x * float64(n-1)
		i := int(f)
		if i >= n-1 {
			return c.Table[n-1]
		}
		t := f - float64(i)
		return c.Table[i] + (c.Table[i+1]-c.Table[i])*t
	case "para":
		p := c.Params
		g, a, b, cc, d, e, f := p[0], p[1], p[2], p[3], p[4], p[5], p[6]
		pow := func(v float64) float64 {
			if v <= 0 {
				return 0
			}
			return math.Pow(v, g)
		}
		switch c.ParaType {
		case 0:
			return pow(x)
		case 1:
			if x >= -b/a {
				return pow(a*x + b)
			}
			return 0
		case 2:
			if x >= -b/a {
				return pow(a*x+b) + cc
			}
			return cc
		case 3:
			if x >= d {
				return pow(a*x + b)
			}
			return cc * x
		case 4:
			if x >= d {
				return pow(a*x+b) + e
			}
			return cc*x + f
		}
	}
	return x
}

// Profile is a parsed matrix/TRC profile.
type Profile struct {
	Version     uint32 // major, minor, bugfix as in the header (0x04300000)
	Class       string // "mntr", "scnr", "spac", ...
	ColorSpace  string // "RGB " or "GRAY"
	PCS         string // "XYZ " (matrix/TRC profiles must use XYZ)
	Description string
	// White is the media white point (wtpt). v4 profiles always store
	// D50 here; the real adopted white is in Chad.
	White [3]float64
	// Colorants holds the rXYZ, gXYZ, bXYZ columns: linear RGB to the
	// D50 profile connection space. Zero for grey profiles.
	Colorants Mat3
	// TRC holds rTRC, gTRC, bTRC (or kTRC three times for grey).
	TRC [3]*Curve
	// Chad is the chromatic adaptation tag, if present.
	Chad *Mat3
	Gray bool
}

// pcsD50 is the ICC profile connection space illuminant as stored in
// headers: s15Fixed16 0x0000F6D6, 0x00010000, 0x0000D32D.
var pcsD50 = [3]float64{0.9642, 1.0, 0.8249}

// ErrNotMatrixTRC is returned for profiles rawroom cannot use.
var ErrNotMatrixTRC = errors.New("icc: not an RGB or grey matrix/TRC profile")

func s15(b []byte) float64 { return float64(int32(binary.BigEndian.Uint32(b))) / 65536 }

// Parse reads an ICC profile.
func Parse(b []byte) (*Profile, error) {
	if len(b) < 132 {
		return nil, errors.New("icc: profile shorter than its header")
	}
	if string(b[36:40]) != "acsp" {
		return nil, errors.New("icc: missing 'acsp' signature")
	}
	if size := binary.BigEndian.Uint32(b); int(size) < len(b) {
		if size < 132 {
			return nil, errors.New("icc: profile size smaller than its header")
		}
		b = b[:size]
	}
	p := &Profile{
		Version:    binary.BigEndian.Uint32(b[8:]),
		Class:      string(b[12:16]),
		ColorSpace: string(b[16:20]),
		PCS:        string(b[20:24]),
	}
	switch p.ColorSpace {
	case "RGB ":
	case "GRAY":
		p.Gray = true
	default:
		return nil, fmt.Errorf("%w (colour space %q; CMYK, Lab and others are not supported)", ErrNotMatrixTRC, strings.TrimSpace(p.ColorSpace))
	}
	n := int(binary.BigEndian.Uint32(b[128:]))
	if n > 1000 || 132+12*n > len(b) {
		return nil, errors.New("icc: tag table out of bounds")
	}
	tags := map[string][]byte{}
	for i := 0; i < n; i++ {
		e := b[132+12*i:]
		sig := string(e[:4])
		off, size := binary.BigEndian.Uint32(e[4:]), binary.BigEndian.Uint32(e[8:])
		if uint64(off)+uint64(size) > uint64(len(b)) || size < 8 {
			return nil, fmt.Errorf("icc: tag %q out of bounds", sig)
		}
		tags[sig] = b[off : off+size]
	}
	p.Description = text(tags["desc"])
	if w, ok := tags["wtpt"]; ok {
		v, err := xyz(w)
		if err != nil {
			return nil, err
		}
		p.White = v
	} else {
		p.White = pcsD50
	}
	if c, ok := tags["chad"]; ok && len(c) >= 8+36 && string(c[:4]) == "sf32" {
		var m Mat3
		for i := 0; i < 9; i++ {
			m[i/3][i%3] = s15(c[8+4*i:])
		}
		p.Chad = &m
	}
	if p.PCS != "XYZ " {
		if _, ok := tags["A2B0"]; ok {
			return nil, fmt.Errorf("%w (LUT-based profile with Lab PCS)", ErrNotMatrixTRC)
		}
		return nil, fmt.Errorf("%w (PCS %q)", ErrNotMatrixTRC, p.PCS)
	}
	if p.Gray {
		k, ok := tags["kTRC"]
		if !ok {
			return nil, fmt.Errorf("%w (grey profile without kTRC)", ErrNotMatrixTRC)
		}
		c, err := curve(k)
		if err != nil {
			return nil, fmt.Errorf("icc: kTRC: %w", err)
		}
		p.TRC = [3]*Curve{c, c, c}
		return p, nil
	}
	for i, ch := range []string{"r", "g", "b"} {
		x, okX := tags[ch+"XYZ"]
		t, okT := tags[ch+"TRC"]
		if !okX || !okT {
			if _, ok := tags["A2B0"]; ok {
				return nil, fmt.Errorf("%w (LUT-based profile: A2B0 without colorant/TRC tags)", ErrNotMatrixTRC)
			}
			return nil, fmt.Errorf("%w (missing %sXYZ or %sTRC)", ErrNotMatrixTRC, ch, ch)
		}
		v, err := xyz(x)
		if err != nil {
			return nil, err
		}
		for r := 0; r < 3; r++ {
			p.Colorants[r][i] = v[r]
		}
		if p.TRC[i], err = curve(t); err != nil {
			return nil, fmt.Errorf("icc: %sTRC: %w", ch, err)
		}
	}
	return p, nil
}

func xyz(t []byte) ([3]float64, error) {
	if len(t) < 20 || string(t[:4]) != "XYZ " {
		return [3]float64{}, errors.New("icc: bad XYZType tag")
	}
	return [3]float64{s15(t[8:]), s15(t[12:]), s15(t[16:])}, nil
}

func curve(t []byte) (*Curve, error) {
	switch string(t[:4]) {
	case "curv":
		if len(t) < 12 {
			return nil, errors.New("short curv")
		}
		n := int(binary.BigEndian.Uint32(t[8:]))
		if len(t) < 12+2*n {
			return nil, errors.New("short curv table")
		}
		switch n {
		case 0:
			return &Curve{Kind: "identity"}, nil
		case 1: // u8Fixed8Number gamma
			return &Curve{Kind: "gamma", Gamma: float64(binary.BigEndian.Uint16(t[12:])) / 256}, nil
		}
		tab := make([]float64, n)
		for i := range tab {
			tab[i] = float64(binary.BigEndian.Uint16(t[12+2*i:])) / 65535
		}
		return &Curve{Kind: "table", Table: tab}, nil
	case "para":
		if len(t) < 12 {
			return nil, errors.New("short para")
		}
		typ := int(binary.BigEndian.Uint16(t[8:]))
		count := [...]int{1, 3, 4, 5, 7}
		if typ > 4 {
			return nil, fmt.Errorf("unknown parametric curve type %d", typ)
		}
		if len(t) < 12+4*count[typ] {
			return nil, errors.New("short para")
		}
		c := &Curve{Kind: "para", ParaType: typ}
		for i := 0; i < count[typ]; i++ {
			c.Params[i] = s15(t[12+4*i:])
		}
		if typ >= 1 && c.Params[1] == 0 {
			return nil, errors.New("parametric curve with a = 0")
		}
		return c, nil
	}
	return nil, fmt.Errorf("unsupported curve type %q", t[:4])
}

// text decodes a textDescriptionType (v2) or multiLocalizedUnicodeType
// (v4) tag, preferring English in the latter.
func text(t []byte) string {
	if len(t) < 12 {
		return ""
	}
	switch string(t[:4]) {
	case "desc":
		n := int(binary.BigEndian.Uint32(t[8:]))
		if 12+n > len(t) {
			return ""
		}
		return strings.TrimRight(string(t[12:12+n]), "\x00")
	case "text":
		return strings.TrimRight(string(t[8:]), "\x00")
	case "mluc":
		if len(t) < 16 {
			return ""
		}
		n, rs := int(binary.BigEndian.Uint32(t[8:])), int(binary.BigEndian.Uint32(t[12:]))
		best := ""
		for i := 0; i < n && 16+i*rs+12 <= len(t); i++ {
			r := t[16+i*rs:]
			l, o := int(binary.BigEndian.Uint32(r[4:])), int(binary.BigEndian.Uint32(r[8:]))
			if o+l > len(t) || l%2 != 0 {
				continue
			}
			u := make([]uint16, l/2)
			for j := range u {
				u[j] = binary.BigEndian.Uint16(t[o+2*j:])
			}
			s := strings.TrimRight(string(utf16.Decode(u)), "\x00")
			if best == "" || string(r[:2]) == "en" {
				best = s
				if string(r[:2]) == "en" {
					break
				}
			}
		}
		return best
	}
	return ""
}

// srgbD50 is the sRGB colorant matrix as an ICC profile states it:
// RGB → XYZ (D65) adapted to the PCS white with Bradford.
var srgbD50 = Bradford(SRGB.White(), pcsD50).Mul(RGBToXYZ(SRGB))

// ToLinearSRGBMatrix returns the matrix from the profile's linear RGB
// (after its TRCs) to linear sRGB (D65). The profile maps RGB to the D50
// PCS, which is undone with the sRGB colorants adapted to D50 the same
// way profile makers adapt theirs, so a D65 white in the file stays white.
func (p *Profile) ToLinearSRGBMatrix() Mat3 {
	if p.Gray {
		return Identity3
	}
	return srgbD50.Inv().Mul(p.Colorants)
}

// srgbCurve is the IEC 61966-2-1 EOTF as an ICC parametric curve.
var srgbCurve = &Curve{Kind: "para", ParaType: 3, Params: [7]float64{2.4, 1 / 1.055, 0.055 / 1.055, 1 / 12.92, 0.04045}}

// IsSRGB reports whether converting with the profile would give the same
// result as assuming sRGB (within half an 8-bit level on the curves and
// 0.002 on the matrix), so callers can skip the conversion. Grey profiles
// with an sRGB curve count as sRGB.
func (p *Profile) IsSRGB() bool {
	m := p.ToLinearSRGBMatrix()
	for i := 0; i < 3; i++ {
		for j := 0; j < 3; j++ {
			if math.Abs(m[i][j]-Identity3[i][j]) > 0.002 {
				return false
			}
		}
	}
	for _, c := range p.TRC {
		for i := 0; i <= 64; i++ {
			x := float64(i) / 64
			got := encodeSRGB(c.Eval(x))
			if math.Abs(got-x) > 0.5/255 {
				return false
			}
		}
	}
	return true
}

func encodeSRGB(v float64) float64 {
	if v <= 0.0031308 {
		return v * 12.92
	}
	return 1.055*math.Pow(v, 1/2.4) - 0.055
}
