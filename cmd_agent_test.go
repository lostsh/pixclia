package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// photo writes a synthetic 160×120 JPEG: a grey ramp, a skin-coloured
// face and two colour patches, darkened by gain.
func photo(t *testing.T, path string, gain float64) {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 160, 120))
	for y := 0; y < 120; y++ {
		for x := 0; x < 160; x++ {
			v := 30 + 180*float64(x)/160
			c := color.RGBA{uint8(v * gain), uint8(v * gain), uint8(v * gain), 255}
			switch {
			case x > 64 && x < 96 && y > 24 && y < 60:
				c = color.RGBA{uint8(200 * gain), uint8(150 * gain), uint8(120 * gain), 255}
			case y > 96 && x < 48:
				c = color.RGBA{40, uint8(140 * gain), 50, 255}
			}
			img.Set(x, y, c)
		}
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := jpeg.Encode(f, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
}

// pix runs the CLI in-process and returns stdout, stderr and the exit code.
func pix(t *testing.T, args ...string) (string, string, int) {
	t.Helper()
	var out, errb bytes.Buffer
	code := runMain(args, strings.NewReader(""), &out, &errb)
	return out.String(), errb.String(), code
}

func mustJSON(t *testing.T, s string, v any) {
	t.Helper()
	if err := json.Unmarshal([]byte(s), v); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, s)
	}
}

func size(t *testing.T, path string) (int, int) {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	cfg, _, err := image.DecodeConfig(f)
	if err != nil {
		t.Fatal(err)
	}
	return cfg.Width, cfg.Height
}

func TestEditSubcommandGeometryAndJSON(t *testing.T) {
	dir := t.TempDir()
	in := filepath.Join(dir, "in.jpg")
	photo(t, in, 1)
	out := filepath.Join(dir, "o", "out.jpg")
	stdout, stderr, code := pix(t, "edit", in, "-o", out, "--set", "exposure=0.3", "--rotate", "90",
		"--crop", "0,0,1,0.5", "--resize", "40", "--json")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	var res EditResult
	mustJSON(t, stdout, &res)
	// 160×120 -> rotate -> 120×160 -> top half 120×80 -> long edge 40.
	if w, h := size(t, out); w != 40 || h != 27 || res.Width != 40 || res.Bytes == 0 {
		t.Fatalf("size %dx%d, result %+v", w, h, res)
	}
	// Errors: JSON on stderr, exit codes.
	_, stderr, code = pix(t, "edit", in, "-o", out, "--set", "nosuch=1", "--json")
	var e struct {
		Error cliError `json:"error"`
	}
	mustJSON(t, stderr, &e)
	if code != exitInvalid || e.Error.Code != "invalid_recipe" || e.Error.Hint == "" {
		t.Fatalf("invalid param: exit %d %s", code, stderr)
	}
	if _, _, code = pix(t, "edit", filepath.Join(dir, "missing.jpg"), "-o", out); code != exitNotFound {
		t.Errorf("missing input: exit %d", code)
	}
	if _, _, code = pix(t, "edit", in, "-o", in); code != exitUsage {
		t.Errorf("overwrite of the input: exit %d", code)
	}
	if _, _, code = pix(t, "edit", in, "--bogus"); code != exitUsage {
		t.Errorf("bad flag: exit %d", code)
	}
	// Dry run validates and writes nothing.
	dry := filepath.Join(dir, "dry.jpg")
	stdout, _, code = pix(t, "edit", in, dry, "--set", "temp=10", "--dry-run", "--json")
	if code != 0 || !strings.Contains(stdout, `"valid": true`) {
		t.Fatalf("dry run: %d %s", code, stdout)
	}
	if _, err := os.Stat(dry); err == nil {
		t.Error("dry run wrote a file")
	}
	// 16-bit PNG and TIFF, and max-bytes.
	for _, ext := range []string{".png", ".tif"} {
		if _, stderr, code := pix(t, "edit", in, "-o", filepath.Join(dir, "d16"+ext), "--depth", "16"); code != 0 {
			t.Errorf("16-bit %s: %s", ext, stderr)
		}
	}
	small := filepath.Join(dir, "small.jpg")
	stdout, stderr, code = pix(t, "edit", in, "-o", small, "--max-bytes", "1500", "--json")
	mustJSON(t, stdout, &res)
	if code != 0 || res.Bytes > 1500 || res.Quality >= 95 {
		t.Fatalf("max-bytes: %d %s %+v", code, stderr, res)
	}
}

func TestRecipeBatchAndTemplates(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src")
	os.Mkdir(src, 0o755)
	for _, n := range []string{"a", "b", "c"} {
		photo(t, filepath.Join(src, n+".jpg"), 0.6)
	}
	rec := filepath.Join(dir, "warm.json")
	os.WriteFile(rec, []byte(`{"look":"warm","params":{"temp":20},"resize":{"long":64},"output":{"quality":85}}`), 0o644)
	outDir := filepath.Join(dir, "out")
	stdout, stderr, code := pix(t, "batch", "--recipe", rec, "--out-dir", outDir, "--name", "{name}_{look}.{ext}", src, "--json")
	if code != 0 {
		t.Fatalf("batch: %d %s", code, stderr)
	}
	var br struct {
		OK      int          `json:"ok"`
		Results []EditResult `json:"results"`
	}
	mustJSON(t, stdout, &br)
	if br.OK != 3 {
		t.Fatalf("batch result %s", stdout)
	}
	if w, _ := size(t, filepath.Join(outDir, "b_warm.jpg")); w != 64 {
		t.Errorf("width %d", w)
	}
	// Object batch file: shared recipe by path, inputs glob, explicit job
	// with its own params, and a failing job (exit 6).
	bf := map[string]any{
		"recipe": "warm.json", "inputs": []string{filepath.Join(src, "a*.jpg")}, "out_dir": outDir, "name": "{index}-{name}.jpg",
		"jobs": []map[string]any{
			{"in": filepath.Join(src, "b.jpg"), "out": filepath.Join(outDir, "bb.png"), "params": map[string]any{"bw": 1}},
			{"in": filepath.Join(src, "nope.jpg"), "out": filepath.Join(outDir, "x.jpg")},
		},
	}
	data, _ := json.Marshal(bf)
	jf := filepath.Join(dir, "jobs.json")
	os.WriteFile(jf, data, 0o644)
	stdout, _, code = pix(t, "batch", jf, "--json", "--jobs", "2")
	mustJSON(t, stdout, &br)
	if code != exitPartial || br.OK != 2 {
		t.Fatalf("object batch: exit %d %s", code, stdout)
	}
	if _, err := os.Stat(filepath.Join(outDir, "1-a.jpg")); err != nil {
		t.Error(err)
	}
	// Invalid job is caught before any work.
	os.WriteFile(jf, []byte(`[{"in":"`+filepath.Join(src, "a.jpg")+`","out":"`+filepath.Join(dir, "z.jpg")+`","params":{"exposure":99}}]`), 0o644)
	if _, _, code = pix(t, "--batch", jf); code != exitInvalid {
		t.Errorf("invalid legacy batch: exit %d", code)
	}
	// --save-recipe writes a replayable recipe.
	saved := filepath.Join(dir, "saved.json")
	if _, stderr, code := pix(t, "edit", filepath.Join(src, "a.jpg"), "-o", filepath.Join(dir, "s.jpg"), "--set", "exposure=0.4", "--aspect", "1:1", "--save-recipe", saved); code != 0 {
		t.Fatal(stderr)
	}
	if _, stderr, code := pix(t, "edit", filepath.Join(src, "b.jpg"), "-o", filepath.Join(dir, "s2.jpg"), "--recipe", saved); code != 0 {
		t.Fatal(stderr)
	}
	if w, h := size(t, filepath.Join(dir, "s2.jpg")); w != h {
		t.Errorf("replayed recipe lost the crop: %dx%d", w, h)
	}
}

func TestInfoAnalyzeAutoPreviewContact(t *testing.T) {
	dir := t.TempDir()
	in := filepath.Join(dir, "dark.jpg")
	photo(t, in, 0.35)
	stdout, stderr, code := pix(t, "info", in, "--json")
	var info Info
	mustJSON(t, stdout, &info)
	if code != 0 || info.Format != "jpeg" || info.Width != 160 || info.JPEG.Quality < 85 || info.JPEG.Quality > 95 {
		t.Fatalf("info: %d %s %s", code, stdout, stderr)
	}
	stdout, _, code = pix(t, "analyze", in, "--json")
	var an AnalyzeResult
	mustJSON(t, stdout, &an)
	if code != 0 || an.Report == nil || an.Luma.P50 > 0.4 || len(an.Hints) == 0 {
		t.Fatalf("analyze: %s", stdout)
	}
	rec := filepath.Join(dir, "auto.json")
	rendered := filepath.Join(dir, "auto.jpg")
	stdout, stderr, code = pix(t, "auto", in, "--look", "neutral", "--face", "0.4,0.2,0.6,0.5", "-o", rec, "--render", rendered, "--json")
	if code != 0 {
		t.Fatalf("auto: %s", stderr)
	}
	var ao struct {
		Solved map[string]float64 `json:"solved"`
		Saved  string             `json:"saved"`
	}
	mustJSON(t, stdout, &ao)
	if ao.Solved["exposure"] <= 0 || ao.Saved != rec {
		t.Fatalf("auto result %s", stdout)
	}
	after, _, _ := pix(t, "analyze", rendered, "--json")
	var an2 AnalyzeResult
	mustJSON(t, after, &an2)
	if an2.Luma.P50 <= an.Luma.P50 {
		t.Errorf("auto did not brighten: %g -> %g", an.Luma.P50, an2.Luma.P50)
	}
	pv := filepath.Join(dir, "pv.jpg")
	if _, stderr, code := pix(t, "preview", in, pv, "--max", "50", "--recipe", rec); code != 0 {
		t.Fatal(stderr)
	}
	if w, _ := size(t, pv); w != 50 {
		t.Errorf("preview width %d", w)
	}
	sheet := filepath.Join(dir, "sheet.jpg")
	stdout, stderr, code = pix(t, "contact", in, rendered, pv, "-o", sheet, "--cell", "100", "--json")
	var cs ContactResult
	mustJSON(t, stdout, &cs)
	if code != 0 || len(cs.Cells) != 3 || cs.Cells[1].W != 100 {
		t.Fatalf("contact: %s %s", stdout, stderr)
	}
	if w, _ := size(t, sheet); w != cs.Width {
		t.Errorf("sheet width %d vs %d", w, cs.Width)
	}
	stdout, _, _ = pix(t, "compare", in, in, "--json")
	var cr CompareResult
	mustJSON(t, stdout, &cr)
	if cr.MAE != 0 {
		t.Errorf("self compare MAE %g", cr.MAE)
	}
}

func TestSchemaFormatsVersionParams(t *testing.T) {
	stdout, _, code := pix(t, "schema")
	var s map[string]any
	mustJSON(t, stdout, &s)
	defs := s["$defs"].(map[string]any)
	props := defs["params"].(map[string]any)["properties"].(map[string]any)
	if code != 0 || props["exposure"].(map[string]any)["maximum"] != 5.0 || defs["batch"] == nil {
		t.Fatalf("schema: %v", props["exposure"])
	}
	stdout, _, _ = pix(t, "formats", "--json")
	var f Formats
	mustJSON(t, stdout, &f)
	if len(f.Output) < 3 || len(f.LUT) < 5 || len(f.Looks) < 4 {
		t.Errorf("formats %+v", f)
	}
	stdout, _, _ = pix(t, "params", "--json")
	var ps []map[string]any
	mustJSON(t, stdout, &ps)
	if len(ps) < 60 {
		t.Errorf("%d params", len(ps))
	}
	if stdout, _, _ = pix(t, "--list-params"); !strings.Contains(stdout, "exposure\n") {
		t.Errorf("--list-params: %q", stdout)
	}
	if stdout, _, _ = pix(t, "version", "--json"); !strings.Contains(stdout, `"version"`) {
		t.Errorf("version: %s", stdout)
	}
	if _, _, code = pix(t, "nosuch"); code != exitUsage {
		t.Errorf("unknown command exit %d", code)
	}
}

// TestMCPServer drives `pixclia mcp` over pipes with real tools.
func TestMCPServer(t *testing.T) {
	dir := t.TempDir()
	in := filepath.Join(dir, "in.jpg")
	photo(t, in, 0.5)
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	done := make(chan int, 1)
	go func() {
		code := runMain([]string{"mcp"}, inR, outW, io.Discard)
		outW.Close()
		done <- code
	}()
	sc := bufio.NewScanner(outR)
	sc.Buffer(make([]byte, 1<<20), 1<<26)
	id := 0
	call := func(method string, params any) map[string]any {
		t.Helper()
		id++
		b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
		inW.Write(append(b, '\n'))
		if !sc.Scan() {
			t.Fatal("no response")
		}
		var m map[string]any
		mustJSON(t, sc.Text(), &m)
		if m["error"] != nil {
			t.Fatalf("%s: %v", method, m["error"])
		}
		return m["result"].(map[string]any)
	}
	tool := func(name string, args any) (map[string]any, []any) {
		t.Helper()
		r := call("tools/call", map[string]any{"name": name, "arguments": args})
		content := r["content"].([]any)
		if r["isError"] == true {
			t.Fatalf("%s failed: %v", name, content)
		}
		var v map[string]any
		mustJSON(t, content[0].(map[string]any)["text"].(string), &v)
		return v, content
	}
	init := call("initialize", map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "test", "version": "0"}})
	if init["serverInfo"].(map[string]any)["name"] != "pixclia" {
		t.Fatalf("initialize %v", init)
	}
	tools := call("tools/list", nil)["tools"].([]any)
	names := map[string]bool{}
	for _, tl := range tools {
		names[tl.(map[string]any)["name"].(string)] = true
	}
	for _, n := range []string{"info", "analyze", "auto", "edit", "batch", "preview", "contact_sheet", "compare", "list_params", "schema", "lut_apply"} {
		if !names[n] {
			t.Errorf("tool %s missing", n)
		}
	}
	if v, _ := tool("info", map[string]any{"inputs": []string{in}}); len(v["files"].([]any)) != 1 {
		t.Errorf("info %v", v)
	}
	if v, _ := tool("analyze", map[string]any{"input": in}); v["luma"] == nil {
		t.Errorf("analyze %v", v)
	}
	out := filepath.Join(dir, "e.jpg")
	v, content := tool("edit", map[string]any{"input": in, "output": out, "params": map[string]any{"exposure": 0.5, "resize": map[string]any{"long": 80}}, "return_preview": true})
	if v["width"] != 80.0 || len(content) != 2 || content[1].(map[string]any)["type"] != "image" {
		t.Fatalf("edit %v (%d content items)", v, len(content))
	}
	if v, _ := tool("auto", map[string]any{"input": in, "look": "natural"}); v["recipe"] == nil {
		t.Errorf("auto %v", v)
	}
	sheet := filepath.Join(dir, "sheet.jpg")
	if v, _ := tool("contact_sheet", map[string]any{"inputs": []string{in, out}, "output": sheet, "cell": 64}); len(v["cells"].([]any)) != 2 {
		t.Errorf("contact %v", v)
	}
	if v, _ := tool("batch", map[string]any{"inputs": []string{in}, "out_dir": filepath.Join(dir, "b"), "recipe": map[string]any{"temp": 10}}); v["ok"] != 1.0 {
		t.Errorf("batch %v", v)
	}
	cube := filepath.Join(dir, "id.cube")
	os.WriteFile(cube, []byte("LUT_3D_SIZE 2\n0 0 0\n1 0 0\n0 1 0\n1 1 0\n0 0 1\n1 0 1\n0 1 1\n1 1 1\n"), 0o644)
	if v, _ := tool("lut_apply", map[string]any{"input": in, "output": filepath.Join(dir, "l.jpg"), "lut": cube, "amount": 50}); v["out"] == nil {
		t.Errorf("lut_apply %v", v)
	}
	if v, _ := tool("compare", map[string]any{"a": in, "b": in}); v["mae_percent"] != 0.0 {
		t.Errorf("compare %v", v)
	}
	// A tool error is a result with isError and a JSON error body.
	r := call("tools/call", map[string]any{"name": "edit", "arguments": map[string]any{"input": in, "output": out, "params": map[string]any{"nosuch": 1}}})
	if r["isError"] != true || !strings.Contains(r["content"].([]any)[0].(map[string]any)["text"].(string), `"invalid_recipe"`) {
		t.Errorf("tool error %v", r)
	}
	inW.Close()
	if code := <-done; code != 0 {
		t.Errorf("mcp exit %d", code)
	}
}
