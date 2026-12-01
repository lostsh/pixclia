package raw

// Sample-based checks of the CRX (CR3) and Panasonic RawFormat 8 decoders.
// They use only the decoders' entry points and the public API, so they run
// unchanged against any implementation of crx.go and panasonic_c8.go.
//
// Environment:
//
//	RAWROOM_SAMPLES        directory of the CC0 samples (scripts/fetch-samples.sh)
//	RAWROOM_SAMPLES_EXTRA  a second directory (more bodies from raw.pixls.us)
//	RAWROOM_SAMPLE_FILTER  only files whose name contains this string
//	RAWROOM_LIBRAW         LibRaw install prefix (include/, lib/), default /usr/local
//	RAWROOM_DUMP_CACHE     cache for LibRaw dumps (default: under the temp dir)
//	RAWROOM_LONG=1         exhaustive variants of the slow tests (or -long)
//	RAWROOM_DECODE_TIMEOUT per-decode deadline (default 20s, ×10 under -race)
//
// Tests that need samples skip cleanly when no directory is set.

import (
	"bytes"
	"encoding/binary"
	"flag"
	"fmt"
	"hash/fnv"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/metrics"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

var longFlag = flag.Bool("long", false, "run the exhaustive variants of the decoder robustness tests")

// longTests reports whether the exhaustive mode is on.
func longTests() bool { return *longFlag || os.Getenv("RAWROOM_LONG") == "1" }

// decodeSample is one CR3 or RW2 file of the sample directories.
type decodeSample struct {
	path   string
	name   string
	kind   string // "CR3" or "RW2"
	format int    // RW2 RawFormat (0 for CR3)
	size   int64
}

// target reports whether the file goes through one of the rewritten
// decoders (CRX or RawFormat 8).
func (s decodeSample) target() bool { return s.kind == "CR3" || s.format == 8 }

var sampleCache sync.Map // dir list key -> []decodeSample

// decodeSamples lists the CR3 and RW2 files of RAWROOM_SAMPLES and
// RAWROOM_SAMPLES_EXTRA (sorted by name), skipping the test when neither
// is set. With onlyTargets, only CR3 and RawFormat 8 files are returned.
func decodeSamples(t testing.TB, onlyTargets bool) []decodeSample {
	t.Helper()
	list, why := listSamples(onlyTargets)
	if why != "" {
		t.Skip(why)
	}
	return list
}

// listSamples is decodeSamples without a test: why is the reason there
// are none.
func listSamples(onlyTargets bool) (_ []decodeSample, why string) {
	var dirs []string
	for _, env := range []string{"RAWROOM_SAMPLES", "RAWROOM_SAMPLES_EXTRA"} {
		if d := os.Getenv(env); d != "" {
			if st, err := os.Stat(d); err == nil && st.IsDir() {
				dirs = append(dirs, d)
			}
		}
	}
	if len(dirs) == 0 {
		return nil, "RAWROOM_SAMPLES / RAWROOM_SAMPLES_EXTRA not set"
	}
	key := strings.Join(dirs, "\x00")
	all, ok := sampleCache.Load(key)
	if !ok {
		var list []decodeSample
		for _, d := range dirs {
			ents, err := os.ReadDir(d)
			if err != nil {
				return nil, err.Error()
			}
			for _, e := range ents {
				ext := strings.ToLower(filepath.Ext(e.Name()))
				if ext != ".cr3" && ext != ".rw2" {
					continue
				}
				s := decodeSample{path: filepath.Join(d, e.Name()), name: e.Name(), kind: strings.ToUpper(ext[1:])}
				st, err := os.Stat(s.path)
				if err != nil || !st.Mode().IsRegular() {
					continue
				}
				s.size = st.Size()
				if s.kind == "RW2" {
					s.format = rw2RawFormat(s.path)
				}
				list = append(list, s)
			}
		}
		sort.Slice(list, func(i, j int) bool { return list[i].name < list[j].name })
		all, _ = sampleCache.LoadOrStore(key, list)
	}
	var out []decodeSample
	filter := os.Getenv("RAWROOM_SAMPLE_FILTER")
	for _, s := range all.([]decodeSample) {
		if (onlyTargets && !s.target()) || (filter != "" && !strings.Contains(s.name, filter)) {
			continue
		}
		out = append(out, s)
	}
	if len(out) == 0 {
		return nil, "no matching samples"
	}
	return out, ""
}

// rw2RawFormat reads tag 0x2D of IFD0 (0 if unreadable).
func rw2RawFormat(path string) int {
	fh, err := os.Open(path)
	if err != nil {
		return 0
	}
	defer fh.Close()
	st, _ := fh.Stat()
	tf, err := ParseTIFF(fh, st.Size(), 0)
	if err != nil {
		return 0
	}
	ifd, err := tf.IFD(tf.First)
	if err != nil {
		return 0
	}
	v, _ := ifd.Uint(tagPanaRawFormat)
	return int(v)
}

// hashData is FNV-1a 64 of Data as little-endian uint16s (as hashU16).
func hashData(im *Image) uint64 {
	if im == nil {
		return 0
	}
	return hashU16(im.Data)
}

// --- LibRaw reference -------------------------------------------------

func librawPrefix() string {
	if d := os.Getenv("RAWROOM_LIBRAW"); d != "" {
		return d
	}
	return "/usr/local"
}

// buildLibrawDump compiles the black-box LibRaw dumper shared with package
// develop (internal/develop/testdata/librawdump/librawdump.c).
var buildLibrawDump = sync.OnceValues(func() (string, error) {
	src, err := filepath.Abs(filepath.Join("..", "develop", "testdata", "librawdump", "librawdump.c"))
	if err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp("", "librawdump-raw")
	if err != nil {
		return "", err
	}
	bin := filepath.Join(dir, "librawdump")
	lr := librawPrefix()
	out, err := exec.Command("cc", "-O2", "-o", bin, src,
		"-I"+filepath.Join(lr, "include"), "-L"+filepath.Join(lr, "lib"), "-lraw", "-lm").CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("building librawdump: %v\n%s", err, out)
	}
	return bin, nil
})

// librawRef is LibRaw's raw_image for a file.
type librawRef struct {
	w, h, ch int
	data     []uint16
}

// librawDump returns LibRaw's unpacked raw data for path, using a cache
// keyed by name and size. It skips the test when LibRaw is unavailable.
func librawDump(t testing.TB, s decodeSample) (*librawRef, error) {
	t.Helper()
	cache := os.Getenv("RAWROOM_DUMP_CACHE")
	if cache == "" {
		cache = filepath.Join(os.TempDir(), "rawroom-rawdump")
	}
	if err := os.MkdirAll(cache, 0o755); err != nil {
		t.Fatal(err)
	}
	dump := filepath.Join(cache, fmt.Sprintf("%s.%d.rawdump", s.name, s.size))
	if _, err := os.Stat(dump); err != nil {
		bin, err := buildLibrawDump()
		if err != nil {
			t.Skipf("LibRaw (headers and library, see RAWROOM_LIBRAW) is needed as the reference: %v", err)
		}
		tmp := dump + ".tmp" + fmt.Sprint(os.Getpid())
		cmd := exec.Command(bin, s.path, tmp)
		cmd.Env = append(os.Environ(), "LD_LIBRARY_PATH="+filepath.Join(librawPrefix(), "lib"))
		if out, err := cmd.CombinedOutput(); err != nil {
			os.Remove(tmp)
			return nil, fmt.Errorf("librawdump: %v: %s", err, bytes.TrimSpace(out))
		}
		if err := os.Rename(tmp, dump); err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile(dump)
	if err != nil {
		return nil, err
	}
	end := bytes.Index(data, []byte("\nEND\n"))
	if end < 0 {
		return nil, fmt.Errorf("%s: no END", dump)
	}
	ref := &librawRef{}
	for _, line := range strings.Split(string(data[:end]), "\n") {
		if strings.HasPrefix(line, "size ") {
			fmt.Sscan(line[5:], &ref.w, &ref.h, &ref.ch)
		}
	}
	px := data[end+5:]
	n := ref.w * ref.h * ref.ch
	if n <= 0 || len(px) < 2*n {
		return nil, fmt.Errorf("%s: short data", dump)
	}
	ref.data = make([]uint16, n)
	for i := range ref.data {
		ref.data[i] = binary.LittleEndian.Uint16(px[2*i:])
	}
	return ref, nil
}

// TestDecodersVsLibRaw decodes every CR3 and RW2 sample and compares the
// whole mosaic with LibRaw's raw_image, value for value.
func TestDecodersVsLibRaw(t *testing.T) {
	for _, s := range decodeSamples(t, false) {
		t.Run(s.name, func(t *testing.T) {
			ref, err := librawDump(t, s)
			if err != nil {
				t.Skipf("LibRaw cannot decode this file: %v", err)
			}
			t0 := time.Now()
			im, err := DecodeFile(s.path, Options{})
			if err != nil {
				t.Fatalf("decode: %v (LibRaw decodes it as %d×%d)", err, ref.w, ref.h)
			}
			t.Logf("%s %s %d×%d decoded in %v", s.kind, im.Meta.Compression, im.W, im.H, time.Since(t0).Round(time.Millisecond))
			if im.W != ref.w || im.H != ref.h || im.Channels != ref.ch {
				t.Fatalf("size %d×%d×%d, LibRaw %d×%d×%d", im.W, im.H, im.Channels, ref.w, ref.h, ref.ch)
			}
			if len(im.Data) != len(ref.data) {
				t.Fatalf("%d values, want %d", len(im.Data), len(ref.data))
			}
			first, count := -1, 0
			for i, v := range im.Data {
				if v != ref.data[i] {
					if first < 0 {
						first = i
					}
					count++
				}
			}
			if count > 0 {
				x, y := first%im.W, first/im.W
				t.Errorf("%d of %d values differ from LibRaw; first at x=%d y=%d: got %d, want %d",
					count, len(im.Data), x, y, im.Data[first], ref.data[first])
			}
		})
	}
}

// --- running a decode under watch --------------------------------------

func decodeTimeout() time.Duration {
	d := 20 * time.Second
	if v := os.Getenv("RAWROOM_DECODE_TIMEOUT"); v != "" {
		if p, err := time.ParseDuration(v); err == nil {
			d = p
		}
	}
	if raceEnabled {
		d *= 10
	}
	return d
}

// decodeRun is the outcome of one watched decode.
type decodeRun struct {
	img      *Image
	err      error
	panicked any    // panic value when f panicked in the calling goroutine
	alloc    uint64 // bytes allocated during the call (all goroutines)
	elapsed  time.Duration
}

// hung is set once a decode missed its deadline: its goroutine keeps
// running and would skew every later measurement.
var hung atomic.Bool

// watch runs f in a goroutine with the decode deadline. A missed deadline
// fails the test with every goroutine's stack. Panics are captured.
func watch(t testing.TB, what string, f func() (*Image, error)) decodeRun {
	t.Helper()
	if hung.Load() {
		t.Skip("an earlier decode hung")
	}
	if os.Getenv("RAWROOM_TRACE") != "" {
		fmt.Fprintf(os.Stderr, "decode: %s\n", what)
	}
	var ms0, ms1 runtime.MemStats
	runtime.ReadMemStats(&ms0)
	done := make(chan decodeRun, 1)
	t0 := time.Now()
	go func() {
		var r decodeRun
		defer func() {
			if p := recover(); p != nil {
				r.panicked = p
				buf := make([]byte, 64<<10)
				r.err = fmt.Errorf("panic: %v\n%s", p, buf[:runtime.Stack(buf, false)])
			}
			done <- r
		}()
		r.img, r.err = f()
	}()
	timeout := decodeTimeout()
	select {
	case r := <-done:
		r.elapsed = time.Since(t0)
		runtime.ReadMemStats(&ms1)
		r.alloc = ms1.TotalAlloc - ms0.TotalAlloc
		return r
	case <-time.After(timeout):
		hung.Store(true)
		buf := make([]byte, 8<<20)
		t.Fatalf("%s: no result after %v (hang?)\n%s", what, timeout, buf[:runtime.Stack(buf, true)])
		return decodeRun{}
	}
}

// recoveredPanic reports an error made by raw.Decode from a recovered
// panic, which hides a decoder bug.
func recoveredPanic(err error) bool {
	return err != nil && strings.Contains(err.Error(), "internal decoder error")
}

// peakHeap runs f and returns the largest live heap seen while it ran,
// above the live heap before it, by polling runtime/metrics. It is an
// estimate (short peaks between polls are missed) that includes garbage
// not yet collected, as the process would.
func peakHeap(f func()) uint64 {
	runtime.GC()
	sample := []metrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}}
	metrics.Read(sample)
	base := sample[0].Value.Uint64()
	var peak atomic.Uint64
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		s := []metrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}}
		tick := time.NewTicker(200 * time.Microsecond)
		defer tick.Stop()
		for {
			metrics.Read(s)
			if v := s[0].Value.Uint64(); v > peak.Load() {
				peak.Store(v)
			}
			select {
			case <-stop:
				return
			case <-tick.C:
			}
		}
	}()
	f()
	close(stop)
	wg.Wait()
	metrics.Read(sample)
	if v := sample[0].Value.Uint64(); v > peak.Load() {
		peak.Store(v)
	}
	if p := peak.Load(); p > base {
		return p - base
	}
	return 0
}

// Memory bounds. A decode may allocate the output, a copy of the
// compressed data, and working buffers; allocMultiple times the output
// plus allocInputMultiple times the input plus allocSlack is far above
// what a streaming decoder needs, and catches a decoder that, say, keeps
// a full-size int32 or float copy per plane or per wavelet level.
const (
	allocMultiple      = 3
	allocInputMultiple = 2
	allocSlack         = 64 << 20
)

func allocBound(outBytes, inBytes int64) uint64 {
	return uint64(allocMultiple*outBytes + allocInputMultiple*inBytes + allocSlack)
}

// fnvBytes hashes a byte slice (seeds of random mutations).
func fnvBytes(s string) int64 {
	h := fnv.New64a()
	h.Write([]byte(s))
	return int64(h.Sum64() >> 1)
}
