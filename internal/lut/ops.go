package lut

import (
	"math"
	"sort"
)

// Op is one stage of a LUT pipeline. in is the 3D interpolation chosen by
// the user; stages without a 3D table ignore it.
type Op interface {
	Apply(r, g, b float32, in Interp) (float32, float32, float32)
}

// Table1DOp applies a 1D table as a pipeline stage (CLF LUT1D).
type Table1DOp struct{ T *Table1D }

// Apply implements Op.
func (o Table1DOp) Apply(r, g, b float32, _ Interp) (float32, float32, float32) {
	return o.T.apply(r, g, b)
}

// Table3DOp applies a 3D table as a pipeline stage (CLF LUT3D). Interp,
// when not nil, is the interpolation named by the file and overrides the
// caller's choice: a CLF author who asks for trilinear gets it.
type Table3DOp struct {
	T      *Table3D
	Interp *Interp
}

// Apply implements Op.
func (o Table3DOp) Apply(r, g, b float32, in Interp) (float32, float32, float32) {
	if o.Interp != nil {
		in = *o.Interp
	}
	if in == Trilinear {
		return o.T.trilinear(r, g, b)
	}
	return o.T.tetrahedral(r, g, b)
}

// Shaper is a per-channel piecewise-linear curve through the points
// (X[c][i], Y[c][i]), X ascending. Inputs beyond the first or last point
// take the end value. It models cinespace pre-LUTs, the non-uniform input
// meshes of .3dl files and CLF IndexMaps.
type Shaper struct {
	X, Y [3][]float32
	// uniform[c] is set when X[c] is evenly spaced, so Apply can index
	// directly instead of searching.
	uniform [3]bool
	// d holds the per-point slopes of a cubic shaper (see SetCubic).
	d [3][]float32
}

// SetCubic makes the shaper a C1 cubic Hermite spline through its points
// instead of straight segments. Interior slopes are the central
// difference (y[i+1]-y[i-1])/(x[i+1]-x[i-1]); the end slopes make the end
// segments quadratic (2·secant minus the neighbouring slope). This is how
// cinespace pre-LUTs are interpolated: it reproduces OpenColorIO's
// cinespace reader to float precision (verify/ocio), where straight
// segments are off by up to 0.1 on a coarse 3-point pre-LUT.
func (s *Shaper) SetCubic() {
	for c := 0; c < 3; c++ {
		x, y := s.X[c], s.Y[c]
		n := len(x)
		d := make([]float32, n)
		if n == 2 {
			d[0] = (y[1] - y[0]) / (x[1] - x[0])
			d[1] = d[0]
		} else {
			for i := 1; i < n-1; i++ {
				d[i] = (y[i+1] - y[i-1]) / (x[i+1] - x[i-1])
			}
			d[0] = 2*(y[1]-y[0])/(x[1]-x[0]) - d[1]
			d[n-1] = 2*(y[n-1]-y[n-2])/(x[n-1]-x[n-2]) - d[n-2]
		}
		s.d[c] = d
	}
}

// NewShaper builds a Shaper and checks that every X is strictly
// ascending; it returns nil on bad input.
func NewShaper(x, y [3][]float32) *Shaper {
	s := &Shaper{X: x, Y: y}
	for c := 0; c < 3; c++ {
		n := len(x[c])
		if n < 2 || len(y[c]) != n {
			return nil
		}
		for i := 1; i < n; i++ {
			if !(x[c][i] > x[c][i-1]) {
				return nil
			}
		}
		step := (x[c][n-1] - x[c][0]) / float32(n-1)
		s.uniform[c] = true
		for i := 1; i < n-1; i++ {
			if math.Abs(float64(x[c][i]-(x[c][0]+step*float32(i)))) > 1e-6*float64(step) {
				s.uniform[c] = false
				break
			}
		}
	}
	return s
}

// Apply implements Op.
func (s *Shaper) Apply(r, g, b float32, _ Interp) (float32, float32, float32) {
	return s.eval(0, r), s.eval(1, g), s.eval(2, b)
}

func (s *Shaper) eval(c int, v float32) float32 {
	x, y := s.X[c], s.Y[c]
	n := len(x)
	if !(v > x[0]) { // also NaN
		return y[0]
	}
	if v >= x[n-1] {
		return y[n-1]
	}
	var i int
	if s.uniform[c] {
		i = int((v - x[0]) / (x[n-1] - x[0]) * float32(n-1))
		i = min(max(i, 0), n-2)
	} else {
		i = sort.Search(n, func(k int) bool { return x[k] > v }) - 1
	}
	h := x[i+1] - x[i]
	f := (v - x[i]) / h
	if d := s.d[c]; d != nil { // cubic Hermite
		f2 := f * f
		f3 := f2 * f
		return (2*f3-3*f2+1)*y[i] + (f3-2*f2+f)*h*d[i] + (-2*f3+3*f2)*y[i+1] + (f3-f2)*h*d[i+1]
	}
	return y[i] + (y[i+1]-y[i])*f
}

// Matrix is a 3×3 matrix with an offset column: out = M·in + Off.
type Matrix struct {
	M   [3][3]float32
	Off [3]float32
}

// Apply implements Op.
func (m *Matrix) Apply(r, g, b float32, _ Interp) (float32, float32, float32) {
	return m.M[0][0]*r + m.M[0][1]*g + m.M[0][2]*b + m.Off[0],
		m.M[1][0]*r + m.M[1][1]*g + m.M[1][2]*b + m.Off[1],
		m.M[2][0]*r + m.M[2][1]*g + m.M[2][2]*b + m.Off[2]
}

// Range is the CLF Range operator on normalised values: a linear map
// from [MinIn, MaxIn] to [MinOut, MaxOut], optionally clamped. When only
// the minimum (or only the maximum) pair is given it is an offset with a
// lower (upper) clamp, as in CLF v3 section 5.4.
type Range struct {
	HasMin, HasMax bool
	MinIn, MaxIn   float32
	MinOut, MaxOut float32
	Clamp          bool
}

// Apply implements Op.
func (o *Range) Apply(r, g, b float32, _ Interp) (float32, float32, float32) {
	return o.eval(r), o.eval(g), o.eval(b)
}

func (o *Range) eval(v float32) float32 {
	switch {
	case o.HasMin && o.HasMax:
		// scale·v + offset, with the offset folded in float64 first: the
		// (v - MinIn) form loses the low bits of v when the range is wide
		// (CLF files use ±65504 clamps).
		s := (float64(o.MaxOut) - float64(o.MinOut)) / (float64(o.MaxIn) - float64(o.MinIn))
		v = float32(float64(v)*s + (float64(o.MinOut) - float64(o.MinIn)*s))
		if o.Clamp {
			v = min(max(v, o.MinOut), o.MaxOut)
		}
	case o.HasMin:
		v += o.MinOut - o.MinIn
		if o.Clamp {
			v = max(v, o.MinOut)
		}
	case o.HasMax:
		v += o.MaxOut - o.MaxIn
		if o.Clamp {
			v = min(v, o.MaxOut)
		}
	}
	return v
}

// CDLStyle selects the ASC CDL equations (CLF v3 section 5.7).
type CDLStyle int

const (
	// CDLFwd is ASC CDL v1.2: clamp to [0,1] after slope/offset/power and
	// after saturation. It is what .cc/.ccc/.cdl files mean.
	CDLFwd CDLStyle = iota
	// CDLRev inverts CDLFwd (with the same clamps).
	CDLRev
	// CDLFwdNoClamp leaves values unclamped; power passes negatives
	// through unchanged.
	CDLFwdNoClamp
	// CDLRevNoClamp inverts CDLFwdNoClamp.
	CDLRevNoClamp
)

// CDL is an ASC Color Decision List correction: per-channel slope, offset
// and power, then saturation around Rec.709 luma.
type CDL struct {
	ID                   string
	Slope, Offset, Power [3]float32
	Sat                  float32
	Style                CDLStyle
}

// NewCDL returns an identity CDL (slope 1, offset 0, power 1, sat 1).
func NewCDL() *CDL {
	return &CDL{Slope: [3]float32{1, 1, 1}, Power: [3]float32{1, 1, 1}, Sat: 1}
}

// Luma weights of the ASC CDL saturation (Rec.709).
const cdlR, cdlG, cdlB = 0.2126, 0.7152, 0.0722

func clamp01(v float32) float32 {
	if !(v > 0) {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

func powf(v, p float32) float32 {
	if p == 1 {
		return v
	}
	return float32(math.Pow(float64(v), float64(p)))
}

// Apply implements Op.
func (c *CDL) Apply(r, g, b float32, _ Interp) (float32, float32, float32) {
	v := [3]float32{r, g, b}
	switch c.Style {
	case CDLFwd, CDLFwdNoClamp:
		clamp := c.Style == CDLFwd
		for i := range v {
			x := v[i]*c.Slope[i] + c.Offset[i]
			if clamp {
				v[i] = powf(clamp01(x), c.Power[i])
			} else if x > 0 {
				v[i] = powf(x, c.Power[i])
			} else {
				v[i] = x
			}
		}
		v = c.saturate(v, c.Sat)
		if clamp {
			for i := range v {
				v[i] = clamp01(v[i])
			}
		}
	default: // reverse: undo saturation, then power, offset, slope
		clamp := c.Style == CDLRev
		if clamp {
			for i := range v {
				v[i] = clamp01(v[i])
			}
		}
		if c.Sat != 0 {
			v = c.saturate(v, 1/c.Sat)
		}
		for i := range v {
			x := v[i]
			if clamp {
				x = clamp01(x)
			}
			if x > 0 && c.Power[i] != 0 {
				x = powf(x, 1/c.Power[i])
			}
			if c.Slope[i] != 0 {
				x = (x - c.Offset[i]) / c.Slope[i]
			}
			if clamp {
				x = clamp01(x)
			}
			v[i] = x
		}
	}
	return v[0], v[1], v[2]
}

func (c *CDL) saturate(v [3]float32, s float32) [3]float32 {
	if s == 1 {
		return v
	}
	l := cdlR*v[0] + cdlG*v[1] + cdlB*v[2]
	for i := range v {
		v[i] = l + s*(v[i]-l)
	}
	return v
}

// LogStyle selects a CLF Log operator style.
type LogStyle int

// CLF v3 Log styles.
const (
	Log10 LogStyle = iota
	Log2
	AntiLog10
	AntiLog2
	LinToLog
	LogToLin
	CameraLinToLog
	CameraLogToLin
)

// LogParams are the per-channel parameters of a CLF Log operator. Defaults
// (base 2, slopes 1, offsets 0) are set by the parser.
type LogParams struct {
	Base, LogSideSlope, LogSideOffset, LinSideSlope, LinSideOffset float64
	LinSideBreak                                                   float64
	LinearSlope                                                    float64 // 0: derived for slope continuity
	HasBreak                                                       bool
}

// Log is the CLF Log operator.
type Log struct {
	Style LogStyle
	P     [3]LogParams
	// derived linear segment for the camera styles
	linSlope, linOffset, logBreak [3]float64
}

// minLog keeps log arguments positive: like OpenColorIO, values below the
// smallest normal float32 are clamped to it (log2(0) = -126).
const minLog = 1.17549435082228750797e-38

func (o *Log) init() {
	for c := range o.P {
		p := &o.P[c]
		if o.Style != CameraLinToLog && o.Style != CameraLogToLin {
			continue
		}
		lb := p.LinSideSlope*p.LinSideBreak + p.LinSideOffset
		logAtBreak := p.LogSideSlope*math.Log(lb)/math.Log(p.Base) + p.LogSideOffset
		s := p.LinearSlope
		if s == 0 {
			s = p.LogSideSlope * p.LinSideSlope / (lb * math.Log(p.Base))
		}
		o.linSlope[c] = s
		o.linOffset[c] = logAtBreak - s*p.LinSideBreak
		o.logBreak[c] = logAtBreak
	}
}

// Apply implements Op.
func (o *Log) Apply(r, g, b float32, _ Interp) (float32, float32, float32) {
	return o.eval(0, r), o.eval(1, g), o.eval(2, b)
}

func (o *Log) eval(c int, v32 float32) float32 {
	v := float64(v32)
	p := &o.P[c]
	switch o.Style {
	case Log10:
		return float32(math.Log10(math.Max(v, minLog)))
	case Log2:
		return float32(math.Log2(math.Max(v, minLog)))
	case AntiLog10:
		return float32(math.Pow(10, v))
	case AntiLog2:
		return float32(math.Exp2(v))
	case LinToLog:
		return float32(p.LogSideSlope*math.Log(math.Max(p.LinSideSlope*v+p.LinSideOffset, minLog))/math.Log(p.Base) + p.LogSideOffset)
	case LogToLin:
		return float32((math.Pow(p.Base, (v-p.LogSideOffset)/p.LogSideSlope) - p.LinSideOffset) / p.LinSideSlope)
	case CameraLinToLog:
		if v <= p.LinSideBreak {
			return float32(o.linSlope[c]*v + o.linOffset[c])
		}
		return float32(p.LogSideSlope*math.Log(math.Max(p.LinSideSlope*v+p.LinSideOffset, minLog))/math.Log(p.Base) + p.LogSideOffset)
	default: // CameraLogToLin
		if v <= o.logBreak[c] {
			return float32((v - o.linOffset[c]) / o.linSlope[c])
		}
		return float32((math.Pow(p.Base, (v-p.LogSideOffset)/p.LogSideSlope) - p.LinSideOffset) / p.LinSideSlope)
	}
}

// ExpStyle selects a CLF Exponent operator style.
type ExpStyle int

// CLF v3 Exponent styles.
const (
	BasicFwd ExpStyle = iota
	BasicRev
	BasicMirrorFwd
	BasicMirrorRev
	BasicPassThruFwd
	BasicPassThruRev
	MonCurveFwd
	MonCurveRev
	MonCurveMirrorFwd
	MonCurveMirrorRev
)

// Exponent is the CLF Exponent operator: a power function, or the
// "monitor curve" with a linear toe (sRGB, Rec.709 style), per channel.
type Exponent struct {
	Style         ExpStyle
	Gamma, Offset [3]float64
	// Ident marks channels left as identity (a CLF op that gives
	// ExponentParams for some channels only).
	Ident           [3]bool
	brk, slope      [3]float64
	inverse, mirror bool
}

func (o *Exponent) init() {
	switch o.Style {
	case BasicRev, BasicMirrorRev, BasicPassThruRev, MonCurveRev, MonCurveMirrorRev:
		o.inverse = true
	}
	o.mirror = o.Style == MonCurveMirrorFwd || o.Style == MonCurveMirrorRev
	for c := 0; c < 3; c++ {
		g, off := o.Gamma[c], o.Offset[c]
		if off <= 0 || g <= 1 {
			continue
		}
		// Forward break point and toe slope that make the curve and its
		// derivative continuous (CLF v3, Exponent monCurve equations).
		xb := off / (g - 1)
		s := (g - 1) / off * math.Pow(off*g/((g-1)*(1+off)), g)
		o.brk[c], o.slope[c] = xb, s
		if o.inverse {
			o.brk[c] = math.Pow(off*g/((g-1)*(1+off)), g)
		}
	}
}

// Apply implements Op.
func (o *Exponent) Apply(r, g, b float32, _ Interp) (float32, float32, float32) {
	return o.eval(0, r), o.eval(1, g), o.eval(2, b)
}

func (o *Exponent) eval(c int, v32 float32) float32 {
	if o.Ident[c] {
		return v32
	}
	v := float64(v32)
	g := o.Gamma[c]
	switch o.Style {
	case BasicFwd, BasicRev:
		if o.inverse {
			g = 1 / g
		}
		return float32(math.Pow(math.Max(v, 0), g))
	case BasicMirrorFwd, BasicMirrorRev, BasicPassThruFwd, BasicPassThruRev:
		if o.inverse {
			g = 1 / g
		}
		if v >= 0 {
			return float32(math.Pow(v, g))
		}
		if o.Style == BasicPassThruFwd || o.Style == BasicPassThruRev {
			return v32
		}
		return float32(-math.Pow(-v, g))
	}
	sign := 1.0
	if o.mirror && v < 0 {
		sign, v = -1, -v
	}
	off := o.Offset[c]
	var out float64
	if !o.inverse {
		if v >= o.brk[c] {
			out = math.Pow((v+off)/(1+off), g)
		} else {
			out = v * o.slope[c]
		}
	} else {
		if v >= o.brk[c] {
			out = (1+off)*math.Pow(v, 1/g) - off
		} else {
			out = v / o.slope[c]
		}
	}
	return float32(sign * out)
}
