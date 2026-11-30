package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image/jpeg"
	"os"
	"path/filepath"

	"github.com/lostsh/pixclia/internal/analyze"
	"github.com/lostsh/pixclia/internal/develop"
	"github.com/lostsh/pixclia/internal/mcp"
	"github.com/lostsh/pixclia/internal/recipe"
	"github.com/lostsh/pixclia/internal/render"
)

// MarshalJSON gives errors the same shape in MCP tool results as on the
// command line's stderr: {"error":{"code","message","hint"}}.
func (e *cliError) MarshalJSON() ([]byte, error) {
	type plain struct {
		Code    string `json:"code"`
		Message string `json:"message"`
		Hint    string `json:"hint,omitempty"`
	}
	return json.Marshal(plain{e.Code, e.Message, e.Hint})
}

const mcpInstructions = `pixclia edits photos and camera RAW files (CR2, CR3, ARW, RW2, DNG) locally and fast. Typical loop: info -> analyze (numbers, no pixels) -> auto (solved params for a look) -> preview with return_preview to look at a small render -> edit at full size -> contact_sheet to review a batch in one image.
Rules of thumb: do not sharpen camera JPEGs (already sharpened); set exposure from skin brightness, not walls (pass a face box to analyze/auto); keep some warmth under tungsten (neutral b* 7-10); check limits_hit in auto results; never overwrite originals.
Paths are local files. Results are small JSON with output paths; images are only returned (as small JPEG previews) when return_preview is true.`

func cmdMCP(e *env, args []string) error {
	if _, err := newFlags().parse(args); err != nil {
		return err
	}
	s := newMCPServer()
	return s.Serve(context.Background(), e.stdin, e.stdout)
}

func schemaJSON(props string, required ...string) json.RawMessage {
	req, _ := json.Marshal(required)
	if len(required) == 0 {
		req = []byte("[]")
	}
	return json.RawMessage(fmt.Sprintf(`{"type":"object","properties":{%s},"required":%s,"additionalProperties":false}`, props, req))
}

const (
	pRecipe  = `"recipe":{"type":["object","string"],"description":"recipe object or path to a recipe JSON (see list_params / schema)"},"params":{"type":"object","description":"render params (and geometry keys) merged over the recipe, e.g. {\"exposure\":0.3,\"resize\":{\"long\":2048}}"}`
	pPreview = `"return_preview":{"type":"boolean","description":"also return a small JPEG of the result as image content (costs tokens)"}`
	pFace    = `"face":{"type":"array","items":{"type":"number"},"minItems":4,"maxItems":4,"description":"face box x0,y0,x1,y1 as fractions"}`
)

func newMCPServer() *mcp.Server {
	ro := map[string]any{"readOnlyHint": true}
	wr := map[string]any{"readOnlyHint": false, "destructiveHint": false}
	return &mcp.Server{
		Name: "pixclia", Version: versionInfo()["version"], Instructions: mcpInstructions,
		Tools: []mcp.Tool{
			{Name: "info", Title: "Image metadata", Annotations: ro,
				Description: "Use first on any photo or camera RAW file (CR2, CR3, ARW, RW2, DNG, JPEG, PNG, TIFF): format, size, orientation, colour space/ICC, JPEG quality estimate, EXIF and raw metadata, read from headers (no pixel decoding).",
				InputSchema: schemaJSON(`"inputs":{"type":"array","items":{"type":"string"},"description":"files, globs or directories"}`, "inputs"),
				Handler:     toolInfo},
			{Name: "analyze", Title: "Measure a picture", Annotations: ro,
				Description: "Use to decide what a photo needs before editing (too dark, blown highlights, colour cast, noisy?): exposure (luma percentiles, EV vs mid-grey), clipping, colour cast (grey-world, white-patch, neutral Lab a*/b*), saturation, sharpness, noise, dominant colours, skin, and actionable hints with param names. Decide edits without looking.",
				InputSchema: schemaJSON(`"input":{"type":"string"},"max_dim":{"type":"integer","description":"analysis size, default 1024; 0 = full (judging noise at 100%)"},`+pFace+`,"no_skin":{"type":"boolean"}`, "input"),
				Handler:     toolAnalyze},
			{Name: "auto", Title: "Solve a look", Annotations: wr,
				Description: "Use to fix or grade a photo automatically (auto-correct, brighten, fix white balance, apply a natural, crisp, moody or film look): solves exposure, white balance, white/black points (and skin hue/sat when a face is known) so a render hits a look's targets. Looks: neutral, natural, crisp, moody, film. Returns the recipe; optionally saves it and renders the full-size result.",
				InputSchema: schemaJSON(`"input":{"type":"string"},"look":{"type":"string","enum":["neutral","natural","crisp","moody","film"]},"targets":{"type":"object","description":"override targets: skinL, skinHue, skinSat, frameL, b, a, p99, p01, clip, spread"},`+pFace+`,"detect_skin":{"type":"boolean","description":"use the colour heuristic to find skin when no face box is given (off by default: it can mistake warm surfaces for skin)"},"style":{"type":["object","string"],"description":"recipe whose params add style (e.g. a lut) and whose geometry/output carry over"},"save_recipe":{"type":"string"},"render_output":{"type":"string","description":"also render the result here"},`+pPreview, "input"),
				Handler:     toolAuto},
			{Name: "edit", Title: "Edit one picture", Annotations: wr,
				Description: "Use to edit or convert one photo or RAW file (exposure, contrast, colour, HSL, curves, crop, rotate, straighten, resize, export JPEG/PNG/TIFF): applies a recipe (params, geometry: rotate/flip/angle/crop/resize, raw options, output options) to one picture and write the output. Validates first; dry_run only validates.",
				InputSchema: schemaJSON(`"input":{"type":"string"},"output":{"type":"string"},`+pRecipe+`,"dry_run":{"type":"boolean"},`+pPreview, "input", "output"),
				Handler:     toolEdit},
			{Name: "batch", Title: "Edit many pictures", Annotations: wr,
				Description: "Use to edit, resize or convert many photos the same way (a folder, a shoot, a whole batch): applies a shared recipe to inputs (files, globs, directories) written to out_dir with a name template ({name} {ext} {look} {index} {dir}), and/or explicit jobs [{in,out,recipe,params}]. All jobs are validated before any work; runs in parallel.",
				InputSchema: schemaJSON(`"inputs":{"type":"array","items":{"type":"string"}},"out_dir":{"type":"string"},"name":{"type":"string"},"recipe":{"type":["object","string"]},"jobs":{"type":"array","items":{"type":"object"}},"parallel":{"type":"integer"},"dry_run":{"type":"boolean"}`),
				Handler:     toolBatch},
			{Name: "preview", Title: "Fast small render", Annotations: wr,
				Description: "Use to look at a photo or RAW file, or check an edit before rendering full size: renders a small version (default long edge 1024) with an optional recipe, using the fastest decode path (embedded raw previews when there are no edits). Use with return_preview to see the result.",
				InputSchema: schemaJSON(`"input":{"type":"string"},"output":{"type":"string","description":"default: a temp file"},"max":{"type":"integer"},`+pRecipe+`,`+pPreview, "input"),
				Handler:     toolPreview},
			{Name: "contact_sheet", Title: "Contact sheet", Annotations: wr,
				Description: "Use to review a batch of photos or edits in one look: lays out many pictures in one labelled grid image (1-based index + file name under each) so a batch can be reviewed in a single look. Cells map back to files in the result.",
				InputSchema: schemaJSON(`"inputs":{"type":"array","items":{"type":"string"}},"output":{"type":"string"},"cell":{"type":"integer","description":"cell size, default 256"},"cols":{"type":"integer"},"label":{"type":"string","enum":["name","index","none"]},"title":{"type":"string"},`+pRecipe+`,`+pPreview, "inputs", "output"),
				Handler:     toolContact},
			{Name: "compare", Title: "Compare two images", Annotations: ro,
				Description: "Use to check how different two versions of a picture are: MAE %, mean colours and difference, mean CIE76 ΔE and max channel difference between two same-size images.",
				InputSchema: schemaJSON(`"a":{"type":"string"},"b":{"type":"string"}`, "a", "b"),
				Handler:     toolCompare},
			{Name: "list_params", Title: "Parameter list", Annotations: ro,
				Description: "Use to look up which edit parameters exist and their ranges: every render parameter with range, default, unit, group and meaning.",
				InputSchema: schemaJSON(``), Handler: func(context.Context, json.RawMessage) (*mcp.Result, error) {
					return mcp.JSONResult(map[string]any{"params": render.Describe(), "looks": lookDocs()})
				}},
			{Name: "schema", Title: "Recipe JSON Schema", Annotations: ro,
				Description: "Use before writing a recipe or batch file by hand: JSON Schema of the recipe (params, geometry, raw, output) and of batch files.",
				InputSchema: schemaJSON(``), Handler: func(context.Context, json.RawMessage) (*mcp.Result, error) {
					return mcp.JSONResult(recipeSchema())
				}},
			{Name: "lut_apply", Title: "Apply a LUT", Annotations: wr,
				Description: "Use to apply a colour look-up table or film emulation: applies a colour LUT (.cube, .3dl, CLF, HaldCLUT .png, or any LUT format this build reads) to a picture, with a blend amount.",
				InputSchema: schemaJSON(`"input":{"type":"string"},"output":{"type":"string"},"lut":{"type":"string"},"amount":{"type":"number","minimum":0,"maximum":100},"interp":{"type":"string","enum":["tetrahedral","trilinear"]},`+pPreview, "input", "output", "lut"),
				Handler:     toolLUT},
		},
	}
}

func lookDocs() map[string]string {
	m := map[string]string{}
	for k, l := range analyze.Looks {
		m[k] = l.Doc
	}
	return m
}

func decodeArgs(args json.RawMessage, v any) error {
	d := json.NewDecoder(bytes.NewReader(args))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return &cliError{Code: "invalid_arguments", Message: err.Error(), Hint: "see the tool's inputSchema", exit: exitUsage}
	}
	return nil
}

// recipeArg builds a recipe from a recipe argument (object or path) and a
// params object merged over it.
func recipeArg(rec, params json.RawMessage) (*recipe.Recipe, error) {
	r, err := loadRecipeRef(rec, ".")
	if err != nil {
		return nil, invalidErr(err)
	}
	if len(params) > 0 && string(params) != "null" {
		p, err := recipe.Parse(params)
		if err != nil {
			return nil, invalidErr(err)
		}
		r = recipe.Merge(r, p)
	}
	return r, nil
}

// withPreview adds a small JPEG of path (long edge 768) as image content.
func withPreview(res *mcp.Result, path string, want bool) (*mcp.Result, error) {
	if !want || res == nil {
		return res, nil
	}
	img, _, err := loadSmall(path, 768, develop.Options{})
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, analyze.ToRGBA(img), &jpeg.Options{Quality: 80}); err != nil {
		return nil, err
	}
	res.Content = append(res.Content, mcp.Content{Type: "image", MimeType: "image/jpeg",
		Data: base64.StdEncoding.EncodeToString(buf.Bytes())})
	return res, nil
}

func toolInfo(_ context.Context, args json.RawMessage) (*mcp.Result, error) {
	var a struct {
		Inputs []string `json:"inputs"`
	}
	if err := decodeArgs(args, &a); err != nil {
		return nil, err
	}
	files, err := expandInputs(a.Inputs)
	if err != nil {
		return nil, classify(err)
	}
	var out []*Info
	for _, f := range files {
		in, err := probe(f)
		if err != nil {
			return nil, classify(err)
		}
		out = append(out, in)
	}
	return mcp.JSONResult(map[string]any{"files": out})
}

func toolAnalyze(_ context.Context, args json.RawMessage) (*mcp.Result, error) {
	var a struct {
		Input  string      `json:"input"`
		MaxDim *int        `json:"max_dim"`
		Face   *[4]float64 `json:"face"`
		NoSkin bool        `json:"no_skin"`
	}
	if err := decodeArgs(args, &a); err != nil {
		return nil, err
	}
	md := 1024
	if a.MaxDim != nil {
		md = *a.MaxDim
	}
	r, err := analyzeFile(a.Input, md, a.Face, a.NoSkin)
	if err != nil {
		return nil, classify(err)
	}
	return mcp.JSONResult(r)
}

func toolAuto(_ context.Context, args json.RawMessage) (*mcp.Result, error) {
	var a struct {
		Input         string          `json:"input"`
		Look          string          `json:"look"`
		Targets       json.RawMessage `json:"targets"`
		Face          *[4]float64     `json:"face"`
		DetectSkin    bool            `json:"detect_skin"`
		Style         json.RawMessage `json:"style"`
		SaveRecipe    string          `json:"save_recipe"`
		RenderOutput  string          `json:"render_output"`
		ReturnPreview bool            `json:"return_preview"`
	}
	if err := decodeArgs(args, &a); err != nil {
		return nil, err
	}
	req := autoRequest{Look: a.Look, Face: a.Face, Detect: a.DetectSkin, MaxDim: 400}
	if len(a.Targets) > 0 {
		if err := strictJSON(a.Targets, &req.Targets); err != nil {
			return nil, invalidErr(fmt.Errorf("targets: %w", err))
		}
	}
	if len(a.Style) > 0 {
		st, err := loadRecipeRef(a.Style, ".")
		if err != nil {
			return nil, invalidErr(err)
		}
		req.Style = st
	}
	o, err := autoFile(a.Input, req)
	if err != nil {
		return nil, classify(err)
	}
	if a.SaveRecipe != "" {
		if err := writeJSONFile(a.SaveRecipe, o.Recipe); err != nil {
			return nil, classify(err)
		}
		o.Saved = a.SaveRecipe
	}
	if a.RenderOutput != "" {
		jobs := []job{{In: a.Input, Out: a.RenderOutput, Recipe: o.Recipe}}
		if err := prepare(jobs); err != nil {
			return nil, err
		}
		r := process(jobs[0])
		if r.Error != nil {
			return nil, r.Error
		}
		o.Render = &r
	}
	res, err := mcp.JSONResult(o)
	if err != nil {
		return nil, err
	}
	if a.RenderOutput != "" {
		return withPreview(res, a.RenderOutput, a.ReturnPreview)
	}
	return res, nil
}

func toolEdit(_ context.Context, args json.RawMessage) (*mcp.Result, error) {
	var a struct {
		Input         string          `json:"input"`
		Output        string          `json:"output"`
		Recipe        json.RawMessage `json:"recipe"`
		Params        json.RawMessage `json:"params"`
		DryRun        bool            `json:"dry_run"`
		ReturnPreview bool            `json:"return_preview"`
	}
	if err := decodeArgs(args, &a); err != nil {
		return nil, err
	}
	r, err := recipeArg(a.Recipe, a.Params)
	if err != nil {
		return nil, err
	}
	jobs := []job{{In: a.Input, Out: a.Output, Recipe: r}}
	if err := prepare(jobs); err != nil {
		return nil, err
	}
	if a.DryRun {
		return mcp.JSONResult(map[string]any{"valid": true, "in": a.Input, "out": a.Output, "format": jobs[0].Format, "recipe": r})
	}
	res := process(jobs[0])
	if res.Error != nil {
		return nil, res.Error
	}
	out, err := mcp.JSONResult(res)
	if err != nil {
		return nil, err
	}
	return withPreview(out, a.Output, a.ReturnPreview)
}

func toolBatch(_ context.Context, args json.RawMessage) (*mcp.Result, error) {
	var a struct {
		BatchFile
		Parallel int  `json:"parallel"`
		DryRun   bool `json:"dry_run"`
	}
	if err := decodeArgs(args, &a); err != nil {
		return nil, err
	}
	jobs, err := jobsFromBatch(a.BatchFile, ".", &recipe.Recipe{}, "batch")
	if err != nil {
		return nil, classify(err)
	}
	if err := prepare(jobs); err != nil {
		return nil, err
	}
	if a.DryRun {
		outs := make([]map[string]string, len(jobs))
		for i, j := range jobs {
			outs[i] = map[string]string{"in": j.In, "out": j.Out, "format": j.Format}
		}
		return mcp.JSONResult(map[string]any{"valid": true, "jobs": outs})
	}
	n := a.Parallel
	if n <= 0 {
		n = defaultJobs(len(jobs))
	}
	results := processAll(jobs, n, func(EditResult) {})
	failed := 0
	for _, r := range results {
		if r.Error != nil {
			failed++
		}
	}
	res, err := mcp.JSONResult(map[string]any{"ok": len(results) - failed, "failed": failed, "results": results})
	if res != nil && failed > 0 {
		res.IsError = failed == len(results)
	}
	return res, err
}

func toolPreview(_ context.Context, args json.RawMessage) (*mcp.Result, error) {
	var a struct {
		Input         string          `json:"input"`
		Output        string          `json:"output"`
		Max           int             `json:"max"`
		Recipe        json.RawMessage `json:"recipe"`
		Params        json.RawMessage `json:"params"`
		ReturnPreview bool            `json:"return_preview"`
	}
	if err := decodeArgs(args, &a); err != nil {
		return nil, err
	}
	r, err := recipeArg(a.Recipe, a.Params)
	if err != nil {
		return nil, err
	}
	if a.Output == "" {
		f, err := os.CreateTemp("", "pixclia-preview-*.jpg")
		if err != nil {
			return nil, err
		}
		f.Close()
		a.Output = f.Name()
	}
	p, err := previewFile(a.Input, a.Output, a.Max, r)
	if err != nil {
		return nil, classify(err)
	}
	res, err := mcp.JSONResult(p)
	if err != nil {
		return nil, err
	}
	return withPreview(res, a.Output, a.ReturnPreview)
}

func toolContact(_ context.Context, args json.RawMessage) (*mcp.Result, error) {
	var a struct {
		Inputs        []string        `json:"inputs"`
		Output        string          `json:"output"`
		Cell          int             `json:"cell"`
		Cols          int             `json:"cols"`
		Label         string          `json:"label"`
		Title         string          `json:"title"`
		Recipe        json.RawMessage `json:"recipe"`
		Params        json.RawMessage `json:"params"`
		ReturnPreview bool            `json:"return_preview"`
	}
	if err := decodeArgs(args, &a); err != nil {
		return nil, err
	}
	files, err := expandInputs(a.Inputs)
	if err != nil {
		return nil, classify(err)
	}
	o := contactOpts{Cell: a.Cell, Cols: a.Cols, Label: a.Label, Title: a.Title}
	if len(a.Recipe) > 0 || len(a.Params) > 0 {
		if o.Recipe, err = recipeArg(a.Recipe, a.Params); err != nil {
			return nil, err
		}
	}
	c, err := contactSheet(files, a.Output, o)
	if err != nil {
		return nil, classify(err)
	}
	res, err := mcp.JSONResult(c)
	if err != nil {
		return nil, err
	}
	if a.ReturnPreview { // the sheet is meant to be looked at: send it at up to 1536 px
		img, _, err := loadSmall(a.Output, 1536, develop.Options{})
		if err == nil {
			var buf bytes.Buffer
			if jpeg.Encode(&buf, analyze.ToRGBA(img), &jpeg.Options{Quality: 82}) == nil {
				res.Content = append(res.Content, mcp.Content{Type: "image", MimeType: "image/jpeg",
					Data: base64.StdEncoding.EncodeToString(buf.Bytes())})
			}
		}
	}
	return res, nil
}

func toolCompare(_ context.Context, args json.RawMessage) (*mcp.Result, error) {
	var a struct {
		A string `json:"a"`
		B string `json:"b"`
	}
	if err := decodeArgs(args, &a); err != nil {
		return nil, err
	}
	r, err := compareFiles(a.A, a.B)
	if err != nil {
		return nil, classify(err)
	}
	return mcp.JSONResult(r)
}

func toolLUT(ctx context.Context, args json.RawMessage) (*mcp.Result, error) {
	var a struct {
		Input         string   `json:"input"`
		Output        string   `json:"output"`
		LUT           string   `json:"lut"`
		Amount        *float64 `json:"amount"`
		Interp        string   `json:"interp"`
		ReturnPreview bool     `json:"return_preview"`
	}
	if err := decodeArgs(args, &a); err != nil {
		return nil, err
	}
	key := "lut"
	if filepath.Ext(a.LUT) == ".png" {
		key = "hald"
	}
	params := map[string]any{key: a.LUT}
	if a.Amount != nil {
		params["lutAmount"] = *a.Amount
	}
	if a.Interp != "" {
		params["lutInterp"] = a.Interp
	}
	pb, _ := json.Marshal(params)
	eargs, _ := json.Marshal(map[string]any{"input": a.Input, "output": a.Output, "params": json.RawMessage(pb), "return_preview": a.ReturnPreview})
	return toolEdit(ctx, eargs)
}
