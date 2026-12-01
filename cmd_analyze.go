package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/lostsh/rawroom/internal/analyze"
	"github.com/lostsh/rawroom/internal/develop"
	"github.com/lostsh/rawroom/internal/geom"
	"github.com/lostsh/rawroom/internal/imageio"
	"github.com/lostsh/rawroom/internal/raster"
	"github.com/lostsh/rawroom/internal/recipe"
)

// loadSmall decodes a picture for measurement: the decoder may return a
// reduced image (DCT scaling, half-size raw), and the result is then
// area-resized so its long edge is at most maxDim (0 = full size). It
// also returns the long edge of the source.
func loadSmall(path string, maxDim int, rawOpt develop.Options) (*raster.Image, int, error) {
	sw, sh := decodeConfig(path)
	img, err := imageio.LoadWith(path, imageio.LoadOptions{MaxDim: maxDim, Raw: rawOpt})
	if err != nil {
		return nil, 0, err
	}
	src := max(sw, sh)
	if src == 0 {
		src = max(img.W, img.H)
	}
	return geom.Fit(img, maxDim, ""), src, nil
}

// AnalyzeResult is one file's analysis.
type AnalyzeResult struct {
	File       string `json:"file"`
	SourceLong int    `json:"source_long_edge"`
	*analyze.Report
}

func analyzeFile(path string, maxDim int, face *[4]float64, noSkin bool) (*AnalyzeResult, error) {
	img, src, err := loadSmall(path, maxDim, develop.Options{})
	if err != nil {
		return nil, err
	}
	rep := analyze.Analyze(img, analyze.Options{Face: face, NoSkin: noSkin, SourceLong: src})
	return &AnalyzeResult{File: path, SourceLong: src, Report: rep}, nil
}

func cmdAnalyze(e *env, args []string) error {
	p, err := newFlags().value("max-dim", "face").bool("no-skin").parse(args)
	if err != nil {
		return err
	}
	if len(p.pos) == 0 {
		return usageErr("analyze: no files")
	}
	files, err := expandInputs(p.pos)
	if err != nil {
		return err
	}
	maxDim, err := p.int("max-dim", 1024)
	if err != nil {
		return err
	}
	var face *[4]float64
	if s := p.str("face"); s != "" {
		if face, err = parseBox(s); err != nil {
			return err
		}
	}
	var res []*AnalyzeResult
	for _, f := range files {
		r, err := analyzeFile(f, maxDim, face, p.has("no-skin"))
		if err != nil {
			return err
		}
		res = append(res, r)
	}
	text := func(w io.Writer) {
		for _, r := range res {
			fmt.Fprintf(w, "%s (%dx%d analysed)\n", r.File, r.Width, r.Height)
			fmt.Fprintf(w, "  luma p01 %.2f p50 %.2f p99 %.2f  key %+.2f EV  clip hi %.2f%% lo %.2f%%\n",
				r.Luma.P01, r.Luma.P50, r.Luma.P99, r.KeyEV, 100*r.Clip.Highlights, 100*r.Clip.Shadows)
			fmt.Fprintf(w, "  cast %s (a* %.1f b* %.1f)  saturation %.2f  colourfulness %.0f  sharpness %.1f  noise %.1f\n",
				r.Cast.Verdict, r.Cast.A, r.Cast.B, r.Sat.Mean, r.Sat.Colourfulness, r.Detail.Sharpness, r.Detail.Noise)
			if r.Skin != nil {
				fmt.Fprintf(w, "  skin (%s) box %v L %.2f hue %.0f sat %.2f\n", r.Skin.Source, r.Skin.Box, r.Skin.L, r.Skin.Hue, r.Skin.Sat)
			}
			var sw []string
			for _, d := range r.Dominant {
				sw = append(sw, fmt.Sprintf("%s %s %.0f%%", d.Hex, d.Name, 100*d.Share))
			}
			fmt.Fprintf(w, "  colours: %s\n", strings.Join(sw, ", "))
			for _, h := range r.Hints {
				fmt.Fprintf(w, "  hint: %s\n", h)
			}
		}
	}
	if len(res) == 1 {
		return e.emit(res[0], text)
	}
	return e.emit(res, text)
}

// AutoOutput is one file's solved recipe.
type AutoOutput struct {
	File   string         `json:"file"`
	Recipe *recipe.Recipe `json:"recipe"`
	Saved  string         `json:"saved,omitempty"`
	Render *EditResult    `json:"render,omitempty"`
	*analyze.AutoResult
}

type autoRequest struct {
	Look    string
	Targets analyze.Targets
	Style   *recipe.Recipe // extra style params and pass-through geometry/output
	Face    *[4]float64
	Detect  bool
	MaxDim  int
}

func parseTargets(s string) (analyze.Targets, error) {
	var t analyze.Targets
	if s == "" {
		return t, nil
	}
	m := map[string]float64{}
	for _, kv := range strings.Split(s, ",") {
		k, v, ok := strings.Cut(kv, "=")
		f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		if !ok || err != nil {
			return t, usageErr("--target %q: want name=number,... (skinL, skinHue, skinSat, frameL, b, a, p99, p01, clip, spread)", kv)
		}
		m[strings.TrimSpace(k)] = f
	}
	b, _ := json.Marshal(m)
	if err := strictJSON(b, &t); err != nil {
		return t, usageErr("--target: %v", err)
	}
	return t, nil
}

func autoFile(path string, req autoRequest) (*AutoOutput, error) {
	var rawOpt develop.Options
	if req.Style != nil {
		if c, err := req.Style.Compile(); err == nil {
			rawOpt = c.Raw
		} else {
			return nil, invalidErr(err)
		}
	}
	img, _, err := loadSmall(path, req.MaxDim, rawOpt)
	if err != nil {
		return nil, err
	}
	opt := analyze.AutoOptions{Look: req.Look, Targets: req.Targets, Face: req.Face, DetectSkin: req.Detect}
	if req.Style != nil {
		// The solver must see the whole style, so a preset is expanded
		// into params here (and dropped from the saved recipe).
		opt.Style = map[string]json.RawMessage{}
		if req.Style.Preset != "" {
			pr, err := recipe.ImportPreset(req.Style.Preset)
			if err != nil {
				return nil, invalidErr(err)
			}
			for k, v := range recipe.ParamsFromMap(pr.Params) {
				opt.Style[k] = v
			}
		}
		for k, v := range req.Style.Params {
			opt.Style[k] = v
		}
	}
	res, err := analyze.Auto(img, opt)
	if err != nil {
		return nil, invalidErr(err)
	}
	rec := req.Style.Clone()
	rec.Preset = ""
	rec.Look = res.Look
	rec.Params = recipe.ParamsFromMap(res.Params)
	rec.Doc = fmt.Sprintf("rawroom auto, look %s, for %s", res.Look, filepath.Base(path))
	return &AutoOutput{File: path, Recipe: rec, AutoResult: res}, nil
}

func cmdAuto(e *env, args []string) error {
	p, err := newFlags().value("look", "target", "face", "faces", "style", "max-dim", "o", "out-dir", "render",
		"render-dir", "jobs").
		bool("detect-skin").alias("output", "o").parse(args)
	if err != nil {
		return err
	}
	if len(p.pos) == 0 {
		return usageErr("auto: no files")
	}
	files, err := expandInputs(p.pos)
	if err != nil {
		return err
	}
	req := autoRequest{Look: p.str("look"), Detect: p.has("detect-skin")}
	if req.Targets, err = parseTargets(p.str("target")); err != nil {
		return err
	}
	if req.MaxDim, err = p.int("max-dim", 400); err != nil {
		return err
	}
	if s := p.str("face"); s != "" {
		if req.Face, err = parseBox(s); err != nil {
			return err
		}
	}
	if s := p.str("style"); s != "" {
		if req.Style, err = recipe.Load(s); err != nil {
			return invalidErr(err)
		}
	}
	if len(files) > 1 && (p.has("o") || p.has("render")) {
		return usageErr("auto: -o and --render take one input; use --out-dir and --render-dir for several")
	}
	var faces map[string]*[4]float64
	if s := p.str("faces"); s != "" {
		if faces, err = loadFaces(s); err != nil {
			return err
		}
	}
	var outs []*AutoOutput
	var renders []job
	for i, f := range files {
		rq := req
		if b := faceFor(faces, f); b != nil {
			rq.Face = b
		}
		o, err := autoFile(f, rq)
		if err != nil {
			return err
		}
		save := p.str("o")
		if d := p.str("out-dir"); d != "" {
			save = filepath.Join(d, expandName("{name}.json", f, ".json", "", i, len(files)))
		}
		if save != "" {
			if err := writeJSONFile(save, o.Recipe); err != nil {
				return err
			}
			o.Saved = save
		}
		if out := p.str("render"); out != "" {
			jobs := []job{{In: f, Out: out, Recipe: o.Recipe}}
			if err := prepare(jobs); err != nil {
				return err
			}
			r := process(jobs[0])
			if r.Error != nil {
				return r.Error
			}
			o.Render = &r
		}
		if d := p.str("render-dir"); d != "" {
			out := filepath.Join(d, expandName("{name}.jpg", f, ".jpg", o.Look, i, len(files)))
			renders = append(renders, job{In: f, Out: out, Recipe: o.Recipe})
		}
		outs = append(outs, o)
	}
	if len(renders) > 0 {
		// Render every photo with its own solved recipe, as one batch.
		if err := prepare(renders); err != nil {
			return err
		}
		workers, err := p.int("jobs", defaultJobs(len(renders)))
		if err != nil {
			return err
		}
		for i, r := range processAll(renders, max(workers, 1), func(EditResult) {}) {
			if r.Error != nil {
				return r.Error
			}
			outs[i].Render = &r
		}
	}
	text := func(w io.Writer) {
		for _, o := range outs {
			fmt.Fprintf(w, "%s: look %s, %d renders", o.File, o.Look, o.Renders)
			if o.Skin != nil {
				fmt.Fprintf(w, ", skin %s", o.Skin.Source)
			}
			if len(o.LimitsHit) > 0 {
				fmt.Fprintf(w, ", LIMITS HIT: %s (check by eye)", strings.Join(o.LimitsHit, ", "))
			}
			fmt.Fprintln(w)
			if o.Saved != "" {
				fmt.Fprintf(w, "  saved %s\n", o.Saved)
			}
			if o.Render != nil {
				fmt.Fprintf(w, "  rendered %s\n", o.Render.Out)
			}
			b, _ := json.Marshal(o.Recipe)
			fmt.Fprintf(w, "  %s\n", b)
		}
	}
	if len(outs) == 1 {
		return e.emit(outs[0], text)
	}
	return e.emit(outs, text)
}

func strictJSON(b []byte, v any) error {
	d := json.NewDecoder(strings.NewReader(string(b)))
	d.DisallowUnknownFields()
	return d.Decode(v)
}

// loadFaces reads a face-box file for `auto --faces`: a JSON object that
// maps a file (path, base name, or base name without extension) to its
// face box [x0, y0, x1, y1] in fractions of the picture. Marking each
// portrait's face once lets a whole batch be graded from the skin.
func loadFaces(path string) (map[string]*[4]float64, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var raw map[string][4]float64
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, invalidErr(fmt.Errorf("%s: %w", path, err))
	}
	faces := make(map[string]*[4]float64, len(raw))
	for k, b := range raw {
		box, err := parseBox(fmt.Sprintf("%g,%g,%g,%g", b[0], b[1], b[2], b[3]))
		if err != nil {
			return nil, invalidErr(fmt.Errorf("%s: %s: %w", path, k, err))
		}
		faces[k] = box
	}
	return faces, nil
}

// faceFor finds the face box of file f, trying its path as given, its base
// name, then its base name without extension.
func faceFor(faces map[string]*[4]float64, f string) *[4]float64 {
	base := filepath.Base(f)
	for _, k := range []string{f, base, strings.TrimSuffix(base, filepath.Ext(base))} {
		if b, ok := faces[k]; ok {
			return b
		}
	}
	return nil
}
