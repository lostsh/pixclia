package raw

import (
	"bytes"
	"fmt"
	"math/rand"
	"runtime"
	"sync"
	"testing"
)

// decodeOutcome summarises a decode for comparisons: the data hash, or the
// error text.
func decodeOutcome(im *Image, err error) string {
	if err != nil {
		return "error: " + err.Error()
	}
	return fmt.Sprintf("%d×%d×%d %016x", im.W, im.H, im.Channels, hashData(im))
}

// withProcs runs f with GOMAXPROCS set to n.
func withProcs(n int, f func()) {
	old := runtime.GOMAXPROCS(n)
	defer runtime.GOMAXPROCS(old)
	f()
}

func procCounts() []int {
	ps := []int{1, 2, runtime.NumCPU()}
	if runtime.NumCPU() > 3 {
		ps = append(ps, 3) // an odd count that does not divide the tiles
	}
	return ps
}

// TestDecodeDeterminism decodes each CR3 and RawFormat 8 sample
// repeatedly, with GOMAXPROCS 1, 2, 3 and NumCPU, and from several
// goroutines at once, and requires identical output every time. (A past
// bug only showed with a single CPU.) It also checks the memory a clean
// decode uses.
func TestDecodeDeterminism(t *testing.T) {
	for _, s := range decodeSamples(t, true) {
		t.Run(s.name, func(t *testing.T) {
			data := mustRead(t, s.path)
			dec := func() (*Image, error) { return Decode(bytes.NewReader(data), int64(len(data)), Options{}) }

			var peak uint64
			var first decodeRun
			peak = peakHeap(func() { first = watch(t, "reference", dec) })
			if first.err != nil {
				t.Fatalf("decode: %v", first.err)
			}
			want := decodeOutcome(first.img, nil)
			out := int64(len(first.img.Data)) * 2
			t.Logf("%s %v alloc %.0f MB (%.2f× output) peak heap %.0f MB (%.2f× output)", want, first.elapsed.Round(1e6),
				float64(first.alloc)/1e6, float64(first.alloc)/float64(out), float64(peak)/1e6, float64(peak)/float64(out))
			if b := allocBound(out, int64(len(data))); first.alloc > b {
				t.Errorf("decode allocated %d bytes, bound %d", first.alloc, b)
			}
			first.img = nil

			repeats := 2
			if longTests() {
				repeats = 5
			}
			for _, p := range procCounts() {
				withProcs(p, func() {
					for i := 0; i < repeats; i++ {
						r := watch(t, fmt.Sprintf("GOMAXPROCS=%d #%d", p, i), dec)
						if got := decodeOutcome(r.img, r.err); got != want {
							t.Errorf("GOMAXPROCS=%d run %d: %s, want %s", p, i, got, want)
						}
					}
				})
			}

			// Concurrent decodes of the same bytes (shared, read-only input).
			n := min(runtime.NumCPU(), 6)
			if longTests() {
				n = 2 * runtime.NumCPU()
			}
			r := watch(t, "concurrent", func() (*Image, error) {
				res := make([]string, n)
				var wg sync.WaitGroup
				for g := 0; g < n; g++ {
					wg.Add(1)
					go func() {
						defer wg.Done()
						res[g] = decodeOutcome(dec())
					}()
				}
				wg.Wait()
				for g, got := range res {
					if got != want {
						return nil, fmt.Errorf("goroutine %d of %d: %s, want %s", g, n, got, want)
					}
				}
				return nil, nil
			})
			if r.err != nil {
				t.Error(r.err)
			}
		})
	}
}

// TestCRXDeterminismSynthetic needs no samples: the CRX decoder on
// synthetic samples (valid headers over random coded data, which may
// decode or fail) must give the same result under every GOMAXPROCS and
// when run concurrently.
func TestCRXDeterminismSynthetic(t *testing.T) {
	type input struct {
		name string
		cmp1 []byte
		data []byte
	}
	rng := rand.New(rand.NewSource(7))
	var ins []input
	for _, c := range []struct{ w, h, tw, th, lv, cfa int }{
		{64, 64, 64, 64, 0, 0}, {128, 64, 64, 64, 0, 1}, {64, 64, 64, 64, 3, 0}, {128, 96, 64, 96, 3, 2}, {66, 34, 66, 34, 0, 3},
	} {
		for k := 0; k < 3; k++ {
			ins = append(ins, input{
				fmt.Sprintf("%dx%d tile %dx%d levels %d #%d", c.w, c.h, c.tw, c.th, c.lv, k),
				cmp1Payload(c.w, c.h, c.tw, c.th, 14, 4, c.cfa, c.lv),
				crxSeedSample(rng, 4096<<k),
			})
		}
	}
	run := func(in input) string {
		hdr, err := parseCrxHeader(in.cmp1)
		if err != nil {
			return "header: " + err.Error()
		}
		out := make([]uint16, hdr.fWidth*hdr.fHeight)
		r := watch(t, in.name, func() (*Image, error) {
			if err := crxDecode(hdr, in.data, out); err != nil {
				return nil, err
			}
			return &Image{W: hdr.fWidth, H: hdr.fHeight, Channels: 1, Data: out}, nil
		})
		if r.panicked != nil {
			t.Errorf("%s: %v", in.name, r.err)
		}
		return decodeOutcome(r.img, r.err)
	}
	want := make([]string, len(ins))
	for i, in := range ins {
		want[i] = run(in)
	}
	for _, p := range procCounts() {
		withProcs(p, func() {
			for i, in := range ins {
				if got := run(in); got != want[i] {
					t.Errorf("%s GOMAXPROCS=%d: %s, want %s", in.name, p, got, want[i])
				}
			}
		})
	}
	var wg sync.WaitGroup
	for i, in := range ins {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if got := run(in); got != want[i] {
				t.Errorf("%s concurrent: %s, want %s", in.name, got, want[i])
			}
		}()
	}
	wg.Wait()
}
