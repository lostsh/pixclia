package recipe

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseForms(t *testing.T) {
	// A plain params object, with geometry keys mixed in, is a recipe.
	r, err := Parse([]byte(`{"exposure": 0.5, "resize": {"long": 100}, "rotate": 90}`))
	if err != nil {
		t.Fatal(err)
	}
	if string(r.Params["exposure"]) != "0.5" || r.Resize == nil || r.Resize.Long != 100 || r.Rotate != 90 {
		t.Fatalf("plain params: %+v", r)
	}
	// Full form, geometry inside params is moved out.
	r, err = Parse([]byte(`{"look":"x","params":{"temp":-10,"crop":{"aspect":"1:1"}},"output":{"quality":80},"raw":{"wb":"camera"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if r.Crop == nil || r.Crop.Aspect != "1:1" || r.Params["crop"] != nil || r.Output.Quality != 80 || r.Raw.WB != "camera" {
		t.Fatalf("full form: %+v", r)
	}
	c, err := r.Compile()
	if err != nil {
		t.Fatal(err)
	}
	if c.Params.Get("temp") != -10 || c.Raw.WB != "camera" || c.Output.Depth != 8 {
		t.Fatalf("compiled: %+v", c)
	}
	// Strictness.
	for _, bad := range []string{
		`{"nosuch": 1}`, `{"exposure": 9}`, `{"output": {"qualiti": 3}}`, `{"rotate": 45}`,
		`{"output": {"color_space": "rec2020"}}`, `{"resize": {"long": 10, "width": 5}}`, `[1]`,
	} {
		r, err := Parse([]byte(bad))
		if err == nil {
			_, err = r.Compile()
		}
		if err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
}

func TestMergeAndRoundTrip(t *testing.T) {
	base, _ := Parse([]byte(`{"params":{"exposure":0.5,"temp":5},"resize":{"long":100},"output":{"quality":80}}`))
	over := &Recipe{}
	if err := over.SetString("temp=-20,rotate=180,lut=a.cube"); err != nil {
		t.Fatal(err)
	}
	over.Output = &Output{Depth: 16}
	m := Merge(base, over)
	if string(m.Params["temp"]) != "-20" || string(m.Params["exposure"]) != "0.5" || m.Rotate != 180 ||
		m.Output.Quality != 80 || m.Output.Depth != 16 || string(m.Params["lut"]) != `"a.cube"` {
		t.Fatalf("merge: %+v %+v", m, m.Output)
	}
	if string(base.Params["temp"]) != "5" {
		t.Error("merge modified its base")
	}
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	back, err := Parse(b)
	if err != nil || back.Rotate != 180 || back.Resize.Long != 100 || string(back.Params["temp"]) != "-20" {
		t.Fatalf("round trip %s: %+v %v", b, back, err)
	}
	if !strings.Contains(string(b), `"params":{"exposure":0.5,"lut":"a.cube","temp":-20}`) {
		t.Errorf("params not sorted: %s", b)
	}
}

func TestCropParseAndOutputPath(t *testing.T) {
	c, err := ParseCrop("0.1,0,0.9,1@16:9")
	if err != nil || c.Rect[0] != 0.1 || c.Aspect != "16:9" {
		t.Fatalf("%+v %v", c, err)
	}
	if c, err = ParseCrop("px:10,20,300,200"); err != nil || c.Px[2] != 300 {
		t.Fatalf("%+v %v", c, err)
	}
	if _, err := ParseCrop("1,2,3"); err == nil {
		t.Error("bad crop accepted")
	}
	o := Output{Depth: 16}
	if _, err := o.CheckOutputPath("a.jpg"); err == nil {
		t.Error("16-bit JPEG accepted")
	}
	if f, err := o.CheckOutputPath("a.tif"); err != nil || f != "tiff" {
		t.Errorf("16-bit TIFF: %s %v", f, err)
	}
	o = Output{Format: "png"}
	if _, err := o.CheckOutputPath("a.jpg"); err == nil {
		t.Error("format/extension mismatch accepted")
	}
}

func TestLoadResolvesPaths(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "look.cube"), []byte("LUT_3D_SIZE 2\n0 0 0\n1 0 0\n0 1 0\n1 1 0\n0 0 1\n1 0 1\n0 1 1\n1 1 1\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "r.json"), []byte(`{"lut":"look.cube","lutAmount":50}`), 0o644)
	r, err := Load(filepath.Join(dir, "r.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Compile(); err != nil {
		t.Fatalf("lut next to the recipe not found: %v", err)
	}
}
