package develop

// Tests on real raw files. They need LibRaw (used as a black-box decoder
// through testdata/librawdump/librawdump.c, so develop is tested
// independently of pixclia's own decoders) and the CC0 samples from scripts/fetch-samples.sh, and
// are skipped unless PIXCLIA_SAMPLES names the samples directory.
//
//	PIXCLIA_SAMPLES=/path/to/samples-raw \
//	PIXCLIA_LIBRAW=/usr/local \
//	PIXCLIA_DEVELOP_OUT=/tmp/out PIXCLIA_DUMP_CACHE=/tmp/dumps \
//	go test ./internal/develop -run Samples -v
//
// PIXCLIA_DEVELOP_OUT, if set, receives JPEGs of the developed images and
// of LibRaw's dcraw_emu rendering for visual comparison.

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"fmt"
	"image"
	"image/jpeg"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lostsh/pixclia/internal/raster"
	"github.com/lostsh/pixclia/internal/raw"
)

func samplesDir(t testing.TB) string {
	d := os.Getenv("PIXCLIA_SAMPLES")
	if d == "" {
		t.Skip("PIXCLIA_SAMPLES not set")
	}
	return d
}

func librawDir() string {
	if d := os.Getenv("PIXCLIA_LIBRAW"); d != "" {
		return d
	}
	return "/usr/local"
}

var buildDumper = sync.OnceValues(func() (string, error) {
	dir, err := os.MkdirTemp("", "librawdump")
	if err != nil {
		return "", err
	}
	bin := filepath.Join(dir, "librawdump")
	lr := librawDir()
	out, err := exec.Command("cc", "-O2", "-o", bin, "testdata/librawdump/librawdump.c",
		"-I"+filepath.Join(lr, "include"), "-L"+filepath.Join(lr, "lib"), "-lraw", "-lm").CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("building librawdump: %v\n%s", err, out)
	}
	return bin, nil
})

// loadSample decodes a raw file through LibRaw into a raw.Image. Dumps are
// cached in PIXCLIA_DUMP_CACHE (default: a directory under the system temp
// dir), as LibRaw decoding is slow.
func loadSample(t testing.TB, path string) *raw.Image {
	cache := os.Getenv("PIXCLIA_DUMP_CACHE")
	if cache == "" {
		cache = filepath.Join(os.TempDir(), "pixclia-rawdump")
	}
	os.MkdirAll(cache, 0o755)
	dump := filepath.Join(cache, filepath.Base(path)+".rawdump")
	if _, err := os.Stat(dump); err != nil {
		bin, err := buildDumper()
		if err != nil {
			t.Skipf("LibRaw (headers and library, see PIXCLIA_LIBRAW) is needed as the reference decoder: %v", err)
		}
		cmd := exec.Command(bin, path, dump)
		cmd.Env = append(os.Environ(), "LD_LIBRARY_PATH="+filepath.Join(librawDir(), "lib"))
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("librawdump %s: %v\n%s", path, err, out)
		}
	}
	im, err := readDump(dump)
	if err != nil {
		t.Fatal(err)
	}
	return im
}

// readDump parses librawdump's output into a raw.Image.
func readDump(path string) (*raw.Image, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	end := bytes.Index(data, []byte("\nEND\n"))
	if end < 0 {
		return nil, fmt.Errorf("%s: no END", path)
	}
	im := &raw.Image{}
	fl := func(s string) float64 { v, _ := strconv.ParseFloat(s, 64); return v }
	sc := bufio.NewScanner(bytes.NewReader(data[:end]))
	for sc.Scan() {
		key, rest, _ := strings.Cut(sc.Text(), " ")
		f := strings.Fields(rest)
		switch key {
		case "size":
			im.W, im.H, im.Channels = int(fl(f[0])), int(fl(f[1])), int(fl(f[2]))
		case "crop":
			im.Crop = image.Rect(int(fl(f[0])), int(fl(f[1])), int(fl(f[2])), int(fl(f[3])))
		case "cfa":
			n := int(fl(f[0]))
			im.CFAW, im.CFAH = n, n
			for i := range n * n {
				im.CFA[i/n][i%n] = uint8(fl(f[1+i]))
			}
		case "black":
			for i, v := range f {
				im.Black[i] = float32(fl(v))
			}
		case "white":
			im.White = float32(fl(f[0]))
		case "cam_mul":
			if g := fl(f[1]); g > 0 {
				im.WB = [3]float32{float32(fl(f[0]) / g), 1, float32(fl(f[2]) / g)}
			}
		case "cam_xyz":
			for i := range 9 {
				im.ColorMatrix[i/3][i%3] = fl(f[i])
			}
		case "baseline_exposure":
			if v := fl(f[0]); v > -100 { // LibRaw uses -999 for "absent"
				im.BaselineExposure = v
			}
		case "flip":
			im.Orientation = map[int]int{0: 1, 3: 3, 5: 8, 6: 6}[int(fl(f[0]))]
		case "make":
			im.Meta.Make = rest
		case "model":
			im.Meta.Model = rest
		}
	}
	px := data[end+5:]
	n := im.W * im.H * im.Channels
	if len(px) < 2*n {
		return nil, fmt.Errorf("%s: short data", path)
	}
	im.Data = make([]uint16, n)
	for i := range im.Data {
		im.Data[i] = binary.LittleEndian.Uint16(px[2*i:])
	}
	return im, nil
}

func sampleFiles(t testing.TB) []string {
	dir := samplesDir(t)
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var files []string
	for _, e := range ents {
		if f := os.Getenv("PIXCLIA_SAMPLE_FILTER"); f != "" && !strings.Contains(e.Name(), f) {
			continue
		}
		switch strings.ToLower(filepath.Ext(e.Name())) {
		case ".cr2", ".cr3", ".arw", ".rw2", ".dng", ".nef", ".raf", ".orf":
			files = append(files, filepath.Join(dir, e.Name()))
		}
	}
	return files
}

func srgbEncode(v float32) uint8 {
	x := float64(min(max(v, 0), 1))
	if x <= 0.0031308 {
		x *= 12.92
	} else {
		x = 1.055*math.Pow(x, 1/2.4) - 0.055
	}
	return uint8(math.Round(x * 255))
}

func saveJPEG(t testing.TB, path string, img *raster.Image) {
	m := image.NewRGBA(image.Rect(0, 0, img.W, img.H))
	for i := range img.W * img.H {
		m.Pix[4*i] = srgbEncode(img.Pix[3*i])
		m.Pix[4*i+1] = srgbEncode(img.Pix[3*i+1])
		m.Pix[4*i+2] = srgbEncode(img.Pix[3*i+2])
		m.Pix[4*i+3] = 255
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := jpeg.Encode(f, m, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
}

// boxDown shrinks an image by an integer factor (for viewable previews).
func boxDown(img *raster.Image, f int) *raster.Image {
	if f <= 1 {
		return img
	}
	out := raster.NewImage(img.W/f, img.H/f)
	for y := range out.H {
		for x := range out.W {
			var s [3]float32
			for dy := range f {
				for dx := range f {
					i := 3 * ((y*f+dy)*img.W + x*f + dx)
					s[0] += img.Pix[i]
					s[1] += img.Pix[i+1]
					s[2] += img.Pix[i+2]
				}
			}
			o := 3 * (y*out.W + x)
			for c := range 3 {
				out.Pix[o+c] = s[c] / float32(f*f)
			}
		}
	}
	return out
}

// TestSamplesDevelop develops every sample with the default options and
// half size, reports timings and writes JPEGs.
func TestSamplesDevelop(t *testing.T) {
	outDir := os.Getenv("PIXCLIA_DEVELOP_OUT")
	for _, f := range sampleFiles(t) {
		name := strings.TrimSuffix(filepath.Base(f), filepath.Ext(f))
		im := loadSample(t, f)
		for _, o := range []struct {
			tag string
			opt Options
		}{{"full", Options{}}, {"half", Options{Demosaic: "half"}}, {"max1024", Options{MaxDim: 1024}}} {
			Develop(im, o.opt) // warm up
			start := time.Now()
			out, err := Develop(im, o.opt)
			d := time.Since(start)
			if err != nil {
				t.Errorf("%s %s: %v", name, o.tag, err)
				continue
			}
			t.Logf("%-55s %-7s %5dx%-5d %7.1f ms", name, o.tag, out.W, out.H, float64(d.Microseconds())/1000)
			if outDir != "" && o.tag != "max1024" {
				f := max(1, max(out.W, out.H)/1600)
				saveJPEG(t, filepath.Join(outDir, name+"_"+o.tag+".jpg"), boxDown(out, f))
			}
		}
	}
}

// halfTruth makes a ground-truth camera-RGB image from real raw data: the
// superpixel (half-size) image needs no interpolation, so mosaicing it
// again and demosaicing measures each algorithm on natural image content.
func halfTruth(t testing.TB, im *raw.Image, w, h int) []float32 {
	p, err := newPipeline(im, Options{Highlights: "clip", Demosaic: "half"})
	if err != nil {
		t.Fatal(err)
	}
	full := make([]float32, 3*p.ow*p.oh)
	// reuse runHalf's arithmetic without the colour stage
	for oy := range p.oh {
		for ox := range p.ow {
			var sum [3]float32
			var cnt [3]float32
			for dy := range 2 {
				for dx := range 2 {
					x, y := 2*ox+dx, 2*oy+dy
					pos := (y%2)*2 + x%2
					v := (float32(im.Data[(p.cy+y)*im.W+p.cx+x]) - p.black[pos]) * p.scale[pos]
					v = min(max(v, 0), p.clipP[pos])
					sum[p.col[pos]] += v
					cnt[p.col[pos]]++
				}
			}
			for c := range 3 {
				full[3*(oy*p.ow+ox)+c] = sum[c] / cnt[c]
			}
		}
	}
	// centre crop
	x0, y0 := (p.ow-w)/2, (p.oh-h)/2
	out := make([]float32, 3*w*h)
	for y := range h {
		copy(out[3*y*w:3*(y+1)*w], full[3*((y0+y)*p.ow+x0):])
	}
	return out
}

func TestSamplesDemosaicPSNR(t *testing.T) {
	var tot = map[string]float64{}
	n := 0
	for _, f := range sampleFiles(t) {
		im := loadSample(t, f)
		if im.Channels != 1 || im.CFAW != 2 {
			continue
		}
		w, h := 1200, 800
		gt := halfTruth(t, im, w, h)
		line := filepath.Base(f)
		for _, algo := range []string{"bilinear", "mhc", "rcd"} {
			v := psnr(gt, demosaicRGB(gt, w, h, algo), w, h, 8, 1)
			tot[algo] += v
			line += fmt.Sprintf("  %s %.2f", algo, v)
		}
		n++
		t.Log(line)
	}
	if n > 0 {
		t.Logf("mean: bilinear %.2f  mhc %.2f  rcd %.2f dB", tot["bilinear"]/float64(n), tot["mhc"]/float64(n), tot["rcd"]/float64(n))
	}
}

// TestSamplesVsLibRaw compares the colour of our develop (linear base, no
// boost, clip highlights, half size) with LibRaw's dcraw_emu (-w -o 1 -4
// -h -H 0: camera WB, sRGB, linear 16-bit, half size) on the same file.
// Both use Adobe's matrices, so the mean per-channel ratio should be ~1.
func TestSamplesVsLibRaw(t *testing.T) {
	outDir := os.Getenv("PIXCLIA_DEVELOP_OUT")
	tmp := t.TempDir()
	for _, f := range sampleFiles(t) {
		name := filepath.Base(f)
		im := loadSample(t, f)
		if im.Channels != 1 {
			continue
		}
		ref := dcrawEmuLinear(t, tmp, f)
		if ref == nil {
			continue
		}
		save := im.BaselineExposure
		im.BaselineExposure = 0
		our, err := Develop(im, Options{Base: "linear", Highlights: "clip", Demosaic: "half"})
		im.BaselineExposure = save
		if err != nil {
			t.Fatal(err)
		}
		r, g, b, de := compareLinear(our, ref, 0, 0)
		if math.IsNaN(de) {
			continue
		}
		t.Logf("%-55s ratio ours/libraw R %.3f G %.3f B %.3f   mean ΔE76 %.2f", name, r, g, b, de)
		if outDir != "" {
			saveJPEG(t, filepath.Join(outDir, strings.TrimSuffix(name, filepath.Ext(name))+"_libraw.jpg"), boxDown(ref, max(1, ref.W/1600)))
		}
	}
}

// TestSamplesDNGColour compares the DNG colour pipeline (calibrations
// interpolated for the as-shot white, ForwardMatrix, Bradford) with the
// single D65 matrix it replaced, both against dcraw_emu -w -o 1, on DNGs
// decoded by pixclia's own decoder (OpcodeList3 skipped: LibRaw does not
// warp). It only reports: LibRaw uses one matrix, so it measures the size
// of the change, it is not ground truth.
func TestSamplesDNGColour(t *testing.T) {
	tmp := t.TempDir()
	for _, f := range sampleFiles(t) {
		name := filepath.Base(f)
		if !strings.EqualFold(filepath.Ext(f), ".dng") {
			continue
		}
		im, err := raw.DecodeFile(f, raw.Options{})
		if err != nil {
			t.Fatal(err)
		}
		ref := dcrawEmuLinear(t, tmp, f)
		if ref == nil {
			continue
		}
		im.BaselineExposure, im.Opcodes3 = 0, nil
		opt := Options{Base: "linear", Highlights: "clip", Demosaic: "half"}
		after, err := Develop(im, opt)
		if err != nil {
			t.Fatal(err)
		}
		im.Calibrations = nil
		before, err := Develop(im, opt)
		if err != nil {
			t.Fatal(err)
		}
		// LibRaw keeps the whole active area, we crop to DefaultCrop:
		// find the alignment.
		bx, by, best := 0, 0, math.Inf(1)
		ex := (im.Crop.Min.X - im.ActiveArea.Min.X) / 2
		ey := (im.Crop.Min.Y - im.ActiveArea.Min.Y) / 2
		for dy := max(ey-1, 0); dy <= ey+1; dy++ {
			for dx := max(ex-1, 0); dx <= ex+1; dx++ {
				if _, _, _, de := compareLinear(before, ref, dx, dy); de < best {
					bx, by, best = dx, dy, de
				}
			}
		}
		_, _, _, deA := compareLinear(after, ref, bx, by)
		t.Logf("%-55s offset %d,%d  mean ΔE76 vs dcraw_emu: D65 matrix %.2f, DNG profile %.2f", name, bx, by, best, deA)
	}
}

// dcrawEmuLinear renders f with LibRaw's dcraw_emu (camera WB, sRGB,
// linear 16-bit, half size, clipped highlights); nil if it fails.
func dcrawEmuLinear(t *testing.T, tmp, f string) *raster.Image {
	name := filepath.Base(f)
	cp := filepath.Join(tmp, name)
	os.Symlink(f, cp)
	cmd := exec.Command(filepath.Join(librawDir(), "bin", "dcraw_emu"), "-w", "-o", "1", "-4", "-h", "-H", "0", "-T", "-Z", cp+".tiff", cp)
	cmd.Env = append(os.Environ(), "LD_LIBRARY_PATH="+filepath.Join(librawDir(), "lib"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Logf("%s: dcraw_emu: %v %s", name, err, out)
		return nil
	}
	ref, err := readTIFF16(cp + ".tiff")
	if err != nil {
		t.Logf("%s: %v", name, err)
		return nil
	}
	return ref
}

// compareLinear returns the channel mean ratios our/ref and the mean ΔE76
// over unclipped mid-tones (NaN if there are none), our (x, y) being
// compared with ref (x+dx, y+dy).
func compareLinear(our, ref *raster.Image, dx, dy int) (r, g, b, meanDE float64) {
	// Sizes may differ by a pixel or two (LibRaw's half uses the
	// visible area rounding); compare the common area, aligned at the
	// top-left, over unclipped mid-tones.
	w, h := min(our.W, ref.W-dx), min(our.H, ref.H-dy)
	var so, sr [3]float64
	var de float64
	cnt := 0
	for y := 8; y < h-8; y += 2 {
		for x := 8; x < w-8; x += 2 {
			o := our.Pix[3*(y*our.W+x):]
			r := ref.Pix[3*((y+dy)*ref.W+x+dx):]
			if max(r[0], r[1], r[2]) > 0.9 || r[1] < 0.01 {
				continue
			}
			for c := range 3 {
				so[c] += float64(o[c])
				sr[c] += float64(r[c])
			}
			de += deltaE(o, r)
			cnt++
		}
	}
	if cnt == 0 {
		return 0, 0, 0, math.NaN()
	}
	return so[0] / sr[0], so[1] / sr[1], so[2] / sr[2], de / float64(cnt)
}

func deltaE(a, b []float32) float64 {
	la, aa, ba := lab(a)
	lb, ab, bb := lab(b)
	return math.Sqrt((la-lb)*(la-lb) + (aa-ab)*(aa-ab) + (ba-bb)*(ba-bb))
}

func lab(c []float32) (float64, float64, float64) {
	xyz := sRGBToXYZ.apply([3]float64{float64(c[0]), float64(c[1]), float64(c[2])})
	f := func(t float64) float64 {
		if t > 0.008856 {
			return math.Cbrt(t)
		}
		return 7.787*t + 16.0/116
	}
	fx, fy, fz := f(xyz[0]/d65[0]), f(xyz[1]), f(xyz[2]/d65[2])
	return 116*fy - 16, 500 * (fx - fy), 200 * (fy - fz)
}

// readTIFF16 reads the uncompressed 16-bit RGB TIFF written by dcraw_emu.
func readTIFF16(path string) (*raster.Image, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var bo binary.ByteOrder = binary.LittleEndian
	if string(data[:2]) == "MM" {
		bo = binary.BigEndian
	}
	ifd := int(bo.Uint32(data[4:]))
	n := int(bo.Uint16(data[ifd:]))
	var w, h, off int
	for i := range n {
		e := data[ifd+2+12*i:]
		tag, typ := bo.Uint16(e), bo.Uint16(e[2:])
		val := int(bo.Uint32(e[8:]))
		if typ == 3 {
			val = int(bo.Uint16(e[8:]))
		}
		switch tag {
		case 256:
			w = val
		case 257:
			h = val
		case 273:
			off = val
		}
	}
	if w == 0 || h == 0 || off == 0 || off+w*h*6 > len(data) {
		return nil, fmt.Errorf("%s: unexpected TIFF layout", path)
	}
	img := raster.NewImage(w, h)
	for i := range w * h * 3 {
		img.Pix[i] = float32(bo.Uint16(data[off+2*i:])) / 65535
	}
	return img, nil
}

// TestSamplesBrightness compares the brightness of the default rendering
// with the camera's own JPEG embedded in the raw file (extracted to
// PIXCLIA_EMBEDDED/<name>.jpg, e.g. with exiftool -b -JpgFromRaw). It
// reports the difference of the median luminance in stops; this is how
// defaultBoost and the curve were tuned.
func TestSamplesBrightness(t *testing.T) {
	dir := os.Getenv("PIXCLIA_EMBEDDED")
	if dir == "" {
		t.Skip("PIXCLIA_EMBEDDED not set")
	}
	var sum float64
	n := 0
	for _, f := range sampleFiles(t) {
		name := strings.TrimSuffix(filepath.Base(f), filepath.Ext(f))
		fh, err := os.Open(filepath.Join(dir, name+".jpg"))
		if err != nil {
			continue
		}
		ref, err := jpeg.Decode(fh)
		fh.Close()
		if err != nil || ref.Bounds().Dx() < 600 {
			continue // thumbnails only: not representative
		}
		im := loadSample(t, f)
		our, err := Develop(im, Options{MaxDim: 800})
		if err != nil {
			t.Fatal(err)
		}
		var ys []float64
		for i := 0; i < our.W*our.H; i++ {
			p := our.Pix[3*i:]
			ys = append(ys, 0.2126*float64(p[0])+0.7152*float64(p[1])+0.0722*float64(p[2]))
		}
		var rs []float64
		b := ref.Bounds()
		lin := func(v uint32) float64 {
			x := float64(v) / 65535
			if x <= 0.04045 {
				return x / 12.92
			}
			return math.Pow((x+0.055)/1.055, 2.4)
		}
		for y := b.Min.Y; y < b.Max.Y; y += 4 {
			for x := b.Min.X; x < b.Max.X; x += 4 {
				r, g, bl, _ := ref.At(x, y).RGBA()
				rs = append(rs, 0.2126*lin(r)+0.7152*lin(g)+0.0722*lin(bl))
			}
		}
		mo, mr := median(ys), median(rs)
		d := math.Log2(mo / mr)
		sum += d
		n++
		t.Logf("%-55s median luminance ours %.3f camera %.3f  (%+.2f EV)", name, mo, mr, d)
	}
	if n > 0 {
		t.Logf("mean difference %+.2f EV over %d files", sum/float64(n), n)
	}
}

func median(v []float64) float64 {
	s := append([]float64(nil), v...)
	sort.Float64s(s)
	return s[len(s)/2]
}
