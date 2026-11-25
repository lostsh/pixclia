package lut

import (
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// ParseCDL reads an ASC Color Decision List correction (ASC CDL v1.2)
// from any of its XML containers: a single ColorCorrection (.cc), a
// ColorCorrectionCollection (.ccc) or a ColorDecisionList (.cdl). id
// selects a correction by its id attribute; "" takes the first one.
//
// The correction is out = clamp(in·slope + offset)^power, then saturation
// around Rec.709 luma, clamped to [0,1] (the v1.2 "Fwd" style). Element
// names follow the spec (SOPNode, SatNode) and the spellings seen in the
// wild (SATNode, ASC_SOP, ASC_SAT).
func ParseCDL(data []byte, id string) (*LUT, error) {
	root, err := parseXMLTree(data)
	if err != nil {
		return nil, fmt.Errorf("cdl: %w", err)
	}
	var all []*xnode
	var walk func(n *xnode)
	walk = func(n *xnode) {
		if n.name == "ColorCorrection" {
			all = append(all, n)
			return
		}
		for _, c := range n.children {
			walk(c)
		}
	}
	walk(root)
	if len(all) == 0 {
		return nil, fmt.Errorf("cdl: no ColorCorrection element")
	}
	cc := all[0]
	if id != "" {
		cc = nil
		var ids []string
		for _, n := range all {
			ids = append(ids, n.attr["id"])
			if n.attr["id"] == id {
				cc = n
			}
		}
		if cc == nil {
			return nil, fmt.Errorf("cdl: no ColorCorrection with id %q (have %s)", id, strings.Join(ids, ", "))
		}
	}
	c, err := cdlFromNode(cc)
	if err != nil {
		return nil, fmt.Errorf("cdl: %w", err)
	}
	c.ID = cc.attr["id"]
	l := &LUT{Title: c.ID, Pre: []Op{c}}
	if d := cc.find("Description"); d != nil && l.Title == "" {
		l.Title = d.str()
	}
	return l, nil
}

// cdlFromNode reads the SOP and saturation children of a ColorCorrection
// or CLF ASC_CDL element. Missing nodes keep their identity values.
func cdlFromNode(n *xnode) (*CDL, error) {
	c := NewCDL()
	sop := n.child("SOPNode")
	if sop == nil {
		sop = n.child("ASC_SOP")
	}
	if sop != nil {
		for _, f := range []struct {
			name string
			dst  *[3]float32
		}{{"Slope", &c.Slope}, {"Offset", &c.Offset}, {"Power", &c.Power}} {
			e := sop.child(f.name)
			if e == nil {
				continue
			}
			v, err := e.numbers()
			if err != nil || len(v) != 3 {
				return nil, fmt.Errorf("%s: want three numbers, got %q", f.name, e.str())
			}
			for i := range v {
				f.dst[i] = float32(v[i])
			}
		}
		for i := 0; i < 3; i++ {
			if c.Slope[i] < 0 || c.Power[i] <= 0 {
				return nil, fmt.Errorf("slope must be >= 0 and power > 0, got slope %v power %v", c.Slope, c.Power)
			}
		}
	}
	sat := n.child("SatNode")
	if sat == nil {
		sat = n.child("SATNode")
	}
	if sat == nil {
		sat = n.child("ASC_SAT")
	}
	if sat != nil {
		e := sat.child("Saturation")
		if e == nil {
			return nil, fmt.Errorf("SatNode without Saturation")
		}
		v, err := e.numbers()
		if err != nil || len(v) != 1 || v[0] < 0 {
			return nil, fmt.Errorf("Saturation: want one number >= 0, got %q", e.str())
		}
		c.Sat = float32(v[0])
	}
	if sop == nil && sat == nil {
		return nil, fmt.Errorf("ColorCorrection has neither SOPNode nor SatNode")
	}
	return c, nil
}

// ParseLook reads an IRIDAS (SpeedGrade) .look file's baked 3D table:
//
//	<look> ... <LUT><size>"N"</size><data>"hex..."</data></LUT></look>
//
// The data is N³ RGB triples of little-endian IEEE float32, each written
// as 8 hex digits, red changing fastest, over a [0,1] input domain.
// Looks without a baked LUT section (only shader settings) are rejected.
func ParseLook(data []byte) (*LUT, error) {
	root, err := parseXMLTree(data)
	if err != nil {
		return nil, fmt.Errorf("look: %w", err)
	}
	lt := root.find("LUT")
	if lt == nil || lt.child("size") == nil || lt.child("data") == nil {
		return nil, fmt.Errorf("look: no <LUT><size>/<data> section (looks without a baked LUT are not supported)")
	}
	n, err := strconv.Atoi(strings.Trim(lt.child("size").str(), "\" \t\r\n"))
	if err != nil || n < 2 || n > 256 {
		return nil, fmt.Errorf("look: bad size %q", lt.child("size").str())
	}
	hx := strings.Map(func(r rune) rune {
		if r == '"' || r == ' ' || r == '\t' || r == '\n' || r == '\r' {
			return -1
		}
		return r
	}, lt.child("data").text.String())
	raw, err := hex.DecodeString(hx)
	if err != nil {
		return nil, fmt.Errorf("look: data is not hex: %w", err)
	}
	want := 3 * n * n * n
	if len(raw) != 4*want {
		return nil, fmt.Errorf("look: data has %d floats, want %d", len(raw)/4, want)
	}
	d := make([]float32, want)
	for i := range d {
		v := math.Float32frombits(binary.LittleEndian.Uint32(raw[4*i:]))
		if !finite(float64(v)) {
			return nil, fmt.Errorf("look: value %d is not finite", i)
		}
		d[i] = v
	}
	t := &Table3D{N: n, Data: d}
	t.Min, t.Max = unit()
	return &LUT{T3: t}, nil
}
