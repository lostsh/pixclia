package lut

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// xnode is a minimal XML element tree keyed by local names (CLF and CDL
// files use several namespaces, or none, for the same elements).
type xnode struct {
	name     string
	attr     map[string]string
	children []*xnode
	text     strings.Builder
	line     int
}

func parseXMLTree(data []byte) (*xnode, error) {
	d := xml.NewDecoder(bytes.NewReader(data))
	d.CharsetReader = func(_ string, r io.Reader) (io.Reader, error) { return r, nil }
	root := &xnode{}
	stack := []*xnode{root}
	for {
		tok, err := d.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		top := stack[len(stack)-1]
		switch t := tok.(type) {
		case xml.StartElement:
			line, _ := d.InputPos()
			n := &xnode{name: t.Name.Local, attr: map[string]string{}, line: line}
			for _, a := range t.Attr {
				n.attr[a.Name.Local] = a.Value
			}
			top.children = append(top.children, n)
			stack = append(stack, n)
		case xml.EndElement:
			stack = stack[:len(stack)-1]
		case xml.CharData:
			top.text.Write(t)
		}
	}
	return root, nil
}

func (n *xnode) child(name string) *xnode {
	for _, c := range n.children {
		if strings.EqualFold(c.name, name) {
			return c
		}
	}
	return nil
}

func (n *xnode) find(name string) *xnode {
	if strings.EqualFold(n.name, name) {
		return n
	}
	for _, c := range n.children {
		if f := c.find(name); f != nil {
			return f
		}
	}
	return nil
}

func (n *xnode) str() string { return strings.TrimSpace(n.text.String()) }

// numbers parses the element text as whitespace (or comma) separated
// numbers.
func (n *xnode) numbers() ([]float64, error) {
	s := strings.ReplaceAll(n.text.String(), ",", " ")
	return parseFloats(strings.Fields(s))
}

// clfScale is the code value range of a CLF bit depth: array, matrix and
// range values are written at the op's in/out depths.
func clfScale(depth string) (float64, error) {
	switch depth {
	case "8i":
		return 255, nil
	case "10i":
		return 1023, nil
	case "12i":
		return 4095, nil
	case "16i":
		return 65535, nil
	case "16f", "32f", "":
		return 1, nil
	}
	return 0, fmt.Errorf("unknown bit depth %q", depth)
}

// ParseCLF reads an Academy/ASC Common LUT Format process list (CLF v3,
// SMPTE ST 2136-1, and the v2 element spellings) and the CLF-compatible
// subset of OpenColorIO's .ctf. Supported operators: LUT1D (with v2
// IndexMap), LUT3D, Matrix (3×3 and 3×4), Range, Log (all v3 styles),
// Exponent (all v3 styles), ASC_CDL (all styles), and the CTF Gamma
// operator. Every value is normalised from the op's bit depth to [0,1]
// floating point, so ops chain without rescaling.
//
// Anything else (half-domain LUT1Ds, inverse LUTs, ExposureContrast,
// FixedFunction, Grading*, Reference, Dither, Cineon-style v2 Log
// parameters) is an error that names every unsupported element: a
// partially applied process list would silently give the wrong colours.
func ParseCLF(data []byte) (*LUT, error) {
	root, err := parseXMLTree(data)
	if err != nil {
		return nil, fmt.Errorf("clf: %w", err)
	}
	pl := root.find("ProcessList")
	if pl == nil {
		return nil, fmt.Errorf("clf: no ProcessList element")
	}
	l := &LUT{Title: pl.attr["name"]}
	if l.Title == "" {
		if d := pl.child("Description"); d != nil {
			l.Title = d.str()
		}
	}
	var unsupported []string
	for _, op := range pl.children {
		switch op.name {
		case "Description", "InputDescriptor", "OutputDescriptor", "Info", "Id":
			continue
		}
		ops, err := clfOp(op)
		if err != nil {
			if u, ok := err.(unsupportedError); ok {
				unsupported = append(unsupported, fmt.Sprintf("%s (line %d)", string(u), op.line))
				continue
			}
			return nil, fmt.Errorf("clf: %s (line %d): %w", op.name, op.line, err)
		}
		l.Pre = append(l.Pre, ops...)
	}
	if len(unsupported) > 0 {
		return nil, fmt.Errorf("clf: unsupported operators: %s (supported: LUT1D, LUT3D, Matrix, Range, Log, Exponent, ASC_CDL, Gamma)", strings.Join(unsupported, ", "))
	}
	if len(l.Pre) == 0 {
		return nil, fmt.Errorf("clf: the process list has no operators")
	}
	simplify(l)
	return l, nil
}

type unsupportedError string

func (e unsupportedError) Error() string { return string(e) }

// simplify moves a lone table out of the op list into T1/T3, so a CLF that
// is just a 3D LUT applies at the speed of a cube.
func simplify(l *LUT) {
	if len(l.Pre) != 1 {
		return
	}
	switch o := l.Pre[0].(type) {
	case Table3DOp:
		if o.Interp == nil {
			l.T3, l.Pre = o.T, nil
		}
	case Table1DOp:
		l.T1, l.Pre = o.T, nil
	}
}

func clfOp(op *xnode) ([]Op, error) {
	inS, err := clfScale(op.attr["inBitDepth"])
	if err != nil {
		return nil, err
	}
	outS, err := clfScale(op.attr["outBitDepth"])
	if err != nil {
		return nil, err
	}
	switch op.name {
	case "Matrix":
		return clfMatrix(op, inS, outS)
	case "LUT1D":
		return clfLUT1D(op, inS, outS)
	case "LUT3D":
		return clfLUT3D(op, inS, outS)
	case "Range":
		return clfRange(op, inS, outS)
	case "Log":
		return clfLog(op)
	case "Exponent", "Gamma":
		return clfExponent(op)
	case "ASC_CDL":
		c, err := cdlFromNode(op)
		if err != nil {
			return nil, err
		}
		switch op.attr["style"] {
		case "Fwd", "v1.2_Fwd":
			c.Style = CDLFwd
		case "Rev", "v1.2_Rev":
			c.Style = CDLRev
		case "FwdNoClamp", "noClampFwd":
			c.Style = CDLFwdNoClamp
		case "RevNoClamp", "noClampRev":
			c.Style = CDLRevNoClamp
		default:
			return nil, fmt.Errorf("ASC_CDL style %q (want Fwd, Rev, FwdNoClamp or RevNoClamp)", op.attr["style"])
		}
		return []Op{c}, nil
	}
	return nil, unsupportedError(op.name)
}

// array returns the Array child's dimensions and values.
func array(op *xnode) ([]int, []float64, error) {
	a := op.child("Array")
	if a == nil {
		return nil, nil, fmt.Errorf("no Array element")
	}
	var dims []int
	for _, f := range strings.Fields(a.attr["dim"]) {
		v, err := strconv.Atoi(f)
		if err != nil || v < 1 {
			return nil, nil, fmt.Errorf("bad Array dim %q", a.attr["dim"])
		}
		dims = append(dims, v)
	}
	vals, err := a.numbers()
	if err != nil {
		return nil, nil, err
	}
	want := 1
	for _, d := range dims {
		want *= d
	}
	if len(dims) == 0 || len(vals) != want {
		return nil, nil, fmt.Errorf("Array dim %q wants %d values, got %d", a.attr["dim"], want, len(vals))
	}
	return dims, vals, nil
}

func clfMatrix(op *xnode, inS, outS float64) ([]Op, error) {
	dims, v, err := array(op)
	if err != nil {
		return nil, err
	}
	// v3: "3 3" or "3 4"; v2 adds a trailing component count: "3 3 3".
	if len(dims) == 3 && dims[2] == 3 {
		dims = dims[:2]
	}
	if len(dims) != 2 || dims[0] != 3 || (dims[1] != 3 && dims[1] != 4) {
		return nil, unsupportedError(fmt.Sprintf("Matrix with dim %v (only 3×3 and 3×4)", dims))
	}
	m := &Matrix{}
	w := dims[1]
	for r := 0; r < 3; r++ {
		for c := 0; c < 3; c++ {
			m.M[r][c] = float32(v[w*r+c] * inS / outS)
		}
		if w == 4 {
			m.Off[r] = float32(v[w*r+3] / outS)
		}
	}
	return []Op{m}, nil
}

func clfLUT1D(op *xnode, inS, outS float64) ([]Op, error) {
	if op.attr["halfDomain"] == "true" || op.attr["rawHalfs"] == "true" {
		return nil, unsupportedError("LUT1D with halfDomain/rawHalfs")
	}
	dims, v, err := array(op)
	if err != nil {
		return nil, err
	}
	if len(dims) != 2 || (dims[1] != 1 && dims[1] != 3) || dims[0] < 2 {
		return nil, fmt.Errorf("LUT1D Array dim %v: want \"N 1\" or \"N 3\"", dims)
	}
	n := dims[0]
	t := &Table1D{N: n, Data: make([]float32, 3*n)}
	t.Min, t.Max = unit()
	for i := 0; i < n; i++ {
		for c := 0; c < 3; c++ {
			src := i
			if dims[1] == 3 {
				src = 3*i + c
			}
			t.Data[3*i+c] = float32(v[src] / outS)
		}
	}
	ops, err := indexMap(op, inS, n)
	if err != nil {
		return nil, err
	}
	return append(ops, Table1DOp{t}), nil
}

func clfLUT3D(op *xnode, inS, outS float64) ([]Op, error) {
	dims, v, err := array(op)
	if err != nil {
		return nil, err
	}
	if len(dims) != 4 || dims[3] != 3 || dims[0] != dims[1] || dims[0] != dims[2] || dims[0] < 2 || dims[0] > 256 {
		return nil, fmt.Errorf("LUT3D Array dim %v: want \"N N N 3\"", dims)
	}
	n := dims[0]
	f := make([]float32, len(v))
	for i, x := range v {
		f[i] = float32(x / outS)
	}
	t := &Table3D{N: n, Data: reorderBlueFastest(f, n)}
	t.Min, t.Max = unit()
	o := Table3DOp{T: t}
	switch op.attr["interpolation"] {
	case "":
	case "trilinear":
		in := Trilinear
		o.Interp = &in
	case "tetrahedral":
		in := Tetrahedral
		o.Interp = &in
	default:
		return nil, fmt.Errorf("LUT3D interpolation %q (want trilinear or tetrahedral)", op.attr["interpolation"])
	}
	ops, err := indexMap(op, inS, n)
	if err != nil {
		return nil, err
	}
	return append(ops, o), nil
}

// indexMap turns a CLF v2 IndexMap ("in@index in@index ...") into a shaper
// mapping input values to table positions in [0,1].
func indexMap(op *xnode, inS float64, n int) ([]Op, error) {
	im := op.child("IndexMap")
	if im == nil {
		return nil, nil
	}
	var x, y []float32
	for _, f := range strings.Fields(im.str()) {
		a, b, ok := strings.Cut(f, "@")
		if !ok {
			return nil, fmt.Errorf("IndexMap entry %q: want value@index", f)
		}
		v, err1 := strconv.ParseFloat(a, 64)
		i, err2 := strconv.ParseFloat(b, 64)
		if err1 != nil || err2 != nil || !finite(v) || i < 0 || i > float64(n-1) {
			return nil, fmt.Errorf("bad IndexMap entry %q", f)
		}
		x = append(x, float32(v/inS))
		y = append(y, float32(i/float64(n-1)))
	}
	s := NewShaper([3][]float32{x, x, x}, [3][]float32{y, y, y})
	if s == nil {
		return nil, fmt.Errorf("IndexMap needs at least two strictly ascending entries")
	}
	return []Op{s}, nil
}

func clfRange(op *xnode, inS, outS float64) ([]Op, error) {
	r := &Range{Clamp: true}
	get := func(name string, scale float64) (float32, bool, error) {
		c := op.child(name)
		if c == nil {
			return 0, false, nil
		}
		v, err := c.numbers()
		if err != nil || len(v) != 1 {
			return 0, false, fmt.Errorf("%s: want one number", name)
		}
		return float32(v[0] / scale), true, nil
	}
	var ok [4]bool
	var err error
	if r.MinIn, ok[0], err = get("minInValue", inS); err != nil {
		return nil, err
	}
	if r.MaxIn, ok[1], err = get("maxInValue", inS); err != nil {
		return nil, err
	}
	if r.MinOut, ok[2], err = get("minOutValue", outS); err != nil {
		return nil, err
	}
	if r.MaxOut, ok[3], err = get("maxOutValue", outS); err != nil {
		return nil, err
	}
	if ok[0] != ok[2] || ok[1] != ok[3] || !(ok[0] || ok[1]) {
		return nil, fmt.Errorf("Range needs minIn/minOut and/or maxIn/maxOut pairs")
	}
	r.HasMin, r.HasMax = ok[0], ok[1]
	if r.HasMin && r.HasMax && !(r.MaxIn > r.MinIn) {
		return nil, fmt.Errorf("Range maxInValue must exceed minInValue")
	}
	switch strings.ToLower(op.attr["style"]) {
	case "", "clamp":
	case "noclamp":
		r.Clamp = false
	default:
		return nil, fmt.Errorf("Range style %q (want Clamp or noClamp)", op.attr["style"])
	}
	return []Op{r}, nil
}

// channels returns which channels a *Params element applies to.
func channels(n *xnode) ([]int, error) {
	switch n.attr["channel"] {
	case "":
		return []int{0, 1, 2}, nil
	case "R":
		return []int{0}, nil
	case "G":
		return []int{1}, nil
	case "B":
		return []int{2}, nil
	}
	return nil, fmt.Errorf("bad channel %q", n.attr["channel"])
}

func attrFloat(n *xnode, name string, def float64) (float64, error) {
	s, ok := n.attr[name]
	if !ok {
		return def, nil
	}
	v, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || !finite(v) {
		return 0, fmt.Errorf("bad %s %q", name, s)
	}
	return v, nil
}

func clfLog(op *xnode) ([]Op, error) {
	styles := map[string]LogStyle{
		"log10": Log10, "log2": Log2, "antiLog10": AntiLog10, "antiLog2": AntiLog2,
		"linToLog": LinToLog, "logToLin": LogToLin,
		"cameraLinToLog": CameraLinToLog, "cameraLogToLin": CameraLogToLin,
	}
	st, ok := styles[op.attr["style"]]
	if !ok {
		return nil, fmt.Errorf("Log style %q", op.attr["style"])
	}
	o := &Log{Style: st}
	for c := range o.P {
		o.P[c] = LogParams{Base: 2, LogSideSlope: 1, LinSideSlope: 1}
	}
	camera := st == CameraLinToLog || st == CameraLogToLin
	seen := [3]bool{}
	for _, pn := range op.children {
		if pn.name != "LogParams" {
			continue
		}
		for _, k := range []string{"gamma", "refWhite", "refBlack", "highlight", "shadow"} {
			if _, ok := pn.attr[k]; ok {
				return nil, unsupportedError("Log with CLF v2 Cineon parameters")
			}
		}
		chs, err := channels(pn)
		if err != nil {
			return nil, err
		}
		var p LogParams
		for _, f := range []struct {
			name string
			dst  *float64
			def  float64
		}{
			{"base", &p.Base, 2}, {"logSideSlope", &p.LogSideSlope, 1}, {"logSideOffset", &p.LogSideOffset, 0},
			{"linSideSlope", &p.LinSideSlope, 1}, {"linSideOffset", &p.LinSideOffset, 0},
			{"linSideBreak", &p.LinSideBreak, 0}, {"linearSlope", &p.LinearSlope, 0},
		} {
			if *f.dst, err = attrFloat(pn, f.name, f.def); err != nil {
				return nil, err
			}
		}
		_, p.HasBreak = pn.attr["linSideBreak"]
		if p.Base <= 0 || p.Base == 1 || p.LogSideSlope == 0 || p.LinSideSlope == 0 {
			return nil, fmt.Errorf("LogParams: base must be positive and not 1, slopes non-zero")
		}
		if camera && !p.HasBreak {
			return nil, fmt.Errorf("camera Log styles need linSideBreak")
		}
		for _, c := range chs {
			o.P[c] = p
			seen[c] = true
		}
	}
	if camera && !(seen[0] && seen[1] && seen[2]) {
		return nil, fmt.Errorf("camera Log styles need LogParams for every channel")
	}
	o.init()
	return []Op{o}, nil
}

func clfExponent(op *xnode) ([]Op, error) {
	styles := map[string]ExpStyle{
		"basicFwd": BasicFwd, "basicRev": BasicRev,
		"basicMirrorFwd": BasicMirrorFwd, "basicMirrorRev": BasicMirrorRev,
		"basicPassThruFwd": BasicPassThruFwd, "basicPassThruRev": BasicPassThruRev,
		"monCurveFwd": MonCurveFwd, "monCurveRev": MonCurveRev,
		"monCurveMirrorFwd": MonCurveMirrorFwd, "monCurveMirrorRev": MonCurveMirrorRev,
	}
	st, ok := styles[op.attr["style"]]
	if !ok {
		return nil, fmt.Errorf("%s style %q", op.name, op.attr["style"])
	}
	o := &Exponent{Style: st, Gamma: [3]float64{1, 1, 1}}
	pname, gname := "ExponentParams", "exponent"
	if op.name == "Gamma" { // OCIO CTF spelling
		pname, gname = "GammaParams", "gamma"
	}
	found := false
	o.Ident = [3]bool{true, true, true}
	for _, pn := range op.children {
		if pn.name != pname {
			continue
		}
		found = true
		chs, err := channels(pn)
		if err != nil {
			return nil, err
		}
		g, err := attrFloat(pn, gname, 1)
		if err != nil {
			return nil, err
		}
		off, err := attrFloat(pn, "offset", 0)
		if err != nil {
			return nil, err
		}
		if g <= 0 {
			return nil, fmt.Errorf("%s must be positive", gname)
		}
		mon := st >= MonCurveFwd
		if mon && (g < 1 || off < 0 || off > 0.9) {
			return nil, fmt.Errorf("monCurve styles need %s >= 1 and 0 <= offset <= 0.9", gname)
		}
		for _, c := range chs {
			o.Gamma[c], o.Offset[c], o.Ident[c] = g, off, false
		}
	}
	if !found {
		return nil, fmt.Errorf("no %s element", pname)
	}
	o.init()
	return []Op{o}, nil
}
