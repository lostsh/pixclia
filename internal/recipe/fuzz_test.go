package recipe

import (
	"testing"
)

// FuzzParse parses, compiles and re-encodes recipes (see
// docs/security.md). The preset reference is dropped before compiling so
// the fuzzer does not read arbitrary files.
func FuzzParse(f *testing.F) {
	for _, s := range []string{
		`{"exposure": 0.5, "resize": {"long": 100}, "rotate": 90}`,
		`{"look":"x","params":{"temp":-10,"crop":{"aspect":"1:1"}},"output":{"quality":80},"raw":{"wb":"camera"}}`,
		`{"curves": {"rgb": [[0,0.03],[1,1]]}, "angle": -1.2, "crop": {"rect": [0,0,1,0.8], "aspect": "16:9"}}`,
		`{"hsl": {"red": {"hue": 10}}, "output": {"format": "png", "depth": 16, "max_dim": 512}}`,
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		r, err := Parse(data)
		if err != nil {
			return
		}
		r.Preset = ""
		r.Compile()
		b, err := r.MarshalJSON()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := Parse(b); err != nil {
			t.Fatalf("re-encoded recipe %s does not parse: %v", b, err)
		}
	})
}

// FuzzParseCrop parses the CLI crop forms.
func FuzzParseCrop(f *testing.F) {
	for _, s := range []string{"0,0,1,0.8@16:9", "@1:1", "px:10,20,300,200"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if c, err := ParseCrop(s); err == nil {
			c.Resolve(4000, 3000)
		}
	})
}
