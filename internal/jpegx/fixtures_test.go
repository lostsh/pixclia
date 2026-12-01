package jpegx

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// TestMakeFixtures regenerates testdata/*.jpg with ImageMagick. It only
// runs when RAWROOM_MAKE_FIXTURES=1; the files are committed so the
// normal test run does not depend on external tools. The pixels are the
// synthetic testImage pattern, so the fixtures carry no third-party
// content.
func TestMakeFixtures(t *testing.T) {
	if os.Getenv("RAWROOM_MAKE_FIXTURES") != "1" {
		t.Skip("set RAWROOM_MAKE_FIXTURES=1 to regenerate")
	}
	needTool(t, "convert")
	os.MkdirAll("testdata", 0o755)
	sizes := [][2]int{{1, 1}, {7, 9}, {33, 17}, {100, 75}}
	subs := map[string]string{"444": "1x1", "422": "2x1", "420": "2x2", "440": "1x2", "411": "4x1"}
	for _, sz := range sizes {
		src := testImage(sz[0], sz[1], int64(sz[0]+sz[1]))
		for name, f := range subs {
			base := fmt.Sprintf("testdata/%dx%d_%s", sz[0], sz[1], name)
			makeWithTool(t, src, base+".jpg", "-sampling-factor", f, "-quality", "80")
			makeWithTool(t, src, base+"_prog.jpg", "-sampling-factor", f, "-quality", "80", "-interlace", "JPEG")
			if sz[0] >= 33 {
				makeWithTool(t, src, base+"_rst.jpg", "-sampling-factor", f, "-quality", "80", "-define", "jpeg:restart-interval=1")
				makeWithTool(t, src, base+"_prog_rst.jpg", "-sampling-factor", f, "-quality", "80", "-interlace", "JPEG", "-define", "jpeg:restart-interval=2")
			}
		}
		base := fmt.Sprintf("testdata/%dx%d", sz[0], sz[1])
		makeWithTool(t, src, base+"_gray_prog.jpg", "-colorspace", "Gray", "-quality", "80", "-interlace", "JPEG")
		makeWithTool(t, src, base+"_cmyk.jpg", "-colorspace", "CMYK", "-quality", "90")
	}
	files, _ := filepath.Glob("testdata/*.jpg")
	t.Logf("%d fixtures", len(files))
}
