// Package recipe defines the edit recipe: one JSON document that holds
// everything needed to replay an edit — render parameters, geometry, raw
// development options and output options. Agents save a recipe once and
// apply it to any number of pictures, so it must be self-describing,
// strict (unknown names are errors, caught before any pixel is touched)
// and forgiving in form (a plain params object is also a valid recipe).
//
//	{
//	  "look": "warm-portrait",
//	  "preset": "presets/classic.xmp",
//	  "params": {"exposure": 0.4, "temp": 8, "curves": {"rgb": [[0,0.03],[1,1]]}},
//	  "rotate": 90, "angle": -1.2,
//	  "crop": {"aspect": "4:5"},
//	  "resize": {"long": 2048},
//	  "raw": {"wb": "camera", "demosaic": "", "highlights": "", "base": ""},
//	  "output": {"format": "jpeg", "quality": 92, "max_bytes": 800000}
//	}
//
// Top-level keys that are not recipe keys are taken as render parameters,
// and geometry keys found inside "params" are moved to the geometry, so
// `{"exposure": 0.3, "resize": {"long": 1024}}` is a complete recipe.
package recipe

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/lostsh/pixclia/internal/develop"
	"github.com/lostsh/pixclia/internal/geom"
	"github.com/lostsh/pixclia/internal/preset"
	"github.com/lostsh/pixclia/internal/render"
)

// Raw holds raw development options (passed to develop.Options).
type Raw struct {
	Demosaic   string  `json:"demosaic,omitempty"`
	WB         string  `json:"wb,omitempty"`
	Tint       float64 `json:"tint,omitempty"`
	Highlights string  `json:"highlights,omitempty"`
	Base       string  `json:"base,omitempty"`
}

// Output holds output options.
type Output struct {
	// Format: "jpeg", "png" or a registered format such as "tiff". Empty
	// means: from the output file extension (JPEG if none).
	Format string `json:"format,omitempty"`
	// Quality is the JPEG quality 1..100 (default 95).
	Quality int `json:"quality,omitempty"`
	// Depth is 8 (default) or 16 (PNG/TIFF only).
	Depth int `json:"depth,omitempty"`
	// MaxDim caps the long edge of the output (downscale only), applied
	// after the recipe's own resize.
	MaxDim int `json:"max_dim,omitempty"`
	// MaxBytes, for JPEG, lowers the quality (never below 50) until the
	// file fits. 0 means no limit.
	MaxBytes int64 `json:"max_bytes,omitempty"`
	// ColorSpace of the output: "srgb" (default). Other spaces become
	// available when an ICC conversion is registered (see
	// SupportedColorSpaces).
	ColorSpace string `json:"color_space,omitempty"`
	// Subsampling is the JPEG chroma subsampling: "420" (default) or
	// "444" when the JPEG encoder supports it (SupportedSubsampling).
	Subsampling string `json:"subsampling,omitempty"`
	// Progressive asks for a progressive JPEG when supported.
	Progressive bool `json:"progressive,omitempty"`
}

// Integration points: the output features an encoder or colour engine
// provides. Package main (or an encoder's init) extends these when the
// support is linked in; validation rejects anything not listed so a
// recipe never silently produces something other than what it asked for.
var (
	SupportedColorSpaces = map[string]bool{"srgb": true}
	SupportedSubsampling = map[string]bool{"420": true}
	ProgressiveJPEG      = false
	// Formats maps an output format name to its file extensions: JPEG
	// and PNG (8/16-bit) are built in, TIFF (8/16-bit) is registered by
	// package imageio; further encoders add theirs.
	Formats = map[string][]string{"jpeg": {".jpg", ".jpeg"}, "png": {".png"}, "tiff": {".tif", ".tiff"}}
)

// Recipe is a complete, replayable edit.
type Recipe struct {
	Doc    string                     `json:"_doc,omitempty"`
	Look   string                     `json:"look,omitempty"`
	Preset string                     `json:"preset,omitempty"`
	Params map[string]json.RawMessage `json:"params,omitempty"`
	geom.Spec
	Raw    *Raw    `json:"raw,omitempty"`
	Output *Output `json:"output,omitempty"`
}

var geometryKeys = []string{"rotate", "flip", "angle", "crop", "resize"}

// recipeKeys are the top-level keys that are not render parameters.
var recipeKeys = []string{"_doc", "description", "$schema", "version", "look", "preset", "params", "raw", "output", "geometry"}

// IsGeometryKey reports whether name is a geometry key.
func IsGeometryKey(name string) bool { return slices.Contains(geometryKeys, name) }

// Parse reads a recipe (or a plain params object).
func Parse(data []byte) (*Recipe, error) {
	var top map[string]json.RawMessage
	dec := json.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(&top); err != nil {
		return nil, fmt.Errorf("recipe: %w", err)
	}
	if top == nil {
		return nil, fmt.Errorf("recipe: want a JSON object")
	}
	r := &Recipe{Params: map[string]json.RawMessage{}}
	str := func(k string, dst *string) error {
		if v, ok := top[k]; ok {
			if err := json.Unmarshal(v, dst); err != nil {
				return fmt.Errorf("recipe: %s must be a string", k)
			}
		}
		return nil
	}
	for _, k := range []struct {
		k string
		d *string
	}{{"_doc", &r.Doc}, {"look", &r.Look}, {"preset", &r.Preset}} {
		if err := str(k.k, k.d); err != nil {
			return nil, err
		}
	}
	if v, ok := top["params"]; ok {
		if err := strictUnmarshal(v, &r.Params); err != nil {
			return nil, fmt.Errorf("recipe: params: %w", err)
		}
	}
	if v, ok := top["raw"]; ok {
		r.Raw = &Raw{}
		if err := strictUnmarshal(v, r.Raw); err != nil {
			return nil, fmt.Errorf("recipe: raw: %w", err)
		}
	}
	if v, ok := top["output"]; ok {
		r.Output = &Output{}
		if err := strictUnmarshal(v, r.Output); err != nil {
			return nil, fmt.Errorf("recipe: output: %w", err)
		}
	}
	geo := map[string]json.RawMessage{}
	if v, ok := top["geometry"]; ok {
		if err := json.Unmarshal(v, &geo); err != nil {
			return nil, fmt.Errorf("recipe: geometry: %w", err)
		}
	}
	for k, v := range top {
		switch {
		case IsGeometryKey(k):
			geo[k] = v
		case !slices.Contains(recipeKeys, k):
			r.Params[k] = v // plain params object
		}
	}
	for k, v := range r.Params {
		if IsGeometryKey(k) {
			geo[k] = v
			delete(r.Params, k)
		}
	}
	if len(geo) > 0 {
		b, _ := json.Marshal(geo)
		if err := strictUnmarshal(b, &r.Spec); err != nil {
			return nil, fmt.Errorf("recipe: geometry: %w", err)
		}
	}
	if len(r.Params) == 0 {
		r.Params = nil
	}
	return r, nil
}

func strictUnmarshal(data []byte, v any) error {
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	return d.Decode(v)
}

// Load reads a recipe file. Relative lut, hald and preset paths are
// resolved against the recipe's directory when the file exists there, so
// a recipe saved next to its LUT can be replayed from anywhere; otherwise
// they stay relative to the current directory.
func Load(path string) (*Recipe, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	r, err := Parse(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	r.ResolvePaths(filepath.Dir(path))
	return r, nil
}

// ResolvePaths rewrites relative file references found under dir.
func (r *Recipe) ResolvePaths(dir string) {
	fix := func(p string) string {
		if p == "" || filepath.IsAbs(p) {
			return p
		}
		if c := filepath.Join(dir, p); fileExists(c) {
			return c
		}
		return p
	}
	r.Preset = fix(r.Preset)
	for _, k := range []string{"lut", "hald"} {
		if v, ok := r.Params[k]; ok {
			var s string
			if json.Unmarshal(v, &s) == nil {
				r.Params[k], _ = json.Marshal(fix(s))
			}
		}
	}
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

// Clone returns a deep copy.
func (r *Recipe) Clone() *Recipe {
	if r == nil {
		return &Recipe{}
	}
	c := *r
	c.Params = maps.Clone(r.Params)
	if r.Raw != nil {
		x := *r.Raw
		c.Raw = &x
	}
	if r.Output != nil {
		x := *r.Output
		c.Output = &x
	}
	if r.Crop != nil {
		x := *r.Crop
		c.Crop = &x
	}
	if r.Resize != nil {
		x := *r.Resize
		c.Resize = &x
	}
	return &c
}

// Merge returns base overridden by every field set in o: parameters key
// by key (a curves object replaces the whole curves), geometry and raw
// and output fields one by one.
func Merge(base, o *Recipe) *Recipe {
	r := base.Clone()
	if o == nil {
		return r
	}
	if o.Doc != "" {
		r.Doc = o.Doc
	}
	if o.Look != "" {
		r.Look = o.Look
	}
	if o.Preset != "" {
		r.Preset = o.Preset
	}
	if len(o.Params) > 0 && r.Params == nil {
		r.Params = map[string]json.RawMessage{}
	}
	maps.Copy(r.Params, o.Params)
	if o.Rotate != 0 {
		r.Rotate = o.Rotate
	}
	if o.Flip != "" {
		r.Flip = o.Flip
	}
	if o.Angle != 0 {
		r.Angle = o.Angle
	}
	if o.Crop != nil {
		x := *o.Crop
		r.Crop = &x
	}
	if o.Resize != nil {
		x := *o.Resize
		r.Resize = &x
	}
	if o.Raw != nil {
		if r.Raw == nil {
			r.Raw = &Raw{}
		}
		mergeNonZero(r.Raw, o.Raw)
	}
	if o.Output != nil {
		if r.Output == nil {
			r.Output = &Output{}
		}
		mergeNonZero(r.Output, o.Output)
	}
	return r
}

// mergeNonZero copies the non-zero fields of src into dst through a JSON
// round trip (both structs use omitempty, so only set fields travel).
func mergeNonZero(dst, src any) {
	b, _ := json.Marshal(src)
	_ = json.Unmarshal(b, dst)
}

// SetParam stores one parameter given as text (the --set syntax). Text
// parameters stay strings; geometry keys rotate, flip, angle, resize and
// aspect are routed to the geometry; anything else must be a number.
func (r *Recipe) SetParam(name, value string) error {
	name, value = strings.TrimSpace(name), strings.TrimSpace(value)
	switch name {
	case "rotate":
		v, err := strconv.Atoi(value)
		if err != nil {
			return fmt.Errorf("rotate %q: want 0, 90, 180 or 270", value)
		}
		r.Rotate = v
		return nil
	case "flip":
		r.Flip = value
		return nil
	case "angle":
		v, err := strconv.ParseFloat(value, 64)
		if err != nil {
			return fmt.Errorf("angle %q: want degrees", value)
		}
		r.Angle = v
		return nil
	case "resize":
		rs, err := geom.ParseResize(value)
		if err != nil {
			return err
		}
		r.Resize = rs
		return nil
	case "aspect":
		if r.Crop == nil {
			r.Crop = &geom.Crop{}
		}
		r.Crop.Aspect = value
		return nil
	case "crop":
		c, err := ParseCrop(value)
		if err != nil {
			return err
		}
		r.Crop = c
		return nil
	}
	if r.Params == nil {
		r.Params = map[string]json.RawMessage{}
	}
	if slices.Contains(render.StringParams, name) {
		r.Params[name], _ = json.Marshal(value)
		return nil
	}
	f, err := strconv.ParseFloat(value, 64)
	if err != nil {
		return fmt.Errorf("bad value for %s: %q is not a number", name, value)
	}
	r.Params[name], _ = json.Marshal(f)
	return nil
}

// SetString applies "name=value,name=value" (the --set syntax).
func (r *Recipe) SetString(list string) error {
	for _, kv := range strings.Split(list, ",") {
		if strings.TrimSpace(kv) == "" {
			continue
		}
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			return fmt.Errorf("bad --set entry %q (want name=value)", kv)
		}
		if err := r.SetParam(k, v); err != nil {
			return err
		}
	}
	return nil
}

// ParseCrop parses the CLI crop forms: "l,t,r,b" as fractions, or
// "px:x,y,w,h" in pixels, optionally followed by "@W:H" for an aspect
// ratio inside the selection (e.g. "0,0,1,0.8@16:9", or "@1:1" alone).
func ParseCrop(s string) (*geom.Crop, error) {
	c := &geom.Crop{}
	body, aspect, _ := strings.Cut(strings.TrimSpace(s), "@")
	c.Aspect = aspect
	bad := fmt.Errorf("crop %q: want l,t,r,b fractions, px:x,y,w,h or @W:H", s)
	if body != "" {
		px := strings.HasPrefix(body, "px:")
		parts := strings.Split(strings.TrimPrefix(body, "px:"), ",")
		if len(parts) != 4 {
			return nil, bad
		}
		var f [4]float64
		for i, p := range parts {
			v, err := strconv.ParseFloat(strings.TrimSpace(p), 64)
			if err != nil {
				return nil, bad
			}
			f[i] = v
		}
		if px {
			c.Px = &[4]int{int(f[0]), int(f[1]), int(f[2]), int(f[3])}
		} else {
			c.Rect = &f
		}
	}
	return c, c.Validate()
}

// Compiled is a validated recipe ready to run.
type Compiled struct {
	Params   *render.Params
	Geometry geom.Spec
	Raw      develop.Options
	Output   Output
	Warnings []string // preset conversion notes
}

// Compile validates everything and builds the render parameters. The
// preset (if any) is applied first, then Params on top of it.
func (r *Recipe) Compile() (*Compiled, error) {
	c := &Compiled{Params: render.NewParams(), Geometry: r.Spec}
	merged := map[string]json.RawMessage{}
	if r.Preset != "" {
		res, err := ImportPreset(r.Preset)
		if err != nil {
			return nil, err
		}
		for k, v := range res.Params {
			merged[k], _ = json.Marshal(v)
		}
		c.Warnings = append(c.Warnings, res.Warnings...)
	}
	maps.Copy(merged, r.Params)
	if len(merged) > 0 {
		// lut and hald exclude each other; a recipe param must be able
		// to replace the preset's choice, so drop the other one.
		if _, ok := r.Params["lut"]; ok {
			delete(merged, "hald")
		} else if _, ok := r.Params["hald"]; ok {
			delete(merged, "lut")
		}
		b, _ := json.Marshal(merged)
		if err := c.Params.SetJSON(b); err != nil {
			return nil, err
		}
	}
	if err := r.Spec.Validate(); err != nil {
		return nil, err
	}
	if r.Raw != nil {
		c.Raw = develop.Options{Demosaic: r.Raw.Demosaic, WB: r.Raw.WB, Tint: r.Raw.Tint,
			Highlights: r.Raw.Highlights, Base: r.Raw.Base}
		if r.Raw.Tint < -100 || r.Raw.Tint > 100 {
			return nil, fmt.Errorf("raw.tint %g out of range [-100, 100]", r.Raw.Tint)
		}
	}
	if r.Output != nil {
		c.Output = *r.Output
	}
	if err := c.Output.validate(); err != nil {
		return nil, err
	}
	return c, nil
}

func (o *Output) validate() error {
	if o.Quality == 0 {
		o.Quality = 95
	}
	if o.Depth == 0 {
		o.Depth = 8
	}
	if o.Quality < 1 || o.Quality > 100 {
		return fmt.Errorf("output.quality %d outside 1..100", o.Quality)
	}
	if o.Depth != 8 && o.Depth != 16 {
		return fmt.Errorf("output.depth %d: want 8 or 16", o.Depth)
	}
	if o.Format != "" {
		o.Format = NormaliseFormat(o.Format)
		if _, ok := Formats[o.Format]; !ok {
			return fmt.Errorf("output.format %q: want one of %s", o.Format, strings.Join(FormatNames(), ", "))
		}
	}
	if o.MaxDim < 0 || o.MaxBytes < 0 {
		return fmt.Errorf("output.max_dim and output.max_bytes must be >= 0")
	}
	cs := strings.ToLower(o.ColorSpace)
	if cs != "" && !SupportedColorSpaces[cs] {
		return fmt.Errorf("output.color_space %q not supported (supported: %s)", o.ColorSpace, strings.Join(slices.Sorted(maps.Keys(SupportedColorSpaces)), ", "))
	}
	if o.Subsampling != "" && !SupportedSubsampling[o.Subsampling] {
		return fmt.Errorf("output.subsampling %q not supported by the JPEG encoder (supported: %s)", o.Subsampling, strings.Join(slices.Sorted(maps.Keys(SupportedSubsampling)), ", "))
	}
	if o.Progressive && !ProgressiveJPEG {
		return fmt.Errorf("output.progressive: the JPEG encoder does not support progressive output")
	}
	return nil
}

// NormaliseFormat maps aliases ("jpg", "JPEG", "tif") to format names.
func NormaliseFormat(f string) string {
	f = strings.ToLower(strings.TrimPrefix(f, "."))
	switch f {
	case "jpg":
		return "jpeg"
	case "tif":
		return "tiff"
	}
	return f
}

// FormatNames lists the output formats, sorted.
func FormatNames() []string { return slices.Sorted(maps.Keys(Formats)) }

// FormatForPath returns the output format implied by a file name, "" if
// the extension is not a known output format.
func FormatForPath(path string) string {
	ext := strings.ToLower(filepath.Ext(path))
	for f, exts := range Formats {
		if slices.Contains(exts, ext) {
			return f
		}
	}
	return ""
}

// Ext returns the canonical extension of a format (".jpg" for jpeg).
func Ext(format string) string {
	if e := Formats[NormaliseFormat(format)]; len(e) > 0 {
		return e[0]
	}
	return ".jpg"
}

// CheckOutputPath checks that the output path and the format agree, and
// returns the format to write.
func (o *Output) CheckOutputPath(path string) (string, error) {
	pf := FormatForPath(path)
	switch {
	case o.Format != "" && pf != "" && pf != o.Format:
		return "", fmt.Errorf("%s: extension does not match output.format %s", path, o.Format)
	case o.Format != "":
		pf = o.Format
	case pf == "":
		pf = "jpeg"
	}
	if o.Depth == 16 && pf == "jpeg" {
		return "", fmt.Errorf("%s: depth 16 needs a PNG (or TIFF) output", path)
	}
	return pf, nil
}

// ImportPreset reads a preset in any format package preset imports
// (.xmp, .lrtemplate, .pp3, .costyle, .dtstyle).
func ImportPreset(path string) (*preset.Result, error) { return preset.Import(path) }

// MarshalJSON writes the recipe with geometry keys at the top level and
// params sorted, so saved recipes diff cleanly.
func (r *Recipe) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteString("{")
	first := true
	put := func(k string, v any) {
		data, err := json.Marshal(v)
		if err != nil {
			return
		}
		if !first {
			b.WriteString(",")
		}
		first = false
		fmt.Fprintf(&b, "%q:%s", k, data)
	}
	if r.Doc != "" {
		put("_doc", r.Doc)
	}
	if r.Look != "" {
		put("look", r.Look)
	}
	if r.Preset != "" {
		put("preset", r.Preset)
	}
	if len(r.Params) > 0 {
		keys := slices.Collect(maps.Keys(r.Params))
		sort.Strings(keys)
		var pb bytes.Buffer
		pb.WriteString("{")
		for i, k := range keys {
			if i > 0 {
				pb.WriteString(",")
			}
			fmt.Fprintf(&pb, "%q:%s", k, r.Params[k])
		}
		pb.WriteString("}")
		put("params", json.RawMessage(pb.Bytes()))
	}
	if r.Rotate != 0 {
		put("rotate", r.Rotate)
	}
	if r.Flip != "" {
		put("flip", r.Flip)
	}
	if r.Angle != 0 {
		put("angle", r.Angle)
	}
	if r.Crop != nil {
		put("crop", r.Crop)
	}
	if r.Resize != nil {
		put("resize", r.Resize)
	}
	if r.Raw != nil && *r.Raw != (Raw{}) {
		put("raw", r.Raw)
	}
	if r.Output != nil && *r.Output != (Output{}) {
		put("output", r.Output)
	}
	b.WriteString("}")
	return b.Bytes(), nil
}

// ParamsFromMap converts a map of plain values to recipe params.
func ParamsFromMap(m map[string]any) map[string]json.RawMessage {
	out := make(map[string]json.RawMessage, len(m))
	for k, v := range m {
		out[k], _ = json.Marshal(v)
	}
	return out
}
