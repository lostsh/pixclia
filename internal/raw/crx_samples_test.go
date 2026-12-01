package raw

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// Tests of the CRX decoder on real CR3 files. They run only when
// RAWROOM_SAMPLES names a directory of samples; TestSamplesVsLibRaw also
// needs LibRaw (RAWROOM_LIBRAW, default /usr/local), used as a black box
// through the develop package's librawdump helper:
//
//	RAWROOM_LIBRAW=/opt/libraw RAWROOM_SAMPLES=/path/to/samples \
//	go test ./internal/raw -run TestSamplesVsLibRaw -v

func cr3SampleFiles(t testing.TB) []string {
	dir := os.Getenv("RAWROOM_SAMPLES")
	if dir == "" {
		t.Skip("RAWROOM_SAMPLES not set")
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var files []string
	for _, e := range ents {
		if strings.EqualFold(filepath.Ext(e.Name()), ".cr3") {
			files = append(files, filepath.Join(dir, e.Name()))
		}
	}
	if len(files) == 0 {
		t.Skip("no CR3 samples")
	}
	return files
}

// crxSample returns the CMP1 header and the sample bytes of the main
// image of a CR3 file.
func crxSample(t testing.TB, path string) (crxHeader, []byte) {
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	st, _ := f.Stat()
	c, err := parseCR3(f, st.Size())
	if err != nil || c.mainTrack < 0 {
		t.Fatalf("%s: %v (main track %d)", path, err, c.mainTrack)
	}
	tr := &c.tracks[c.mainTrack]
	off, n, _ := tr.sample(0)
	data := make([]byte, n)
	if _, err := f.ReadAt(data, off); err != nil {
		t.Fatal(err)
	}
	return tr.hdr, data
}

var libRawDumper = sync.OnceValues(func() (string, error) {
	lr := os.Getenv("RAWROOM_LIBRAW")
	if lr == "" {
		lr = "/usr/local"
	}
	dir, err := os.MkdirTemp("", "librawdump")
	if err != nil {
		return "", err
	}
	bin := filepath.Join(dir, "librawdump")
	out, err := exec.Command("cc", "-O2", "-o", bin, "../develop/testdata/librawdump/librawdump.c",
		"-I"+filepath.Join(lr, "include"), "-L"+filepath.Join(lr, "lib"), "-Wl,-rpath,"+filepath.Join(lr, "lib"),
		"-lraw", "-lm").CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("building librawdump: %v\n%s", err, out)
	}
	return bin, nil
})

// libRawMosaic returns LibRaw's raw_image of a file (cached in
// RAWROOM_DUMP_CACHE, default a directory under the system temp dir).
func libRawMosaic(t *testing.T, path string) (w, h int, data []uint16) {
	cache := os.Getenv("RAWROOM_DUMP_CACHE")
	if cache == "" {
		cache = filepath.Join(os.TempDir(), "rawroom-rawdump")
	}
	os.MkdirAll(cache, 0o755)
	dump := filepath.Join(cache, filepath.Base(path)+".rawdump")
	if _, err := os.Stat(dump); err != nil {
		bin, err := libRawDumper()
		if err != nil {
			t.Skipf("LibRaw is needed as the reference decoder: %v", err)
		}
		if out, err := exec.Command(bin, path, dump+".tmp").CombinedOutput(); err != nil {
			t.Fatalf("librawdump %s: %v\n%s", path, err, out)
		}
		if err := os.Rename(dump+".tmp", dump); err != nil {
			t.Fatal(err)
		}
	}
	b, err := os.ReadFile(dump)
	if err != nil {
		t.Fatal(err)
	}
	end := bytes.Index(b, []byte("\nEND\n"))
	if end < 0 {
		t.Fatalf("%s: bad dump", dump)
	}
	ch := 0
	for _, line := range strings.Split(string(b[:end]), "\n") {
		if f := strings.Fields(line); len(f) == 4 && f[0] == "size" {
			w, _ = strconv.Atoi(f[1])
			h, _ = strconv.Atoi(f[2])
			ch, _ = strconv.Atoi(f[3])
		}
	}
	px := b[end+5:]
	if ch != 1 || len(px) < 2*w*h {
		t.Fatalf("%s: dump of %dx%dx%d with %d bytes", dump, w, h, ch, len(px))
	}
	data = make([]uint16, w*h)
	for i := range data {
		data[i] = uint16(px[2*i]) | uint16(px[2*i+1])<<8
	}
	return w, h, data
}

// TestSamplesVsLibRaw checks that the mosaic of every CR3 sample is
// bit-identical to LibRaw's raw_image.
func TestCR3SamplesVsLibRaw(t *testing.T) {
	for _, path := range cr3SampleFiles(t) {
		t.Run(filepath.Base(path), func(t *testing.T) {
			img, err := DecodeFile(path, Options{})
			if err != nil {
				t.Fatal(err)
			}
			w, h, ref := libRawMosaic(t, path)
			if img.W != w || img.H != h {
				t.Fatalf("size %dx%d, LibRaw %dx%d", img.W, img.H, w, h)
			}
			diff, first := 0, -1
			for i := range ref {
				if img.Data[i] != ref[i] {
					if first < 0 {
						first = i
					}
					diff++
				}
			}
			if diff > 0 {
				t.Fatalf("%d samples differ from LibRaw, first at (%d, %d): %d, want %d",
					diff, first%w, first/w, img.Data[first], ref[first])
			}
			t.Logf("%dx%d %s: identical to LibRaw", w, h, img.Meta.Compression)
		})
	}
}

// TestCRXSamplesSerial checks that decoding on one thread gives the same
// mosaic as the parallel decoder.
func TestCRXSamplesSerial(t *testing.T) {
	for _, path := range cr3SampleFiles(t) {
		t.Run(filepath.Base(path), func(t *testing.T) {
			hdr, data := crxSample(t, path)
			par := make([]uint16, hdr.fWidth*hdr.fHeight)
			if err := crxDecode(hdr, data, par); err != nil {
				t.Fatal(err)
			}
			prev := runtime.GOMAXPROCS(1)
			ser := make([]uint16, len(par))
			err := crxDecode(hdr, data, ser)
			runtime.GOMAXPROCS(prev)
			if err != nil {
				t.Fatal(err)
			}
			if hashU16(par) != hashU16(ser) {
				t.Fatal("GOMAXPROCS=1 output differs")
			}
		})
	}
}

// BenchmarkCRXDecode measures crxDecode alone on each sample; the bytes
// per second are of the output mosaic.
func BenchmarkCRXDecode(b *testing.B) {
	for _, path := range cr3SampleFiles(b) {
		b.Run(filepath.Base(path), func(b *testing.B) {
			hdr, data := crxSample(b, path)
			out := make([]uint16, hdr.fWidth*hdr.fHeight)
			b.SetBytes(int64(2 * len(out)))
			b.ReportAllocs()
			for b.Loop() {
				if err := crxDecode(hdr, data, out); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
