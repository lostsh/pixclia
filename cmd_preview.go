package main

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"time"

	"github.com/lostsh/pixclia/internal/analyze"
	"github.com/lostsh/pixclia/internal/develop"
	"github.com/lostsh/pixclia/internal/geom"
	"github.com/lostsh/pixclia/internal/imageio"
	"github.com/lostsh/pixclia/internal/raw"
	"github.com/lostsh/pixclia/internal/recipe"
	"github.com/lostsh/pixclia/internal/render"
)

// PreviewResult is the outcome of `pixclia preview`.
type PreviewResult struct {
	EditResult
	// Source is "embedded" (a raw file's built-in JPEG preview, no
	// development) or "render" (decoded, edited and rendered small).
	Source string `json:"source"`
}

// previewFile renders a small version of in with the recipe. Without
// edits, a raw file's embedded JPEG preview is used: it is what the
// camera showed and costs no raw decoding at all.
func previewFile(in, out string, maxDim int, r *recipe.Recipe) (*PreviewResult, error) {
	if maxDim <= 0 {
		maxDim = 1024
	}
	r = r.Clone()
	if r.Output == nil {
		r.Output = &recipe.Output{}
	}
	if r.Output.MaxDim == 0 || r.Output.MaxDim > maxDim {
		r.Output.MaxDim = maxDim
	}
	if r.Output.Quality == 0 {
		r.Output.Quality = 85
	}
	plain := len(r.Params) == 0 && r.Preset == "" && r.Spec.IsZero()
	if plain && isRawExt(in) {
		if res, err := embeddedPreview(in, out, r); err == nil {
			return res, nil
		}
	}
	jobs := []job{{In: in, Out: out, Recipe: r}}
	if err := prepare(jobs); err != nil {
		return nil, err
	}
	res := process(jobs[0])
	if res.Error != nil {
		return nil, res.Error
	}
	return &PreviewResult{EditResult: res, Source: "render"}, nil
}

func embeddedPreview(in, out string, r *recipe.Recipe) (*PreviewResult, error) {
	start := time.Now()
	im, err := raw.DecodeFile(in, raw.Options{MetaOnly: true})
	if err != nil {
		return nil, err
	}
	if im.PreviewLength <= 0 {
		return nil, fmt.Errorf("no embedded preview")
	}
	f, err := os.Open(in)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	src, err := jpeg.Decode(io.NewSectionReader(f, im.PreviewOffset, im.PreviewLength))
	if err != nil {
		return nil, err
	}
	img := geom.Fit(imageio.ToLinear(src, im.Orientation), r.Output.MaxDim, "")
	c, err := r.Compile()
	if err != nil {
		return nil, err
	}
	format, err := c.Output.CheckOutputPath(out)
	if err != nil {
		return nil, err
	}
	rgba, err := render.Render(img, c.Params)
	if err != nil {
		return nil, err
	}
	n, q, err := saveImage(out, format, rgba, c.Output)
	if err != nil {
		return nil, err
	}
	return &PreviewResult{Source: "embedded", EditResult: EditResult{In: in, Out: out, Width: img.W, Height: img.H,
		Bytes: n, Format: format, Quality: q, Seconds: round3(since(start))}}, nil
}

func cmdPreview(e *env, args []string) error {
	p, err := editFlags().parse(args)
	if err != nil {
		return err
	}
	out := p.str("o")
	in := p.pos
	if out == "" && len(in) == 2 {
		in, out = in[:1], in[1]
	}
	if len(in) != 1 || out == "" {
		return usageErr("preview: give IN OUT [--max 1024]")
	}
	maxDim, err := p.int("max", 1024)
	if err != nil {
		return err
	}
	r, err := buildRecipe(p)
	if err != nil {
		return err
	}
	res, err := previewFile(in[0], out, maxDim, r)
	if err != nil {
		return err
	}
	return e.emit(res, func(w io.Writer) {
		fmt.Fprintf(w, "%s -> %s %dx%d (%s, %s) %.3fs\n", res.In, res.Out, res.Width, res.Height, res.Source, humanBytes(res.Bytes), res.Seconds)
	})
}

// ContactResult describes a contact sheet. Cells give each picture's
// rectangle on the sheet so a vision model's remarks ("cell 7 looks
// green") map back to files.
type ContactResult struct {
	Out    string        `json:"out"`
	Width  int           `json:"width"`
	Height int           `json:"height"`
	Cols   int           `json:"cols"`
	Rows   int           `json:"rows"`
	Cell   int           `json:"cell"`
	Cells  []ContactCell `json:"cells"`
	Errors []string      `json:"errors,omitempty"`
}

// ContactCell is one picture on the sheet.
type ContactCell struct {
	Index int    `json:"index"` // 1-based, as printed in the label
	File  string `json:"file"`
	X     int    `json:"x"`
	Y     int    `json:"y"`
	W     int    `json:"w"`
	H     int    `json:"h"`
}

type contactOpts struct {
	Cell, Cols int
	Label      string // "name" (default: index + file name), "index", "none"
	Title      string
	Recipe     *recipe.Recipe // optional edit applied to every cell
	Quality    int
}

// contactSheet lays pictures out in a grid on a dark background, each
// scaled to fit a cell×cell square and labelled with its 1-based index and
// file name in the built-in bitmap font. Pictures load in parallel at a
// reduced size, so a sheet of 50 photos takes a few seconds.
func contactSheet(files []string, out string, o contactOpts) (*ContactResult, error) {
	if o.Cell <= 0 {
		o.Cell = 256
	}
	o.Cell = min(max(o.Cell, 32), 2048)
	if o.Cols <= 0 {
		o.Cols = int(math.Ceil(math.Sqrt(float64(len(files)) * 1.3)))
	}
	o.Cols = max(1, min(o.Cols, len(files)))
	if o.Quality == 0 {
		o.Quality = 88
	}
	var c *recipe.Compiled
	if o.Recipe != nil {
		var err error
		if c, err = o.Recipe.Compile(); err != nil {
			return nil, invalidErr(err)
		}
	}
	rows := (len(files) + o.Cols - 1) / o.Cols
	scale := 1
	if o.Cell >= 200 {
		scale = 2
	}
	pad := 8
	labelH := 0
	if o.Label != "none" {
		labelH = geom.GlyphH*scale + 4
	}
	titleH := 0
	if o.Title != "" {
		titleH = geom.GlyphH*2 + 12
	}
	cw, chh := o.Cell+pad, o.Cell+labelH+pad
	W, H := pad+o.Cols*cw, pad+titleH+rows*chh
	sheet := image.NewRGBA(image.Rect(0, 0, W, H))
	bg := color.RGBA{32, 32, 32, 255}
	for i := 0; i < len(sheet.Pix); i += 4 {
		sheet.Pix[i], sheet.Pix[i+1], sheet.Pix[i+2], sheet.Pix[i+3] = bg.R, bg.G, bg.B, 255
	}
	white := color.RGBA{235, 235, 235, 255}
	if o.Title != "" {
		geom.DrawText(sheet, pad, pad, geom.FitText(o.Title, W-2*pad, 2), 2, white)
	}
	res := &ContactResult{Out: out, Width: W, Height: H, Cols: o.Cols, Rows: rows, Cell: o.Cell, Cells: make([]ContactCell, len(files))}
	errs := make([]error, len(files))
	var wg sync.WaitGroup
	sem := make(chan struct{}, max(2, runtime.NumCPU()))
	for i, f := range files {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			img, _, err := loadSmall(f, o.Cell, rawOptions(c))
			if err != nil {
				errs[i] = err
				return
			}
			var tile *image.RGBA
			if c != nil {
				if img, err = c.Geometry.Apply(img); err == nil {
					img = geom.Fit(img, o.Cell, "")
					tile, err = render.Render(img, c.Params)
				}
				if err != nil {
					errs[i] = err
					return
				}
			} else {
				tile = analyze.ToRGBA(img)
			}
			col, row := i%o.Cols, i/o.Cols
			x0 := pad + col*cw + (o.Cell-tile.Rect.Dx())/2
			y0 := pad + titleH + row*chh + (o.Cell-tile.Rect.Dy())/2
			for y := 0; y < tile.Rect.Dy(); y++ {
				copy(sheet.Pix[sheet.PixOffset(x0, y0+y):], tile.Pix[y*tile.Stride:y*tile.Stride+4*tile.Rect.Dx()])
			}
			res.Cells[i] = ContactCell{Index: i + 1, File: f, X: x0, Y: y0, W: tile.Rect.Dx(), H: tile.Rect.Dy()}
		}()
	}
	wg.Wait()
	for i, f := range files {
		col, row := i%o.Cols, i/o.Cols
		if errs[i] != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("%s: %v", f, errs[i]))
			geom.DrawText(sheet, pad+col*cw+4, pad+titleH+row*chh+o.Cell/2, "ERROR", scale, color.RGBA{255, 80, 80, 255})
			res.Cells[i] = ContactCell{Index: i + 1, File: f}
		}
		if o.Label == "none" {
			continue
		}
		label := fmt.Sprintf("%d", i+1)
		if o.Label != "index" {
			label += " " + filepath.Base(f)
		}
		geom.DrawText(sheet, pad+col*cw, pad+titleH+row*chh+o.Cell+3, geom.FitText(label, o.Cell, scale), scale, white)
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, sheet, &jpeg.Options{Quality: o.Quality}); err != nil {
		return nil, err
	}
	if dir := filepath.Dir(out); dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
	}
	if err := os.WriteFile(out, buf.Bytes(), 0o644); err != nil {
		return nil, err
	}
	if len(res.Errors) == len(files) {
		return res, fmt.Errorf("no picture could be loaded: %s", res.Errors[0])
	}
	return res, nil
}

func rawOptions(c *recipe.Compiled) (o develop.Options) {
	if c != nil {
		return c.Raw
	}
	return o
}

func cmdContact(e *env, args []string) error {
	p, err := editFlags().value("cell", "cols", "label", "title").parse(args)
	if err != nil {
		return err
	}
	out := p.str("o")
	if out == "" {
		return usageErr("contact: -o sheet.jpg is required")
	}
	files, err := expandInputs(p.pos)
	if err != nil {
		return err
	}
	if len(files) == 0 {
		return usageErr("contact: no input files")
	}
	o := contactOpts{Label: p.str("label"), Title: p.str("title")}
	if o.Cell, err = p.int("cell", 256); err != nil {
		return err
	}
	if o.Cols, err = p.int("cols", 0); err != nil {
		return err
	}
	if o.Quality, err = p.int("quality", 0); err != nil {
		return err
	}
	switch o.Label {
	case "", "name", "index", "none":
	default:
		return usageErr("--label %q: want name, index or none", o.Label)
	}
	if p.has("recipe") || p.has("params") || p.has("set") || p.has("preset") || p.has("lut") {
		if o.Recipe, err = buildRecipe(p); err != nil {
			return err
		}
	}
	res, err := contactSheet(files, out, o)
	if err != nil {
		return err
	}
	return e.emit(res, func(w io.Writer) {
		fmt.Fprintf(w, "%s: %d pictures, %dx%d grid, %dx%d px\n", res.Out, len(files), res.Cols, res.Rows, res.Width, res.Height)
		for _, m := range res.Errors {
			fmt.Fprintf(w, "  error: %s\n", m)
		}
	})
}
