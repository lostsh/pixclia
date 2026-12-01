package main

import (
	"fmt"
	"io"
	"maps"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"

	"github.com/lostsh/rawroom/internal/analyze"
	"github.com/lostsh/rawroom/internal/lut"
	"github.com/lostsh/rawroom/internal/raw"
	"github.com/lostsh/rawroom/internal/recipe"
	"github.com/lostsh/rawroom/internal/render"
)

// paramsSchema builds the JSON Schema of the params object from the
// render registry, so ranges in the schema are exactly what validation
// enforces.
func paramsSchema() map[string]any {
	props := map[string]any{}
	point := map[string]any{"type": "array", "items": map[string]any{"type": "number", "minimum": 0, "maximum": 1}, "minItems": 2, "maxItems": 2}
	curve := map[string]any{"type": "array", "items": point}
	for _, pi := range render.Describe() {
		d := pi.Doc
		if pi.Unit != "" {
			d += " [" + pi.Unit + "]"
		}
		switch pi.Type {
		case "number":
			props[pi.Name] = map[string]any{"type": "number", "minimum": *pi.Min, "maximum": *pi.Max, "default": pi.Default, "description": d}
		case "string":
			s := map[string]any{"type": "string", "description": d}
			if pi.Name == "lutInterp" {
				s["enum"] = []string{"tetrahedral", "trilinear"}
			}
			props[pi.Name] = s
		case "curves":
			props[pi.Name] = map[string]any{"type": "object", "description": d, "additionalProperties": false,
				"properties": map[string]any{"rgb": curve, "r": curve, "g": curve, "b": curve}}
		}
	}
	return map[string]any{"type": "object", "additionalProperties": false, "properties": props,
		"description": "render parameters; every slider defaults to no change"}
}

func recipeSchema() map[string]any {
	crop := map[string]any{"type": "object", "additionalProperties": false,
		"description": "crop of the rotated/straightened frame: rect (fractions) or px, optionally with aspect",
		"properties": map[string]any{
			"rect":   map[string]any{"type": "array", "items": map[string]any{"type": "number", "minimum": 0, "maximum": 1}, "minItems": 4, "maxItems": 4, "description": "[left, top, right, bottom] fractions"},
			"px":     map[string]any{"type": "array", "items": map[string]any{"type": "integer", "minimum": 0}, "minItems": 4, "maxItems": 4, "description": "[x, y, width, height] pixels"},
			"aspect": map[string]any{"type": "string", "description": "W:H such as 3:2, 16:9, 1:1, 4:5 (largest centred crop)"},
		}}
	resize := map[string]any{"type": "object", "additionalProperties": false,
		"description": "output size; set one of long, short, width/height, scale. Downscale only unless upscale is true",
		"properties": map[string]any{
			"long": map[string]any{"type": "integer", "minimum": 1}, "short": map[string]any{"type": "integer", "minimum": 1},
			"width": map[string]any{"type": "integer", "minimum": 1}, "height": map[string]any{"type": "integer", "minimum": 1},
			"scale":   map[string]any{"type": "number", "exclusiveMinimum": 0, "maximum": 16},
			"fit":     map[string]any{"enum": []string{"inside", "cover", "exact"}},
			"filter":  map[string]any{"enum": []string{"lanczos", "bilinear", "box", "auto"}},
			"upscale": map[string]any{"type": "boolean"},
		}}
	rawS := map[string]any{"type": "object", "additionalProperties": false, "description": "raw development (raw inputs only)",
		"properties": map[string]any{
			"demosaic":   map[string]any{"type": "string", "description": `"" best, "half" fastest (half size), "bilinear", or a named algorithm`},
			"wb":         map[string]any{"type": "string", "description": `"camera" (as shot), "auto", "daylight", or kelvin such as "5200"`},
			"tint":       map[string]any{"type": "number", "minimum": -100, "maximum": 100},
			"highlights": map[string]any{"type": "string", "description": `"" reconstruct, "clip", or a named method`},
			"base":       map[string]any{"type": "string", "description": `"" camera-like base curve, "linear"`},
		}}
	output := map[string]any{"type": "object", "additionalProperties": false,
		"properties": map[string]any{
			"format":      map[string]any{"enum": recipe.FormatNames(), "description": "default: from the output extension"},
			"quality":     map[string]any{"type": "integer", "minimum": 1, "maximum": 100, "default": 95},
			"depth":       map[string]any{"enum": []int{8, 16}, "default": 8},
			"max_dim":     map[string]any{"type": "integer", "minimum": 0, "description": "cap on the output long edge (downscale only)"},
			"max_bytes":   map[string]any{"type": "integer", "minimum": 0, "description": "JPEG: lower quality (>= 50) until the file fits"},
			"color_space": map[string]any{"enum": slices.Sorted(maps.Keys(recipe.SupportedColorSpaces))},
			"subsampling": map[string]any{"enum": slices.Sorted(maps.Keys(recipe.SupportedSubsampling))},
			"progressive": map[string]any{"type": "boolean"},
		}}
	return map[string]any{
		"$schema":     "https://json-schema.org/draft/2020-12/schema",
		"$id":         "https://github.com/lostsh/rawroom/schema/recipe.json",
		"title":       "rawroom recipe",
		"description": "A replayable edit. Order: preset < params; geometry runs rotate, flip, angle, crop, resize, all before rendering. Render parameters may also be written at the top level (a plain params object is a valid recipe).",
		"type":        "object",
		"properties": map[string]any{
			"_doc":   map[string]any{"type": "string"},
			"look":   map[string]any{"type": "string", "description": "label, used by {look} in name templates"},
			"preset": map[string]any{"type": "string", "description": "Lightroom/ACR preset (.xmp, .lrtemplate) applied under params"},
			"params": map[string]any{"$ref": "#/$defs/params"},
			"rotate": map[string]any{"enum": []int{0, 90, 180, 270, -90}, "description": "clockwise degrees"},
			"flip":   map[string]any{"enum": []string{"h", "v", "hv"}},
			"angle":  map[string]any{"type": "number", "minimum": -45, "maximum": 45, "description": "straighten (degrees clockwise), auto-cropped"},
			"crop":   map[string]any{"$ref": "#/$defs/crop"},
			"resize": map[string]any{"$ref": "#/$defs/resize"},
			"raw":    map[string]any{"$ref": "#/$defs/raw"},
			"output": map[string]any{"$ref": "#/$defs/output"},
		},
		"$defs": map[string]any{"params": paramsSchema(), "crop": crop, "resize": resize, "raw": rawS, "output": output,
			"batch": batchSchema()},
	}
}

func batchSchema() map[string]any {
	jobS := map[string]any{"type": "object", "required": []string{"in"}, "additionalProperties": false,
		"properties": map[string]any{
			"in": map[string]any{"type": "string"}, "out": map[string]any{"type": "string"},
			"params":  map[string]any{"type": "object", "description": "params (and geometry) merged over the recipe"},
			"recipe":  map[string]any{"type": []string{"string", "object"}, "description": "recipe path (relative to the batch file) or inline recipe"},
			"quality": map[string]any{"type": "integer"}, "depth": map[string]any{"type": "integer"},
			"look": map[string]any{"type": "string"},
		}}
	return map[string]any{"description": "batch file: an array of jobs, or an object",
		"oneOf": []any{
			map[string]any{"type": "array", "items": jobS},
			map[string]any{"type": "object", "additionalProperties": false, "properties": map[string]any{
				"recipe":  map[string]any{"type": []string{"string", "object"}},
				"inputs":  map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "files, globs or directories"},
				"out_dir": map[string]any{"type": "string"},
				"name":    map[string]any{"type": "string", "description": "template: {name} {ext} {look} {index} {dir}"},
				"jobs":    map[string]any{"type": "array", "items": jobS},
			}},
		}}
}

func cmdSchema(e *env, args []string) error {
	p, err := newFlags().parse(args)
	if err != nil {
		return err
	}
	s := recipeSchema()
	what := "recipe"
	if len(p.pos) > 0 {
		what = p.pos[0]
	}
	e.json = true // the schema is JSON whatever the mode
	switch what {
	case "recipe":
		return e.emit(s, nil)
	case "params":
		return e.emit(paramsSchema(), nil)
	case "batch":
		return e.emit(batchSchema(), nil)
	}
	return usageErr("schema: want recipe, params or batch")
}

func cmdParams(e *env, args []string) error {
	p, err := newFlags().bool("names").parse(args)
	if err != nil {
		return err
	}
	if p.has("names") && !e.json {
		fmt.Fprintln(e.stdout, strings.Join(render.Names(), "\n")+"\ncurves\n"+strings.Join(render.StringParams, "\n"))
		return nil
	}
	ps := render.Describe()
	return e.emit(ps, func(w io.Writer) {
		for _, pi := range ps {
			rng := ""
			if pi.Min != nil {
				rng = fmt.Sprintf("%g..%g (%v)", *pi.Min, *pi.Max, pi.Default)
			}
			fmt.Fprintf(w, "%-22s %-8s %-18s %s\n", pi.Name, pi.Group, rng, pi.Doc)
		}
	})
}

// Formats lists what this build reads and writes.
type Formats struct {
	Input struct {
		Builtin       []string `json:"builtin"`
		Raw           []string `json:"raw"` // registered raw containers
		RawExtensions []string `json:"raw_extensions"`
		Note          string   `json:"note,omitempty"`
	} `json:"input"`
	Output      []string `json:"output"`
	LUT         []string `json:"lut"`
	Presets     []string `json:"presets"`
	ColorSpaces []string `json:"color_spaces"`
	JPEG        struct {
		Subsampling []string `json:"subsampling"`
		Progressive bool     `json:"progressive"`
	} `json:"jpeg"`
	Looks []string `json:"looks"`
}

func formatsInfo() *Formats {
	f := &Formats{}
	f.Input.Builtin = []string{"jpeg", "png (8/16-bit)", "tiff (8/16-bit, ICC)"}
	f.Input.Raw = raw.Formats()
	if f.Input.Raw == nil {
		f.Input.Raw = []string{}
	}
	f.Input.RawExtensions = []string{".dng", ".cr2", ".cr3", ".arw", ".rw2", ".nef", ".raf", ".orf"}
	f.Input.Note = "raw files need a registered raw decoder and raw development; `rawroom info` and `preview` use raw metadata and embedded previews"
	f.Output = recipe.FormatNames()
	f.LUT = lut.Extensions()
	f.Presets = []string{".xmp (Lightroom / Camera Raw)", ".lrtemplate", ".pp3 (RawTherapee)", ".costyle (Capture One)", ".dtstyle (darktable)"}
	f.ColorSpaces = slices.Sorted(maps.Keys(recipe.SupportedColorSpaces))
	f.JPEG.Subsampling = slices.Sorted(maps.Keys(recipe.SupportedSubsampling))
	f.JPEG.Progressive = recipe.ProgressiveJPEG
	f.Looks = analyze.LookNames()
	return f
}

func cmdFormats(e *env, args []string) error {
	if _, err := newFlags().parse(args); err != nil {
		return err
	}
	f := formatsInfo()
	return e.emit(f, func(w io.Writer) {
		fmt.Fprintf(w, "input:  %s; raw: %s\n", strings.Join(f.Input.Builtin, ", "), strings.Join(f.Input.Raw, ", "))
		fmt.Fprintf(w, "output: %s (colour spaces: %s)\n", strings.Join(f.Output, ", "), strings.Join(f.ColorSpaces, ", "))
		fmt.Fprintf(w, "lut:    %s\npreset: %s\nlooks:  %s\n", strings.Join(f.LUT, "; "), strings.Join(f.Presets, "; "), strings.Join(f.Looks, ", "))
	})
}

func versionInfo() map[string]string {
	v := version
	if bi, ok := debug.ReadBuildInfo(); ok && v == "dev" && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
		v = bi.Main.Version
	}
	return map[string]string{"version": v, "go": runtime.Version(), "os": runtime.GOOS, "arch": runtime.GOARCH}
}

func cmdVersion(e *env, args []string) error {
	v := versionInfo()
	return e.emit(v, func(w io.Writer) {
		fmt.Fprintf(w, "rawroom %s (%s %s/%s)\n", v["version"], v["go"], v["os"], v["arch"])
	})
}
