package preset

import (
	"bytes"
	"compress/zlib"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
)

// darktable styles (.dtstyle) are XML: <darktable_style><info><name>...
// </info><style><plugin>...</plugin>...</style>. Each plugin names an
// image operation (<operation>), the version of its parameter layout
// (<module>), whether it is on (<enabled>) and its parameters
// (<op_params>), which are the module's C parameter struct dumped as
// little-endian bytes, written either as hex or as "gz" + two digits +
// base64 of the zlib-compressed bytes.
//
// The few layouts decoded here are described from the published field
// lists (field order, types and version) of each module's parameters; no
// darktable code is used. A blob is decoded only when its length matches
// the layout of its version, so a changed layout is reported instead of
// being misread.

// DTPlugin is one module instance of a darktable style.
type DTPlugin struct {
	Operation string
	Version   int
	Enabled   bool
	Params    []byte
	Instance  string // multi_name, for messages
}

// ParseDTStyle reads the name and the plugins of a darktable style.
func ParseDTStyle(data []byte) (string, []DTPlugin, error) {
	root, err := parseXML(data)
	if err != nil {
		return "", nil, fmt.Errorf("dtstyle: %w", err)
	}
	ds := root.find(func(n *node) bool { return n.name.Local == "darktable_style" })
	if ds == nil {
		return "", nil, fmt.Errorf("dtstyle: no <darktable_style> root; not a darktable style")
	}
	text := func(n *node, name string) string {
		for _, c := range n.children {
			if c.name.Local == name {
				return strings.TrimSpace(c.text.String())
			}
		}
		return ""
	}
	name := ""
	if info := ds.find(func(n *node) bool { return n.name.Local == "info" }); info != nil {
		name = text(info, "name")
	}
	var plugins []DTPlugin
	style := ds.find(func(n *node) bool { return n.name.Local == "style" })
	if style == nil {
		return name, nil, fmt.Errorf("dtstyle: no <style> element")
	}
	for _, c := range style.children {
		if c.name.Local != "plugin" {
			continue
		}
		p := DTPlugin{Operation: text(c, "operation"), Instance: text(c, "multi_name")}
		p.Version, _ = strconv.Atoi(text(c, "module"))
		p.Enabled = text(c, "enabled") != "0"
		blob, err := decodeDTParams(text(c, "op_params"))
		if err != nil {
			return name, nil, fmt.Errorf("dtstyle: %s op_params: %w", p.Operation, err)
		}
		p.Params = blob
		plugins = append(plugins, p)
	}
	return name, plugins, nil
}

// decodeDTParams decodes hex or "gzNN"+base64(zlib) parameter blobs.
func decodeDTParams(s string) ([]byte, error) {
	if strings.HasPrefix(s, "gz") {
		if len(s) < 4 {
			return nil, fmt.Errorf("truncated gz blob")
		}
		z, err := base64.StdEncoding.DecodeString(s[4:])
		if err != nil {
			return nil, err
		}
		r, err := zlib.NewReader(bytes.NewReader(z))
		if err != nil {
			return nil, err
		}
		defer r.Close()
		return io.ReadAll(io.LimitReader(r, 16<<20))
	}
	return hex.DecodeString(s)
}

// f32 reads the little-endian float32 at byte offset off.
func f32(b []byte, off int) float64 {
	// Go through the shortest float32 decimal so 0.7f reads as 0.7, not
	// 0.699999988, in parameters and messages.
	v := math.Float32frombits(binary.LittleEndian.Uint32(b[off:]))
	d, _ := strconv.ParseFloat(strconv.FormatFloat(float64(v), 'g', -1, 32), 64)
	return d
}

func i32(b []byte, off int) int32 { return int32(binary.LittleEndian.Uint32(b[off:])) }

// ConvertDTStyle maps a darktable style to pixclia parameters.
func ConvertDTStyle(data []byte) (*Result, error) {
	name, plugins, err := ParseDTStyle(data)
	if err != nil {
		return nil, err
	}
	b := newBuilder(name)
	for _, p := range plugins {
		label := p.Operation
		if p.Instance != "" && p.Instance != "0" {
			label += " (" + p.Instance + ")"
		}
		if !p.Enabled {
			b.neutral = append(b.neutral, label+" (disabled)")
			continue
		}
		n := len(p.Params)
		notDecoded := func() {
			b.warn("darktable module %s version %d: %d-byte parameters not decoded (unknown layout); ignored", label, p.Version, n)
		}
		switch p.Operation {
		case "exposure":
			// v5: int32 mode, float black, exposure, deflicker percentile,
			// deflicker target level; v6 adds int32 compensate_exposure_bias.
			if !(p.Version == 5 && n == 20 || p.Version == 6 && n == 24) {
				notDecoded()
				continue
			}
			if i32(p.Params, 0) != 0 {
				b.warn("darktable exposure in deflicker (automatic) mode not supported; its exposure value is used")
			}
			b.set("exposure", f32(p.Params, 8), "exposure.exposure")
			if bl := f32(p.Params, 4); bl != 0 {
				b.warn("unsupported: exposure black level correction %g (raise blacks/curves instead)", bl)
			}
			if p.Version == 6 && i32(p.Params, 20) != 0 {
				b.warn("darktable exposure compensates the camera exposure bias; pixclia does not, so add the camera's bias to exposure by hand")
			}
		case "colisa":
			// float contrast, brightness, saturation, each -1..1.
			if n != 12 {
				notDecoded()
				continue
			}
			c, br, s := f32(p.Params, 0), f32(p.Params, 4), f32(p.Params, 8)
			b.set("contrast", c*100, "colisa.contrast")
			b.set("saturation", s*100, "colisa.saturation")
			if c != 0 || s != 0 {
				b.warn("darktable contrast/saturation (colisa) mapped to contrast=%.0f, saturation=%.0f (approximate)", c*100, s*100)
			}
			if br != 0 {
				b.warn("unsupported: colisa brightness %g (use exposure or a tone curve)", br)
			}
		case "vibrance":
			// float amount, in percent (older styles store 0..1).
			if n != 4 {
				notDecoded()
				continue
			}
			a := f32(p.Params, 0)
			if a <= 1 {
				a *= 100
			}
			b.set("vibrance", a, "vibrance.amount")
			b.warn("darktable vibrance %.0f %% mapped to vibrance (approximate)", a)
		case "velvia":
			// float strength (percent), float bias.
			if n != 8 {
				notDecoded()
				continue
			}
			s := f32(p.Params, 0)
			b.set("vibrance", s, "velvia.strength")
			b.warn("darktable velvia strength %.0f approximated as vibrance (mid-tones bias %g not modelled)", s, f32(p.Params, 4))
		case "monochrome":
			b.res.Params["bw"] = 1.0
			b.warn("darktable monochrome mapped to bw=1 (its colour filter is not modelled)")
		case "sharpen":
			// float radius, amount, threshold.
			if n != 12 {
				notDecoded()
				continue
			}
			r, a := f32(p.Params, 0), f32(p.Params, 4)
			b.set("sharpRadius", r, "sharpen.radius")
			b.set("sharpAmount", a*100, "sharpen.amount")
			b.warn("darktable sharpen radius %g amount %g approximated as sharpRadius/sharpAmount=%g (threshold %g not modelled)", r, a, a*100, f32(p.Params, 8))
		case "grain":
			// int32 channel, float scale, strength, [midtones bias].
			if n != 12 && n != 16 {
				notDecoded()
				continue
			}
			s := f32(p.Params, 8)
			b.set("grainAmount", s, "grain.strength")
			b.warn("darktable grain strength %g mapped to grainAmount (coarseness %g and channel not modelled)", s, f32(p.Params, 4))
		case "lut3d":
			// char filepath[512] first, relative to darktable's LUT folder.
			if n < 512 {
				notDecoded()
				continue
			}
			path := string(p.Params[:512])
			if i := strings.IndexByte(path, 0); i >= 0 {
				path = path[:i]
			}
			b.warn("darktable lut3d uses %q (relative to darktable's 3D LUT folder; colour space settings not known); set lut=<path to the .cube> or hald=<path to the .png> yourself", path)
		default:
			b.warn("unsupported: darktable module %s (enabled)", label)
		}
	}
	return b.finish(), nil
}
