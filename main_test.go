package main

import (
	"encoding/json"
	"image"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lostsh/rawroom/internal/lut"
)

func writeJPEG(t *testing.T, path string) {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 64, 48))
	for i := range img.Pix {
		img.Pix[i] = uint8(i * 7)
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := jpeg.Encode(f, img, nil); err != nil {
		t.Fatal(err)
	}
}

func TestCLISingleAndBatch(t *testing.T) {
	dir := t.TempDir()
	in := filepath.Join(dir, "in.jpg")
	writeJPEG(t, in)
	out := filepath.Join(dir, "out.jpg")
	if err := run([]string{in, out, "--set", "exposure=0.5,temp=-20", "--quality", "90"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(out); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{in, out, "--set", "nosuch=1"}); err == nil || !strings.Contains(err.Error(), "unknown parameter") {
		t.Fatalf("unknown parameter not rejected: %v", err)
	}

	jobs := []map[string]any{
		{"in": in, "out": filepath.Join(dir, "b1.jpg"), "params": map[string]any{"shadows": 30, "curves": map[string]any{"rgb": [][]float64{{0, 0.02}, {1, 1}}}}, "quality": 95},
		{"in": in, "out": filepath.Join(dir, "b2.jpg"), "params": map[string]any{}, "look": "Velvia"},
	}
	data, _ := json.Marshal(jobs)
	jobsFile := filepath.Join(dir, "jobs.json")
	os.WriteFile(jobsFile, data, 0o644)
	times := filepath.Join(dir, "times.json")
	if err := run([]string{"--batch", jobsFile, "--times", times}); err != nil {
		t.Fatal(err)
	}
	var tf struct {
		Images []Timing `json:"images"`
		Total  float64  `json:"total"`
	}
	raw, _ := os.ReadFile(times)
	if err := json.Unmarshal(raw, &tf); err != nil || len(tf.Images) != 2 || tf.Total <= 0 {
		t.Fatalf("times file: %v %s", err, raw)
	}
}

func TestCLIStandards(t *testing.T) {
	dir := t.TempDir()
	in := filepath.Join(dir, "in.jpg")
	writeJPEG(t, in)
	// Identity cube, PNG output at 8 and 16 bits.
	cube := filepath.Join(dir, "id.cube")
	os.WriteFile(cube, []byte("LUT_3D_SIZE 2\n0 0 0\n1 0 0\n0 1 0\n1 1 0\n0 0 1\n1 0 1\n0 1 1\n1 1 1\n"), 0o644)
	for _, depth := range []string{"8", "16"} {
		out := filepath.Join(dir, "o"+depth+".png")
		if err := run([]string{in, out, "--set", "lut=" + cube + ",lutAmount=80", "--depth", depth}); err != nil {
			t.Fatal(err)
		}
		f, _ := os.Open(out)
		cfg, err := png.DecodeConfig(f)
		f.Close()
		if err != nil || cfg.Width != 64 {
			t.Fatalf("depth %s: %v %+v", depth, err, cfg)
		}
	}
	if err := run([]string{in, filepath.Join(dir, "o.jpg"), "--depth", "16"}); err == nil {
		t.Error("--depth 16 with JPEG output accepted")
	}
	// hald2cube on a level-2 identity hald, then use the cube.
	hald := filepath.Join(dir, "h.png")
	f, _ := os.Create(hald)
	png.Encode(f, lut.IdentityHald(2))
	f.Close()
	cube2 := filepath.Join(dir, "h.cube")
	if err := run([]string{"hald2cube", hald, cube2, "--size", "5"}); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{in, filepath.Join(dir, "h.jpg"), "--set", "lut=" + cube2}); err != nil {
		t.Fatal(err)
	}
	// xmp2json output is valid params JSON.
	var out, errOut strings.Builder
	if err := xmp2json("internal/preset/testdata/peva3_classic_chrome.xmp", &out, &errOut); err != nil {
		t.Fatal(err)
	}
	var params map[string]any
	if err := json.Unmarshal([]byte(out.String()), &params); err != nil || params["highlights"] != -50.0 {
		t.Fatalf("xmp2json: %v %s", err, out.String())
	}
	if !strings.Contains(errOut.String(), "warning:") {
		t.Errorf("no warnings printed: %q", errOut.String())
	}
}
