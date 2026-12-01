package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lostsh/rawroom/internal/geom"
	"github.com/lostsh/rawroom/internal/imageio"
	"github.com/lostsh/rawroom/internal/recipe"
	"github.com/lostsh/rawroom/internal/render"
)

// Timing records the seconds spent in each stage for one image.
type Timing struct {
	In     string  `json:"in"`
	Out    string  `json:"out"`
	Decode float64 `json:"decode"`
	Render float64 `json:"render"`
	Encode float64 `json:"encode"`
	Total  float64 `json:"total"`
	Error  string  `json:"error,omitempty"`
}

// EditResult is the outcome of one edit.
type EditResult struct {
	In       string    `json:"in"`
	Out      string    `json:"out"`
	Width    int       `json:"width,omitempty"`
	Height   int       `json:"height,omitempty"`
	Bytes    int64     `json:"bytes,omitempty"`
	Format   string    `json:"format,omitempty"`
	Quality  int       `json:"quality,omitempty"`
	Seconds  float64   `json:"seconds"`
	Timing   *Timing   `json:"timing,omitempty"`
	Warnings []string  `json:"warnings,omitempty"`
	Error    *cliError `json:"error,omitempty"`
}

// job is one fully resolved, validated unit of work.
type job struct {
	In, Out string
	Index   int
	Recipe  *recipe.Recipe
	C       *recipe.Compiled
	Format  string
}

// Integration points for the output stage. The defaults use the standard
// library; a faster or more capable JPEG encoder (internal/jpegx), ICC
// conversion (internal/icc) or EXIF copying plug in here without touching
// the rest of the pipeline.
var (
	// encodeJPEG writes a JPEG. o carries quality, subsampling and
	// progressive (validated against recipe.SupportedSubsampling and
	// recipe.ProgressiveJPEG before any work starts).
	encodeJPEG = func(w io.Writer, img image.Image, o recipe.Output, icc []byte) error {
		return jpeg.Encode(w, img, &jpeg.Options{Quality: o.Quality})
	}
	// convertOutput converts the rendered sRGB image to o.ColorSpace and
	// returns the ICC profile to embed (nil for sRGB). Only "srgb" is
	// accepted by validation until an ICC engine registers more spaces.
	convertOutput = func(img image.Image, o recipe.Output) (image.Image, []byte, error) {
		return img, nil, nil
	}
	// encodeJPEGRows, when set, encodes an sRGB image supplied row by row
	// (concurrently, in disjoint ranges). It lets the renderer's last
	// per-pixel stages run inside the encoder's workers, with no 8-bit
	// copy of the image. nil falls back to encodeJPEG on a rendered image.
	encodeJPEGRows func(w io.Writer, width, height int, rows func(y0, y1 int, dst []byte), o recipe.Output) error
)

// editOpts are the command-line options shared by edit, batch, preview
// and contact.
func editFlags() *flagSet {
	return newFlags().
		value("recipe", "params", "preset", "set", "lut", "lut-amount", "crop", "aspect", "rotate", "flip",
			"angle", "resize", "filter", "quality", "depth", "format", "max-dim", "max-bytes", "color-space",
			"raw-demosaic", "raw-wb", "raw-tint", "raw-highlights", "raw-base", "o", "out", "out-dir",
			"name", "look", "jobs", "save-recipe", "times", "size", "max").
		bool("dry-run", "overwrite").
		alias("output", "o").alias("j", "jobs").alias("q", "quality")
}

// buildRecipe merges, in increasing priority: --recipe, --params,
// --preset, --set, then the individual flags.
func buildRecipe(p *parsed) (*recipe.Recipe, error) {
	r := &recipe.Recipe{}
	for _, f := range []string{"recipe", "params"} {
		for _, path := range p.all(f) {
			x, err := recipe.Load(path)
			if err != nil {
				if os.IsNotExist(err) {
					return nil, err
				}
				return nil, invalidErr(err)
			}
			r = recipe.Merge(r, x)
		}
	}
	if s := p.str("preset"); s != "" {
		r.Preset = s
	}
	for _, s := range p.all("set") {
		if err := r.SetString(s); err != nil {
			return nil, invalidErr(err)
		}
	}
	if l := p.str("lut"); l != "" {
		key := "lut"
		if strings.EqualFold(filepath.Ext(l), ".png") {
			key = "hald"
		}
		if err := r.SetParam(key, l); err != nil {
			return nil, invalidErr(err)
		}
	}
	if v := p.str("lut-amount"); v != "" {
		if err := r.SetParam("lutAmount", v); err != nil {
			return nil, invalidErr(err)
		}
	}
	for _, k := range []string{"crop", "aspect", "rotate", "flip", "angle", "resize"} {
		if v := p.str(k); v != "" {
			if err := r.SetParam(k, v); err != nil {
				return nil, invalidErr(err)
			}
		}
	}
	if f := p.str("filter"); f != "" {
		if r.Resize == nil {
			return nil, usageErr("--filter needs --resize")
		}
		r.Resize.Filter = f
	}
	if l := p.str("look"); l != "" {
		r.Look = l
	}
	var o recipe.Output
	var err error
	if o.Quality, err = p.int("quality", 0); err != nil {
		return nil, err
	}
	if o.Depth, err = p.int("depth", 0); err != nil {
		return nil, err
	}
	if o.MaxDim, err = p.int("max-dim", 0); err != nil {
		return nil, err
	}
	mb, err := p.int("max-bytes", 0)
	if err != nil {
		return nil, err
	}
	o.MaxBytes = int64(mb)
	o.Format = p.str("format")
	o.ColorSpace = p.str("color-space")
	if o != (recipe.Output{}) {
		r = recipe.Merge(r, &recipe.Recipe{Output: &o})
	}
	var raw recipe.Raw
	raw.Demosaic, raw.WB, raw.Highlights, raw.Base = p.str("raw-demosaic"), p.str("raw-wb"), p.str("raw-highlights"), p.str("raw-base")
	if raw.Tint, err = p.float("raw-tint", 0); err != nil {
		return nil, err
	}
	if raw != (recipe.Raw{}) {
		r = recipe.Merge(r, &recipe.Recipe{Raw: &raw})
	}
	return r, nil
}

func cmdEdit(e *env, args []string) error {
	p, err := editFlags().parse(args)
	if err != nil {
		return err
	}
	out := p.str("o")
	if out == "" {
		out = p.str("out")
	}
	inputs := p.pos
	if out == "" && !p.has("out-dir") {
		if len(inputs) != 2 {
			return usageErr("edit: give IN OUT, IN -o OUT, or IN... --out-dir DIR")
		}
		inputs, out = inputs[:1], inputs[1]
	}
	if len(inputs) == 0 {
		return usageErr("edit: no input files")
	}
	r, err := buildRecipe(p)
	if err != nil {
		return err
	}
	files, err := expandInputs(inputs)
	if err != nil {
		return err
	}
	var jobs []job
	if out != "" {
		if len(files) != 1 {
			return usageErr("edit: -o takes one input; use --out-dir for %d inputs", len(files))
		}
		jobs = []job{{In: files[0], Out: out, Recipe: r}}
	} else {
		if jobs, err = jobsForDir(files, r, p.str("out-dir"), p.str("name")); err != nil {
			return err
		}
	}
	return runJobs(e, p, jobs)
}

// supportedInputExts are the extensions picked up from directories.
var supportedInputExts = []string{".jpg", ".jpeg", ".png", ".tif", ".tiff",
	".dng", ".cr2", ".cr3", ".arw", ".rw2", ".nef", ".raf", ".orf", ".pef", ".srw"}

func isImageName(name string) bool {
	return slices.Contains(supportedInputExts, strings.ToLower(filepath.Ext(name)))
}

// expandInputs expands globs (for shells that did not) and directories
// (their image files, sorted, not recursive). Every argument must match.
func expandInputs(args []string) ([]string, error) {
	var out []string
	for _, a := range args {
		if strings.ContainsAny(a, "*?[") {
			m, err := filepath.Glob(a)
			if err != nil {
				return nil, usageErr("bad pattern %q: %v", a, err)
			}
			if len(m) == 0 {
				return nil, &cliError{Code: "not_found", Message: fmt.Sprintf("%s: no file matches", a), exit: exitNotFound}
			}
			for _, f := range m {
				if st, err := os.Stat(f); err == nil && !st.IsDir() {
					out = append(out, f)
				}
			}
			continue
		}
		st, err := os.Stat(a)
		if err != nil {
			return nil, err
		}
		if !st.IsDir() {
			out = append(out, a)
			continue
		}
		ents, err := os.ReadDir(a)
		if err != nil {
			return nil, err
		}
		n := 0
		for _, ent := range ents {
			if !ent.IsDir() && isImageName(ent.Name()) {
				out = append(out, filepath.Join(a, ent.Name()))
				n++
			}
		}
		if n == 0 {
			return nil, &cliError{Code: "not_found", Message: fmt.Sprintf("%s: no image files in directory", a), exit: exitNotFound}
		}
	}
	return out, nil
}

// expandName fills a name template: {name} input base name without
// extension, {ext} output extension without the dot, {look} the recipe's
// look (or "edit"), {index} 1-based position (zero-padded to the width of
// the job count), {dir} the input's parent directory name.
func expandName(tpl, in, ext, look string, index, total int) string {
	if tpl == "" {
		tpl = "{name}.{ext}"
	}
	base := filepath.Base(in)
	name := strings.TrimSuffix(base, filepath.Ext(base))
	if look == "" {
		look = "edit"
	}
	width := len(strconv.Itoa(total))
	rep := strings.NewReplacer("{name}", name, "{ext}", strings.TrimPrefix(ext, "."), "{look}", look,
		"{index}", fmt.Sprintf("%0*d", width, index+1), "{dir}", filepath.Base(filepath.Dir(in)))
	return rep.Replace(tpl)
}

func jobsForDir(files []string, r *recipe.Recipe, outDir, tpl string) ([]job, error) {
	if outDir == "" {
		return nil, usageErr("several inputs need --out-dir DIR")
	}
	format := "jpeg"
	if r.Output != nil && r.Output.Format != "" {
		format = recipe.NormaliseFormat(r.Output.Format)
	} else if r.Output != nil && r.Output.Depth == 16 {
		format = "png"
	}
	ext := recipe.Ext(format)
	jobs := make([]job, len(files))
	seen := map[string]string{}
	for i, f := range files {
		out := filepath.Join(outDir, expandName(tpl, f, ext, r.Look, i, len(files)))
		// {look} comes from the recipe, which may be untrusted: never
		// let a name escape --out-dir (docs/security.md).
		if rel, err := filepath.Rel(outDir, out); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return nil, usageErr("output name %q for %s is outside --out-dir %s", out, f, outDir)
		}
		if prev, dup := seen[out]; dup {
			return nil, usageErr("%s and %s both write %s: add {index} or {dir} to --name", prev, f, out)
		}
		seen[out] = f
		jobs[i] = job{In: f, Out: out, Recipe: r, Index: i}
	}
	return jobs, nil
}

// prepare validates every job before any image is processed: recipes
// compile, outputs agree with their format, no output overwrites an
// input.
func prepare(jobs []job) error {
	compiled := map[*recipe.Recipe]*recipe.Compiled{}
	for i := range jobs {
		j := &jobs[i]
		j.Index = i
		c, ok := compiled[j.Recipe]
		if !ok {
			var err error
			if c, err = j.Recipe.Compile(); err != nil {
				ce := invalidErr(err)
				if len(jobs) > 1 {
					ce.Message = fmt.Sprintf("job %d (%s): %s", i, j.In, ce.Message)
				}
				return ce
			}
			compiled[j.Recipe] = c
		}
		j.C = c
		f, err := c.Output.CheckOutputPath(j.Out)
		if err != nil {
			return invalidErr(err)
		}
		j.Format = f
		if sameFile(j.In, j.Out) {
			return &cliError{Code: "would_overwrite_input", Message: fmt.Sprintf("job %d: output %s is the input", i, j.Out),
				Hint: "write edits to another file or --out-dir; originals are never overwritten", exit: exitUsage}
		}
	}
	return nil
}

func sameFile(a, b string) bool {
	aa, err1 := filepath.Abs(a)
	bb, err2 := filepath.Abs(b)
	if err1 == nil && err2 == nil && aa == bb {
		return true
	}
	sa, err1 := os.Stat(a)
	sb, err2 := os.Stat(b)
	return err1 == nil && err2 == nil && os.SameFile(sa, sb)
}

// runJobs validates, optionally stops (--dry-run), processes and reports.
func runJobs(e *env, p *parsed, jobs []job) error {
	if err := prepare(jobs); err != nil {
		return err
	}
	if s := p.str("save-recipe"); s != "" && len(jobs) > 0 {
		if err := writeJSONFile(s, jobs[0].Recipe); err != nil {
			return err
		}
	}
	if p.has("dry-run") {
		type planned struct {
			In     string         `json:"in"`
			Out    string         `json:"out"`
			Format string         `json:"format"`
			Recipe *recipe.Recipe `json:"recipe"`
		}
		plan := make([]planned, len(jobs))
		for i, j := range jobs {
			plan[i] = planned{j.In, j.Out, j.Format, j.Recipe}
		}
		return e.emit(map[string]any{"valid": true, "jobs": plan}, func(w io.Writer) {
			for _, j := range plan {
				fmt.Fprintf(w, "ok  %s -> %s (%s)\n", j.In, j.Out, j.Format)
			}
			fmt.Fprintf(w, "%s valid\n", plural(len(plan), "job"))
		})
	}
	workers, err := p.int("jobs", defaultJobs(len(jobs)))
	if err != nil {
		return err
	}
	start := time.Now()
	results := processAll(jobs, max(workers, 1), func(r EditResult) {
		if e.json {
			return
		}
		if r.Error != nil {
			fmt.Fprintf(e.stderr, "error: %s: %s\n", r.In, r.Error.Message)
		} else {
			printTiming(e.stdout, *r.Timing)
		}
	})
	total := since(start)
	failed := 0
	for _, r := range results {
		if r.Error != nil {
			failed++
		}
	}
	if tf := p.str("times"); tf != "" {
		times := make([]Timing, len(results))
		for i, r := range results {
			times[i] = *r.Timing
		}
		if err := writeJSONFile(tf, struct {
			Images []Timing `json:"images"`
			Total  float64  `json:"total"`
		}{times, total}); err != nil {
			return err
		}
	}
	if e.json {
		// A single failed edit reports only its error, on stderr (runMain).
		if len(jobs) == 1 && failed == 0 {
			_ = e.emit(results[0], nil)
		} else if len(jobs) > 1 {
			_ = e.emit(map[string]any{"ok": len(results) - failed, "failed": failed, "seconds": round3(total), "results": results}, nil)
		}
	} else if len(jobs) > 1 {
		fmt.Fprintf(e.stdout, "%d images in %.3fs\n", len(jobs), total)
	}
	switch {
	case failed == 0:
		return nil
	case len(jobs) == 1:
		return results[0].Error
	}
	return &cliError{Code: "batch_partial", Message: fmt.Sprintf("%d of %d jobs failed", failed, len(jobs)),
		Hint: "see the per-job errors", exit: exitPartial}
}

// processAll runs the jobs on `workers` goroutines, bounded by a memory
// budget so that many large images in flight cannot exhaust RAM. Results
// keep the job order.
func processAll(jobs []job, workers int, done func(EditResult)) []EditResult {
	results := make([]EditResult, len(jobs))
	mem := newMemBudget()
	var mu sync.Mutex
	var wg sync.WaitGroup
	queue := make(chan int)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range queue {
				need := estimateBytes(jobs[i])
				mem.acquire(need)
				r := process(jobs[i])
				mem.release(need)
				results[i] = r
				mu.Lock()
				done(r)
				mu.Unlock()
			}
		}()
	}
	for i := range jobs {
		queue <- i
	}
	close(queue)
	wg.Wait()
	return results
}

// process decodes, transforms, renders and encodes one image.
func process(j job) EditResult {
	t := Timing{In: j.In, Out: j.Out}
	res := EditResult{In: j.In, Out: j.Out, Format: j.Format, Timing: &t, Warnings: j.C.Warnings}
	fail := func(err error) EditResult {
		res.Error = classify(err)
		if isRawExt(j.In) && res.Error.Code == "unsupported_format" {
			// A raw container or compression variant the decoders do not
			// handle (e.g. Canon sRAW). The embedded preview usually works.
			res.Error.Hint = "this raw variant is not supported yet; rawroom preview IN OUT uses the embedded JPEG preview, and rawroom info shows what was detected"
		}
		t.Error = res.Error.Message
		t.Decode, t.Render, t.Encode = round3(t.Decode), round3(t.Render), round3(t.Encode)
		t.Total = round3(t.Decode + t.Render + t.Encode)
		res.Seconds = t.Total
		return res
	}
	start := time.Now()
	c := j.C
	geo := c.Geometry
	hintSpec := geo
	if hintSpec.Resize == nil && c.Output.MaxDim > 0 {
		hintSpec.Resize = &geom.Resize{Long: c.Output.MaxDim}
	}
	sw, sh := decodeConfig(j.In)
	hint := hintSpec.LoadHint(sw, sh)
	img, err := imageio.LoadWith(j.In, imageio.LoadOptions{MaxDim: hint, Raw: c.Raw})
	t.Decode = since(start)
	if err != nil {
		return fail(err)
	}
	s := time.Now()
	if img, err = geo.Apply(img); err != nil {
		return fail(invalidErr(err))
	}
	filter := ""
	if geo.Resize != nil {
		filter = geo.Resize.Filter
	}
	img = geom.Fit(img, c.Output.MaxDim, filter)
	res.Width, res.Height = img.W, img.H
	var n int64
	var q int
	if streamable(j.Format, c.Output) {
		// Render and encode fused: the per-pixel tail of the pipeline runs
		// in the encoder's row callback (render time is then only the
		// whole-image stages; the rest is counted as encoding).
		f, err := render.Prepare(img, c.Params)
		t.Render = since(s)
		if err != nil {
			return fail(err)
		}
		s = time.Now()
		n, q, err = saveJPEGRows(j.Out, f, c.Output)
		t.Encode = since(s)
		if err != nil {
			return fail(err)
		}
	} else {
		var out image.Image
		if c.Output.Depth == 16 {
			out, err = render.Render16(img, c.Params)
		} else {
			out, err = render.Render(img, c.Params)
		}
		t.Render = since(s)
		if err != nil {
			return fail(err)
		}
		s = time.Now()
		n, q, err = saveImage(j.Out, j.Format, out, c.Output)
		t.Encode = since(s)
		if err != nil {
			return fail(err)
		}
	}
	t.Total = since(start)
	t.Decode, t.Render, t.Encode, t.Total = round3(t.Decode), round3(t.Render), round3(t.Encode), round3(t.Total)
	res.Bytes, res.Quality, res.Seconds = n, q, t.Total
	return res
}

// saveImage encodes img in the given format and writes it atomically (a
// temporary file renamed into place, so a reader never sees half a file).
// With MaxBytes, JPEG quality is lowered by bisection (at most 7 encodes,
// never below 50) until the file fits. It returns the size written and
// the JPEG quality used.
func saveImage(path, format string, img image.Image, o recipe.Output) (int64, int, error) {
	img, icc, err := convertOutput(img, o)
	if err != nil {
		return 0, 0, err
	}
	if dir := filepath.Dir(path); dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return 0, 0, err
		}
	}
	var buf bytes.Buffer
	q := o.Quality
	switch format {
	case "jpeg":
		enc := func(q int) error {
			buf.Reset()
			oo := o
			oo.Quality = q
			return encodeJPEG(&buf, img, oo, icc)
		}
		if err := enc(q); err != nil {
			return 0, 0, err
		}
		if o.MaxBytes > 0 && int64(buf.Len()) > o.MaxBytes {
			lo, hi, best := 50, q-1, -1
			var bestData []byte
			for lo <= hi {
				mid := (lo + hi) / 2
				if err := enc(mid); err != nil {
					return 0, 0, err
				}
				if int64(buf.Len()) <= o.MaxBytes {
					best, bestData = mid, slices.Clone(buf.Bytes())
					lo = mid + 1
				} else {
					hi = mid - 1
				}
			}
			if best < 0 {
				return 0, 0, &cliError{Code: "too_large", Message: fmt.Sprintf("%s: cannot fit in %d bytes at quality >= 50", path, o.MaxBytes),
					Hint: "add --resize or --max-dim to make the image smaller", exit: exitFailure}
			}
			q = best
			buf.Reset()
			buf.Write(bestData)
		}
	case "png":
		pe := png.Encoder{CompressionLevel: png.BestSpeed}
		if err := pe.Encode(&buf, img); err != nil {
			return 0, 0, err
		}
		q = 0
	default:
		// Registered encoders (TIFF, ...) are chosen by extension.
		tmp := path + ".tmp" + recipe.Ext(format)
		if err := imageio.Save(tmp, img, q); err != nil {
			os.Remove(tmp)
			return 0, 0, err
		}
		st, err := os.Stat(tmp)
		if err != nil {
			return 0, 0, err
		}
		return st.Size(), 0, os.Rename(tmp, path)
	}
	if err := writeAtomic(path, buf.Bytes()); err != nil {
		return 0, 0, err
	}
	return int64(buf.Len()), q, nil
}

// streamable reports whether an output can be encoded straight from
// render rows: 8-bit sRGB JPEG with no size target (which re-encodes).
func streamable(format string, o recipe.Output) bool {
	cs := strings.ToLower(o.ColorSpace)
	return encodeJPEGRows != nil && format == "jpeg" && o.Depth != 16 && o.MaxBytes <= 0 && (cs == "" || cs == "srgb")
}

// saveJPEGRows encodes a prepared frame as JPEG and writes it atomically.
func saveJPEGRows(path string, f *render.Frame, o recipe.Output) (int64, int, error) {
	if dir := filepath.Dir(path); dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return 0, 0, err
		}
	}
	var buf bytes.Buffer
	if err := encodeJPEGRows(&buf, f.W, f.H, f.RGB8, o); err != nil {
		return 0, 0, err
	}
	if err := writeAtomic(path, buf.Bytes()); err != nil {
		return 0, 0, err
	}
	return int64(buf.Len()), o.Quality, nil
}

// writeAtomic writes data to a temporary file renamed into place, so a
// reader never sees half a file.
func writeAtomic(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".rawroom-*")
	if err != nil {
		return err
	}
	_, err = tmp.Write(data)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(tmp.Name(), 0o644)
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		os.Remove(tmp.Name())
	}
	return err
}

// decodeConfig returns the stored size of a JPEG or PNG without decoding
// pixels (0, 0 for other formats).
func decodeConfig(path string) (int, int) {
	f, err := os.Open(path)
	if err != nil {
		return 0, 0
	}
	defer f.Close()
	cfg, _, err := image.DecodeConfig(bufio.NewReader(f))
	if err != nil {
		return 0, 0
	}
	return cfg.Width, cfg.Height
}

// estimateBytes estimates the peak memory of one job: the float image
// (12 B/px), the 8-bit output (4 B/px), and working planes for noise
// reduction, regional maps and resizing (~20 B/px).
func estimateBytes(j job) int64 {
	w, h := decodeConfig(j.In)
	if w == 0 {
		w, h = 6000, 4000 // unknown (raw): assume 24 MP
	}
	return int64(w) * int64(h) * 36
}

// memBudget is a weighted semaphore on estimated bytes. A job larger than
// the whole budget still runs, alone.
type memBudget struct {
	mu    sync.Mutex
	cond  *sync.Cond
	limit int64
	used  int64
}

func newMemBudget() *memBudget {
	m := &memBudget{limit: availableMemory() / 2}
	m.cond = sync.NewCond(&m.mu)
	return m
}

func (m *memBudget) acquire(n int64) {
	m.mu.Lock()
	for m.used > 0 && m.used+n > m.limit {
		m.cond.Wait()
	}
	m.used += n
	m.mu.Unlock()
}

func (m *memBudget) release(n int64) {
	m.mu.Lock()
	m.used -= n
	m.cond.Broadcast()
	m.mu.Unlock()
}

// availableMemory reads MemAvailable on Linux; elsewhere it assumes 8 GB.
func availableMemory() int64 {
	data, err := os.ReadFile("/proc/meminfo")
	if err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			if f := strings.Fields(line); len(f) >= 2 && f[0] == "MemAvailable:" {
				if kb, err := strconv.ParseInt(f[1], 10, 64); err == nil && kb > 0 {
					return kb * 1024
				}
			}
		}
	}
	return 8 << 30
}

func since(t time.Time) float64 { return time.Since(t).Seconds() }

func round3(v float64) float64 { return float64(int64(v*1000+0.5)) / 1000 }

func printTiming(w io.Writer, t Timing) {
	fmt.Fprintf(w, "%s -> %s  decode %.3fs  render %.3fs  encode %.3fs  total %.3fs\n",
		t.In, t.Out, t.Decode, t.Render, t.Encode, t.Total)
}

func writeJSONFile(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	if dir := filepath.Dir(path); dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

// ---- batch ----

// Job is one entry of a batch file. The original format
// [{"in","out","params","quality","depth"}] is accepted unchanged; new
// fields: "recipe" (a path or an inline recipe, merged under "params"),
// and "look" (a label for name templates).
type Job struct {
	In      string          `json:"in"`
	Out     string          `json:"out,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Recipe  json.RawMessage `json:"recipe,omitempty"`
	Quality int             `json:"quality,omitempty"`
	Depth   int             `json:"depth,omitempty"`
	Look    string          `json:"look,omitempty"`
}

// BatchFile is the object form of a batch file: a shared recipe, inputs
// (files, globs or directories) written to out_dir with a name template,
// and/or explicit jobs (which inherit the shared recipe).
type BatchFile struct {
	Recipe json.RawMessage `json:"recipe,omitempty"`
	Inputs []string        `json:"inputs,omitempty"`
	OutDir string          `json:"out_dir,omitempty"`
	Name   string          `json:"name,omitempty"`
	Jobs   []Job           `json:"jobs,omitempty"`
}

// loadRecipeRef reads a recipe given as a JSON string (a path, resolved
// against base) or an inline object.
func loadRecipeRef(raw json.RawMessage, base string) (*recipe.Recipe, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return &recipe.Recipe{}, nil
	}
	var path string
	if json.Unmarshal(raw, &path) == nil {
		if !filepath.IsAbs(path) && !fileExists(path) {
			path = filepath.Join(base, path)
		}
		return recipe.Load(path)
	}
	r, err := recipe.Parse(raw)
	if err != nil {
		return nil, err
	}
	r.ResolvePaths(base)
	return r, nil
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

func cmdBatch(e *env, args []string) error {
	p, err := editFlags().parse(args)
	if err != nil {
		return err
	}
	cli, err := buildRecipe(p)
	if err != nil {
		return err
	}
	// batch --recipe R --out-dir D inputs...: same as edit with --out-dir.
	if p.has("out-dir") {
		files, err := expandInputs(p.pos)
		if err != nil {
			return err
		}
		if len(files) == 0 {
			return usageErr("batch: no inputs")
		}
		jobs, err := jobsForDir(files, cli, p.str("out-dir"), p.str("name"))
		if err != nil {
			return err
		}
		return runJobs(e, p, jobs)
	}
	if len(p.pos) != 1 {
		return usageErr("batch: give a jobs file, or --out-dir DIR with inputs")
	}
	jobs, err := loadBatchFile(p.pos[0], cli)
	if err != nil {
		return err
	}
	return runJobs(e, p, jobs)
}

// loadBatchFile reads either form of batch file. cli (command-line
// options) overrides every job's recipe.
func loadBatchFile(path string, cli *recipe.Recipe) ([]job, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	base := filepath.Dir(path)
	var bf BatchFile
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) > 0 && trimmed[0] == '[' {
		// Strict, like the object form: an unknown key (for example a
		// misplaced "resize") must fail, not be silently ignored.
		d := json.NewDecoder(bytes.NewReader(data))
		d.DisallowUnknownFields()
		if err := d.Decode(&bf.Jobs); err != nil {
			return nil, invalidErr(fmt.Errorf("%s: %w", path, err))
		}
	} else {
		d := json.NewDecoder(bytes.NewReader(data))
		d.DisallowUnknownFields()
		if err := d.Decode(&bf); err != nil {
			return nil, invalidErr(fmt.Errorf("%s: %w", path, err))
		}
	}
	return jobsFromBatch(bf, base, cli, path)
}

// jobsFromBatch resolves a batch description into jobs. base resolves
// relative recipe paths; name labels error messages.
func jobsFromBatch(bf BatchFile, base string, cli *recipe.Recipe, path string) ([]job, error) {
	shared, err := loadRecipeRef(bf.Recipe, base)
	if err != nil {
		return nil, invalidErr(fmt.Errorf("%s: recipe: %w", path, err))
	}
	var jobs []job
	if len(bf.Inputs) > 0 {
		files, err := expandInputs(bf.Inputs)
		if err != nil {
			return nil, err
		}
		js, err := jobsForDir(files, recipe.Merge(shared, cli), bf.OutDir, bf.Name)
		if err != nil {
			return nil, err
		}
		jobs = append(jobs, js...)
	}
	cache := map[string]*recipe.Recipe{}
	for i, j := range bf.Jobs {
		if j.In == "" {
			return nil, invalidErr(fmt.Errorf("job %d: missing in", i))
		}
		r := shared
		if len(j.Recipe) > 0 {
			key := string(j.Recipe)
			own, ok := cache[key]
			if !ok {
				if own, err = loadRecipeRef(j.Recipe, base); err != nil {
					return nil, invalidErr(fmt.Errorf("job %d (%s): %w", i, j.In, err))
				}
				cache[key] = own
			}
			r = recipe.Merge(shared, own)
		}
		over := &recipe.Recipe{Look: j.Look}
		if len(j.Params) > 0 {
			pr, err := recipe.Parse(j.Params)
			if err != nil {
				return nil, invalidErr(fmt.Errorf("job %d (%s): %w", i, j.In, err))
			}
			over = recipe.Merge(over, pr)
		}
		if j.Quality != 0 || j.Depth != 0 {
			over.Output = &recipe.Output{Quality: j.Quality, Depth: j.Depth}
		}
		r = recipe.Merge(recipe.Merge(r, over), cli)
		out := j.Out
		if out == "" {
			if bf.OutDir == "" {
				return nil, invalidErr(fmt.Errorf("job %d (%s): missing out (or a top-level out_dir)", i, j.In))
			}
			format := "jpeg"
			if r.Output != nil && r.Output.Format != "" {
				format = recipe.NormaliseFormat(r.Output.Format)
			}
			out = filepath.Join(bf.OutDir, expandName(bf.Name, j.In, recipe.Ext(format), r.Look, i, len(bf.Jobs)))
		}
		jobs = append(jobs, job{In: j.In, Out: out, Recipe: r})
	}
	if len(jobs) == 0 {
		return nil, invalidErr(fmt.Errorf("%s: no jobs", path))
	}
	return jobs, nil
}
