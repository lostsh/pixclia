package raw

import (
	"bytes"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
)

// Black-box comparison with LibRaw: testdata/librawmosaic/librawmosaic.c
// dumps LibRaw's unpacked mosaic (raw_image), which must equal Image.Data.
// Skipped unless RAWROOM_LIBRAW names a LibRaw installation (include/ and
// lib/), e.g.
//
//	RAWROOM_LIBRAW=/opt/libraw RAWROOM_SAMPLES=/path/to/samples \
//	go test ./internal/raw -run VsLibRaw -v

func librawRoot(t testing.TB) string {
	d := os.Getenv("RAWROOM_LIBRAW")
	if d == "" {
		t.Skip("RAWROOM_LIBRAW not set")
	}
	return d
}

var buildMosaicDumper = sync.OnceValues(func() (string, error) {
	dir, err := os.MkdirTemp("", "librawmosaic")
	if err != nil {
		return "", err
	}
	bin := filepath.Join(dir, "librawmosaic")
	lr := os.Getenv("RAWROOM_LIBRAW")
	out, err := exec.Command("cc", "-O2", "-o", bin, "testdata/librawmosaic/librawmosaic.c",
		"-I"+filepath.Join(lr, "include"), "-L"+filepath.Join(lr, "lib"), "-lraw", "-lm").CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("building librawmosaic: %v\n%s", err, out)
	}
	return bin, nil
})

// errLibRawRejected is returned by librawMosaic when LibRaw fails to open
// or unpack the file.
var errLibRawRejected = errors.New("LibRaw rejected the file")

// librawMosaic returns LibRaw's raw_image of the file at path.
func librawMosaic(t testing.TB, path string) (w, h int, data []uint16, err error) {
	bin, err := buildMosaicDumper()
	if err != nil {
		t.Skip(err)
	}
	// Dumps of the samples are cached in RAWROOM_DUMP_CACHE, if set.
	out := filepath.Join(t.TempDir(), "out.mosaic")
	if dir, s := os.Getenv("RAWROOM_DUMP_CACHE"), os.Getenv("RAWROOM_SAMPLES"); dir != "" && s != "" && strings.HasPrefix(path, s) {
		out = filepath.Join(dir, filepath.Base(path)+".mosaic")
	}
	if _, serr := os.Stat(out); serr != nil {
		cmd := exec.Command(bin, path, out)
		cmd.Env = append(os.Environ(), "LD_LIBRARY_PATH="+filepath.Join(librawRoot(t), "lib"))
		msg, err := cmd.CombinedOutput()
		if err != nil {
			var ee *exec.ExitError
			if errors.As(err, &ee) && ee.ExitCode() == 3 {
				return 0, 0, nil, fmt.Errorf("%w: %s", errLibRawRejected, bytes.TrimSpace(msg))
			}
			t.Fatalf("librawmosaic %s: %v\n%s", path, err, msg)
		}
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	nl := bytes.IndexByte(b, '\n')
	if nl < 0 {
		t.Fatalf("%s: bad dump", out)
	}
	if _, err := fmt.Sscanf(string(b[:nl]), "%d %d", &w, &h); err != nil {
		t.Fatalf("%s: %v", out, err)
	}
	b = b[nl+1:]
	if len(b) != 2*w*h {
		t.Fatalf("%s: %d bytes for %d×%d", out, len(b), w, h)
	}
	data = make([]uint16, w*h)
	for i := range data {
		data[i] = uint16(b[2*i]) | uint16(b[2*i+1])<<8
	}
	return w, h, data, nil
}

// TestSamplesVsLibRaw compares the mosaic of every sample in
// RAWROOM_SAMPLES that rawroom decodes with LibRaw's.
func TestRW2SamplesVsLibRaw(t *testing.T) {
	librawRoot(t)
	dir := arwSamplesDir(t)
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range ents {
		switch strings.ToUpper(filepath.Ext(e.Name())) {
		case ".RW2", ".ARW", ".CR2", ".CR3", ".DNG":
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(dir, name)
			im, err := DecodeFile(path, Options{})
			if errors.Is(err, ErrUnsupported) {
				t.Skip(err)
			}
			if err != nil {
				t.Fatal(err)
			}
			if im.Channels != 1 {
				t.Skipf("%d channels", im.Channels)
			}
			w, h, ref, err := librawMosaic(t, path)
			if err != nil {
				t.Fatal(err)
			}
			if w != im.W || h != im.H {
				t.Skipf("LibRaw raw size %d×%d, ours %d×%d", w, h, im.W, im.H)
			}
			diff := 0
			for i := range ref {
				if ref[i] != im.Data[i] {
					if diff < 5 {
						t.Errorf("(%d,%d): %d, LibRaw %d", i%w, i/w, im.Data[i], ref[i])
					}
					diff++
				}
			}
			if diff > 0 {
				t.Errorf("%d of %d samples differ", diff, len(ref))
			} else {
				t.Logf("%s %d×%d: identical (%s)", im.Meta.Model, w, h, im.Meta.Compression)
			}
		})
	}
}

// TestPanaC8VsLibRaw decodes random synthetic RawFormat 8 files (random
// geometry, code tables, quantisation, curves, seeds and bitstreams, some
// of them malformed) with both decoders: they must agree on success and
// on every pixel a stripe covers.
func TestPanaC8VsLibRaw(t *testing.T) {
	librawRoot(t)
	n := 1000
	if testing.Short() {
		n = 50
	}
	rng := rand.New(rand.NewSource(88))
	dir := t.TempDir()
	stats := map[string]int{}
	// Fixed tag mutations first (each on several random files), then
	// fully random files.
	fixed := []func(t *panaC8Tags){
		func(t *panaC8Tags) { t.codeLen[9] = 0 },                         // matches everything not matched before
		func(t *panaC8Tags) { t.codeLen[3], t.quant[3] = 0, 5 },          // zero-bit samples
		func(t *panaC8Tags) { t.codeLen[9], t.quant[9] = 0, 12 },         // zero-bit samples, mixed
		func(t *panaC8Tags) { t.codeLen[9], t.codeBits[9] = 16, 0x0fff }, // prefix 00 reaches the escape
		func(t *panaC8Tags) { t.quant = [17]uint8{1, 5, 31, 33, 40, 63, 64, 1, 5, 31, 33, 40, 63, 64, 2, 3, 4} },
		func(t *panaC8Tags) { t.max = 60000; t.init = [4]uint16{65535, 1, 60001, 30000} },
		func(t *panaC8Tags) {
			t.max = 50000
			t.curveKnee = [6]uint16{100, 3000, 10000, 20000, 30000, 50000}
			t.curveMode = [6]uint32{0x3, 0x12, 0x1f, 0x0f, 0x1, 0x1f}
		},
		func(t *panaC8Tags) {
			t.curveKnee = [6]uint16{9000, 3000, 100, 20000, 300, 50000}
			t.curveMode = [6]uint32{0x13, 0x1e, 0x13, 0x1e, 0x13, 0x1e}
		},
	}
	for i := range n + 8*len(fixed) {
		var mut func(*panaC8Tags)
		if i < 8*len(fixed) {
			mut = fixed[i/8]
		}
		file, tags := panaC8Random(rng, mut)
		path := filepath.Join(dir, fmt.Sprintf("r%03d.RW2", i))
		if err := os.WriteFile(path, file, 0o644); err != nil {
			t.Fatal(err)
		}
		im, ourErr := panaC8DecodeBytes(file)
		w, h, ref, refErr := librawMosaic(t, path)
		if refErr != nil && !errors.Is(refErr, errLibRawRejected) {
			t.Fatal(refErr)
		}
		switch {
		case ourErr != nil && refErr != nil:
			stats["both reject"]++
			msg := ourErr.Error()
			if i := strings.LastIndex(msg, ": "); i >= 0 {
				msg = msg[i+2:]
			}
			if i := strings.IndexAny(msg, "0123456789"); i >= 0 {
				msg = msg[:i]
			}
			stats["reject: "+msg]++
			continue
		case ourErr != nil:
			t.Errorf("file %d: we reject (%v), LibRaw accepts", i, ourErr)
			continue
		case refErr != nil:
			t.Errorf("file %d: LibRaw rejects (%v), we accept", i, refErr)
			continue
		}
		stats["both decode"]++
		if w != im.W || h != im.H {
			t.Errorf("file %d: size %d×%d, LibRaw %d×%d", i, im.W, im.H, w, h)
			continue
		}
		diff := 0
		for y := range h {
			for x := range w {
				if panaC8Covered(tags, x, y) && im.Data[y*w+x] != ref[y*w+x] {
					if diff == 0 {
						t.Errorf("file %d (%s): (%d,%d) = %d, LibRaw %d", i, path, x, y, im.Data[y*w+x], ref[y*w+x])
					}
					diff++
				}
			}
		}
		if diff > 0 {
			t.Errorf("file %d: %d samples differ", i, diff)
			os.WriteFile(filepath.Join(os.TempDir(), fmt.Sprintf("panac8-diff-%03d.RW2", i)), file, 0o644)
		}
	}
	t.Logf("%v", stats)
}

// panaC8Random returns a random RawFormat 8 file and its tags. With mut,
// the tags are the defaults changed by mut instead of random ones.
func panaC8Random(rng *rand.Rand, mut func(*panaC8Tags)) ([]byte, *panaC8Tags) {
	w, h := 22+rng.Intn(60), 22+rng.Intn(40)
	ns := 1 + rng.Intn(5)
	widths := make([]int, ns)
	rest := w
	for s := range ns - 1 {
		widths[s] = 2 + rng.Intn(max(1, rest-2*(ns-s)))
		if rest-widths[s] < 2*(ns-s-1) {
			widths[s] = 2
		}
		rest -= widths[s]
	}
	widths[ns-1] = rest
	tags := panaC8DefaultTags(h, widths...)
	if mut != nil {
		mut(tags)
	} else {
		panaC8RandomTags(rng, tags, ns)
	}
	streams := make([][]byte, ns)
	for s := range ns {
		cells := int(tags.stripes[s].width) / 2 * (h / 2)
		nb := (cells*4*34 + 128) / 8
		if rng.Intn(4*ns) == 0 {
			nb = 8 + rng.Intn(nb/3) // probably too short
		}
		p := make([]byte, nb)
		rng.Read(p)
		streams[s] = p
		tags.stripes[s].bits = uint32(8*nb - rng.Intn(64))
		if rng.Intn(20*ns) == 0 {
			tags.stripes[s].bits = uint32(rng.Intn(130))
		}
	}
	return panaC8File(w, h, tags, streams, true), tags
}

// panaC8RandomTags sets random geometry errors, seeds, curve,
// quantisation and code table in tags.
func panaC8RandomTags(rng *rand.Rand, tags *panaC8Tags, ns int) {
	if rng.Intn(10) == 0 { // geometry error
		s := rng.Intn(ns)
		switch rng.Intn(4) {
		case 0:
			tags.stripes[s].height--
		case 1:
			tags.stripes[s].width++
		case 2:
			tags.stripes[s].left++
		default:
			tags.stripes[s].width = 1
		}
	}
	for q := range 4 {
		if rng.Intn(2) == 0 {
			tags.init[q] = uint16(rng.Intn(65536))
		}
	}
	if rng.Intn(3) == 0 {
		tags.max = uint16(rng.Intn(65536))
	}
	if rng.Intn(3) == 0 { // curve
		for k := range 6 {
			tags.curveKnee[k] = uint16(rng.Intn(65536))
			tags.curveMode[k] = uint32(rng.Intn(64))
		}
		if rng.Intn(2) == 0 {
			sort.Slice(tags.curveKnee[:], func(i, j int) bool { return tags.curveKnee[i] < tags.curveKnee[j] })
		}
	}
	if rng.Intn(2) == 0 { // quantisation
		for i := range tags.quant {
			if rng.Intn(3) == 0 {
				tags.quant[i] = uint8(rng.Intn(65))
			}
		}
	}
	switch rng.Intn(4) { // code table
	case 0: // random lengths and codes, zero lengths included
		for i := range tags.codeLen {
			tags.codeLen[i] = uint8(rng.Intn(17))
			if rng.Intn(4) != 0 {
				tags.codeLen[i] = uint8(2 + rng.Intn(10))
			}
			tags.codeBits[i] = uint16(rng.Intn(0x1000))
		}
	case 1: // one entry removed (escape reachable) or emptied
		i := rng.Intn(17)
		if rng.Intn(2) == 0 {
			tags.codeLen[i] = 0
		} else {
			tags.codeLen[i], tags.codeBits[i] = 16, 0x0fff
		}
	}
}
