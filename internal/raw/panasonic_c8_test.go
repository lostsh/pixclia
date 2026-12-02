package raw

import (
	"bytes"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// Tests of the RawFormat 8 decoder on synthetic files built by a small
// encoder that follows the format description (category codes with the
// G9M2 code table, no quantisation).

// panaC8G9M2Codes is the (length, code) table of the DC-G9M2 sample: a
// complete prefix code in which entry i codes category i.
var panaC8G9M2Codes = [panaC8Codes][2]uint16{
	{10, 1022}, {11, 2046}, {8, 254}, {9, 510}, {7, 126}, {4, 14}, {4, 12}, {3, 4}, {3, 2},
	{2, 0}, {3, 3}, {3, 5}, {4, 13}, {5, 30}, {6, 62}, {12, 4094}, {12, 4095},
}

// panaC8DefaultTags returns tags with the G9M2 code table, an identity
// curve and the given stripe widths (all of height h, left to right).
func panaC8DefaultTags(h int, widths ...int) *panaC8Tags {
	t := &panaC8Tags{max: 0xffff, stripeCount: len(widths)}
	for i, c := range panaC8G9M2Codes {
		t.codeLen[i], t.codeBits[i] = uint8(c[0]), c[1]
	}
	left := 0
	for s, w := range widths {
		t.stripes[s] = panaC8Stripe{left: uint16(left), width: uint16(w), height: uint16(h)}
		left += w
	}
	return t
}

// panaC8BitWriter appends bits in stream order: stream bit p is bit p%8
// (least significant first) of byte p/8.
type panaC8BitWriter struct {
	b []byte
	n int // bits written
}

func (bw *panaC8BitWriter) put(v uint32, n int) {
	for i := n - 1; i >= 0; i-- {
		if bw.n%8 == 0 {
			bw.b = append(bw.b, 0)
		}
		bw.b[bw.n/8] |= byte(v>>i&1) << (bw.n % 8)
		bw.n++
	}
}

// panaC8Encode codes the stripe st of pix (a w-wide raster) with the
// category code of t (entry i must code category i, quantisation 0) and
// returns the stream and its length in bits, including the 64 bits of
// padding the reader's window needs.
func panaC8Encode(pix []uint16, w int, st panaC8Stripe, t *panaC8Tags) ([]byte, uint32) {
	b, n, _ := panaC8EncodeLast(pix, w, st, t)
	return b, n
}

// panaC8EncodeLast is panaC8Encode, also returning the bit position of the
// last sample.
func panaC8EncodeLast(pix []uint16, w int, st panaC8Stripe, t *panaC8Tags) ([]byte, uint32, uint32) {
	var lastPos int
	var bw panaC8BitWriter
	first := [4]int{int(t.init[0]), int(t.init[1]), int(t.init[2]), int(t.init[3])}
	for y := 0; y < int(st.height)/2; y++ {
		pred := first
		for g := 0; g < int(st.width)/2; g++ {
			for k := range 4 {
				slot := k>>1 | (k&1)<<1
				x := int(st.left) + 2*g + slot&1
				v := int(pix[(2*y+slot>>1)*w+x])
				d := v - pred[slot]
				h, extra := 0, 0
				if d != 0 {
					a := max(d, -d)
					for a>>h != 0 {
						h++
					}
					extra = d
					if d < 0 {
						extra = d + 1<<h - 1
					}
				}
				lastPos = bw.n
				bw.put(uint32(t.codeBits[h]), int(t.codeLen[h]))
				bw.put(uint32(extra), h)
				pred[slot] = v
				if g == 0 {
					first[slot] = v
				}
			}
		}
	}
	bw.put(0, 64)
	return bw.b, uint32(bw.n), uint32(lastPos)
}

// panaC8Entries returns the IFD0 entries for the RawFormat 8 tags of t.
func panaC8Entries(t *panaC8Tags) []tiffEntry {
	slots := func(n int, put func(p []byte, i int) []byte) []byte {
		p := le.AppendUint16(nil, uint16(n))
		for i := range n {
			p = put(p, i)
		}
		return p
	}
	u7 := func(tag uint16, count int, p []byte) tiffEntry {
		return eBytes(tag, TUndefined, append(p, make([]byte, count-len(p))...))
	}
	st := t.stripes
	es := []tiffEntry{
		u7(tagPanaC8CurveMode, 26, slots(6, func(p []byte, i int) []byte { return le.AppendUint32(p, t.curveMode[i]) })),
		u7(tagPanaC8CurveKnee, 26, slots(6, func(p []byte, i int) []byte { return le.AppendUint16(le.AppendUint16(p, 0), t.curveKnee[i]) })),
		eShorts(tagPanaC8Max, t.max),
		eShorts(tagPanaC8Init, t.init[0]), eShorts(tagPanaC8Init+1, t.init[1]),
		eShorts(tagPanaC8Init+2, t.init[2]), eShorts(tagPanaC8Init+3, t.init[3]),
		u7(tagPanaC8Codes, 70, slots(17, func(p []byte, i int) []byte {
			return le.AppendUint16(le.AppendUint16(p, uint16(t.codeLen[i])), t.codeBits[i])
		})),
		u7(tagPanaC8Quant, 36, slots(17, func(p []byte, i int) []byte { return le.AppendUint16(p, uint16(t.quant[i])) })),
		eShorts(tagPanaC8Stripes, uint16(t.stripeCount)),
		eShorts(tagPanaC8Stripes+1, 1),
		u7(tagPanaC8StripeOff, 50, slots(5, func(p []byte, i int) []byte { return le.AppendUint32(p, st[i].off) })),
		u7(tagPanaC8StripeLft, 50, slots(5, func(p []byte, i int) []byte { return le.AppendUint32(p, uint32(st[i].left)) })),
		u7(tagPanaC8StripeBit, 50, slots(5, func(p []byte, i int) []byte { return le.AppendUint32(p, st[i].bits) })),
		u7(tagPanaC8StripeW, 26, slots(5, func(p []byte, i int) []byte { return le.AppendUint16(p, st[i].width) })),
		u7(tagPanaC8StripeH, 26, slots(5, func(p []byte, i int) []byte { return le.AppendUint16(p, st[i].height) })),
	}
	return es
}

// panaC8File builds an RW2 file of size w×h with the tags of t and the
// given stripe streams; the stripe offsets of t are set to the streams'
// positions (when setOff), and extra entries replace those of the same
// tag.
func panaC8File(w, h int, t *panaC8Tags, streams [][]byte, setOff bool, extra ...tiffEntry) []byte {
	b := newTIFFBuilder("IIU\x00")
	for s, p := range streams {
		off := b.blob(p)
		if setOff {
			t.stripes[s].off = off
		}
	}
	b.blob(make([]byte, 16)) // keep the IFD away from the last stream
	es := []tiffEntry{
		eBytes(0x01, TUndefined, []byte("0500")), // PanasonicRawVersion
		eShorts(tagPanaSensorWidth, uint16(w)), eShorts(tagPanaSensorHeight, uint16(h)),
		eShorts(tagPanaTopBorder, 0), eShorts(tagPanaLeftBorder, 0),
		eShorts(tagPanaBottomBorder, uint16(h)), eShorts(tagPanaRightBorder, uint16(w)),
		eShorts(tagPanaCFAPattern, 1), eShorts(tagPanaBitsPerSmp, 14),
		eShorts(tagPanaBlackRed, 512), eShorts(tagPanaBlackRed+1, 512), eShorts(tagPanaBlackRed+2, 512),
		eShorts(tagPanaLinearityR, 16383), eShorts(tagPanaLinearityR+1, 16383), eShorts(tagPanaLinearityR+2, 16383),
		eShorts(tagPanaWBRedLevel, 512), eShorts(tagPanaWBRedLevel+1, 256), eShorts(tagPanaWBRedLevel+2, 384),
		eShorts(tagPanaRawFormat, 8),
		eBytes(TagMake, TASCII, []byte("Panasonic\x00")),
		eBytes(TagModel, TASCII, []byte("DC-G9M2\x00")),
		eShorts(TagOrientation, 1),
	}
	es = append(es, panaC8Entries(t)...)
	es = append(es, eLongs(tagPanaRawDataOff, t.stripes[0].off))
	for _, x := range extra {
		for i := range es {
			if es[i].tag == x.tag {
				es = append(es[:i], es[i+1:]...)
				break
			}
		}
		es = append(es, x)
	}
	return b.finish(b.ifd(es, 0))
}

// panaC8Synthetic builds a file holding pix (w×h), coded in stripes of the
// given widths, with the tags of t (nil: defaults).
func panaC8Synthetic(pix []uint16, w, h int, t *panaC8Tags, widths ...int) []byte {
	if t == nil {
		t = panaC8DefaultTags(h, widths...)
	}
	var streams [][]byte
	for s := range t.stripeCount {
		p, n := panaC8Encode(pix, w, t.stripes[s], t)
		t.stripes[s].bits = n
		streams = append(streams, p)
	}
	return panaC8File(w, h, t, streams, true)
}

// panaC8Image returns a smooth image with noise and a few jumps, in
// [0, maxV].
func panaC8Image(rng *rand.Rand, w, h int, maxV int) []uint16 {
	pix := make([]uint16, w*h)
	for y := range h {
		for x := range w {
			v := (x*37+y*91)%4096 + rng.Intn(64)
			if rng.Intn(50) == 0 {
				v = rng.Intn(maxV + 1)
			}
			pix[y*w+x] = uint16(min(v, maxV))
		}
	}
	return pix
}

// panaC8Covered reports whether stripe geometry t writes pixel (x, y).
func panaC8Covered(t *panaC8Tags, x, y int) bool {
	for _, st := range t.stripes[:t.stripeCount] {
		if y < int(st.height)/2*2 && x >= int(st.left) && x < int(st.left)+int(st.width)/2*2 {
			return true
		}
	}
	return false
}

func panaC8DecodeBytes(file []byte) (*Image, error) {
	return Decode(bytes.NewReader(file), int64(len(file)), Options{})
}

func TestPanaC8RoundTrip(t *testing.T) {
	rng := rand.New(rand.NewSource(8))
	for _, c := range []struct {
		w, h   int
		widths []int
	}{
		{32, 24, []int{32}},
		{64, 30, []int{30, 34}},
		{100, 26, []int{20, 20, 20, 20, 20}},
		{61, 23, []int{31, 30}},    // odd stripe width, odd height
		{2, 2, []int{2}},           // smallest stripe
		{50, 40, []int{17, 3, 30}}, // odd widths: last column of a stripe not written
	} {
		t.Run(fmt.Sprintf("%dx%d_%v", c.w, c.h, c.widths), func(t *testing.T) {
			pix := panaC8Image(rng, c.w, c.h, 0xffff)
			tags := panaC8DefaultTags(c.h, c.widths...)
			tags.init = [4]uint16{1000, 0, 65535, 7}
			file := panaC8Synthetic(pix, c.w, c.h, tags)
			im, err := panaC8DecodeBytes(file)
			if err != nil {
				t.Fatal(err)
			}
			for y := range c.h {
				for x := range c.w {
					want := pix[y*c.w+x]
					if !panaC8Covered(tags, x, y) {
						want = 0
					}
					if got := im.Data[y*c.w+x]; got != want {
						t.Fatalf("(%d,%d) = %d, want %d", x, y, got, want)
					}
				}
			}
		})
	}
}

// TestPanaC8GOMAXPROCS checks that the result does not depend on the
// number of workers.
func TestPanaC8GOMAXPROCS(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	const w, h = 200, 64
	pix := panaC8Image(rng, w, h, 0xffff)
	file := panaC8Synthetic(pix, w, h, nil, 40, 40, 40, 40, 40)
	for _, procs := range []int{1, 2, 3, 8} {
		old := runtime.GOMAXPROCS(procs)
		im, err := panaC8DecodeBytes(file)
		runtime.GOMAXPROCS(old)
		if err != nil {
			t.Fatalf("GOMAXPROCS=%d: %v", procs, err)
		}
		if !slicesEqual(im.Data, pix) {
			t.Fatalf("GOMAXPROCS=%d: wrong output", procs)
		}
	}
}

func slicesEqual(a, b []uint16) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// TestPanaC8Overlap: overlapping stripes (malformed but accepted) are
// decoded in order, the later stripe winning.
func TestPanaC8Overlap(t *testing.T) {
	const w, h = 40, 8
	rng := rand.New(rand.NewSource(2))
	a, b := panaC8Image(rng, w, h, 4000), panaC8Image(rng, w, h, 4000)
	tags := panaC8DefaultTags(h, 20, 20)
	// Stripe 0 codes a over columns 0-19, stripe 1 codes b over 10-29: the
	// widths still add up to w but columns 30-39 are never written.
	tags.stripes[1].left = 10
	s0, n0 := panaC8Encode(a, w, tags.stripes[0], tags)
	s1, n1 := panaC8Encode(b, w, tags.stripes[1], tags)
	tags.stripes[0].bits, tags.stripes[1].bits = n0, n1
	im, err := panaC8DecodeBytes(panaC8File(w, h, tags, [][]byte{s0, s1}, true))
	if err != nil {
		t.Fatal(err)
	}
	for y := range h {
		for x := range w {
			want := uint16(0)
			switch {
			case x >= 10 && x < 30:
				want = b[y*w+x]
			case x < 10:
				want = a[y*w+x]
			}
			if got := im.Data[y*w+x]; got != want {
				t.Fatalf("(%d,%d) = %d, want %d", x, y, got, want)
			}
		}
	}
}

// TestPanaC8Sample decodes a hand-assembled stream and checks the
// difference rules, including quantisation and the escape entry.
func TestPanaC8Sample(t *testing.T) {
	// Codes: entry 0 "0" (category 0), entry 1 "10" (category 1),
	// entry 2 "110" (category 2), others unused (length 16, never seen),
	// prefix "111" with no match: escape (17 raw bits).
	tags := &panaC8Tags{max: 0xffff, stripeCount: 1}
	for i := range tags.codeLen {
		tags.codeLen[i], tags.codeBits[i] = 16, 0x0fff // matches 0x0fff only
	}
	tags.codeLen[0], tags.codeBits[0] = 1, 0
	tags.codeLen[1], tags.codeBits[1] = 2, 2
	tags.codeLen[2], tags.codeBits[2] = 3, 6
	tags.quant[2] = 2 + 32 // s = 34 mod 32 = 2: no extra bits for category 2
	tags.init = [4]uint16{100, 200, 300, 400}
	tags.stripes[0] = panaC8Stripe{width: 2, height: 4}

	// Stream order per cell: TL, BL, TR, BR.
	var s panaC8BitWriter
	s.put(0b0, 1)      // TL: category 0 -> 100
	s.put(0b10, 2)     // BL: category 1,
	s.put(1, 1)        //   sign 1: +1 -> 301
	s.put(0b10, 2)     // TR: category 1,
	s.put(0, 1)        //   sign 0: 0 - 2 + 1 -> 199
	s.put(0b110, 3)    // BR: category 2, s 2, no extra bits; the sign is the next (unconsumed) bit, 1: +0 + 2 -> 402
	s.put(0b10, 2)     // TL (predictor 100): category 1,
	s.put(1, 1)        //   +1 -> 101
	s.put(0x1c005, 17) // BL: prefix 111 matches no entry: escape, 17 raw bits, sign 1, X = 0xc005 -> 301 + 49157
	s.put(0b110, 3)    // TR: category 2, next bit 1: +2 -> 201
	s.put(0x1c001, 17) // BR: escape, X = 0xc001 -> 402 + 49153
	s.put(0, 64)
	tags.stripes[0].bits = uint32(s.n)
	im, err := panaC8DecodeBytes(panaC8File(2, 4, tags, [][]byte{s.b}, true))
	if err != nil {
		t.Fatal(err)
	}
	want := []uint16{100, 199, 301, 402, 101, 201, 301 + 49157, 402 + 49153}
	if !slicesEqual(im.Data, want) {
		t.Errorf("got %v, want %v", im.Data, want)
	}
}

func TestPanaC8Curve(t *testing.T) {
	tags := &panaC8Tags{max: 60000}
	tags.curveKnee = [6]uint16{0, 100, 1000, 2000, 3000, 50000}
	tags.curveMode = [6]uint32{0x20, 0x3, 0x12, 0x1f, 0x0f, 0x1f}
	g := panaC8Curve(tags)
	for _, c := range []struct{ x, y uint16 }{
		{0, 0}, {99, 99}, // mode 0: x - 0
		{100, 0}, {103, 0}, {104, 1}, {999, 112}, // mode 3: (x-100+4)>>3
		{1000, 0}, {1001, 4}, {1999, 3996}, // mode 0x12: (x-1000)<<2
		{2000, 0}, {2999, 0}, // mode 31, segment 3: 0
		{3000, 0}, {49999, 0}, // mode 15: 0
		{50000, 60000}, {65535, 60000}, // mode 31, segment 5: 65535, clamped to Max
	} {
		if g[c.x] != c.y {
			t.Errorf("G[%d] = %d, want %d", c.x, g[c.x], c.y)
		}
	}
	// Unsorted knees: the difference wraps and is clamped to Max.
	tags.curveKnee = [6]uint16{500, 10, 20, 30, 40, 50}
	tags.curveMode = [6]uint32{}
	if g := panaC8Curve(tags); g[5] != 60000 || g[10] != 0 || g[55] != 5 {
		t.Errorf("unsorted knees: %d %d %d", g[5], g[10], g[55])
	}
	ident := &panaC8Tags{max: 0xffff, curveMode: [6]uint32{0x10000, 0x10000}}
	if panaC8Curve(ident) != nil {
		t.Error("identity curve not detected")
	}
}

// TestPanaC8Invalid checks that every malformed geometry is rejected.
func TestPanaC8Invalid(t *testing.T) {
	const w, h = 40, 8
	rng := rand.New(rand.NewSource(3))
	pix := panaC8Image(rng, w, h, 4000)
	base := func() (*panaC8Tags, [][]byte) {
		tags := panaC8DefaultTags(h, 20, 20)
		var streams [][]byte
		for s := range 2 {
			p, n := panaC8Encode(pix, w, tags.stripes[s], tags)
			tags.stripes[s].bits = n
			streams = append(streams, p)
		}
		return tags, streams
	}
	if tags, streams := base(); true {
		if _, err := panaC8DecodeBytes(panaC8File(w, h, tags, streams, true)); err != nil {
			t.Fatalf("base file: %v", err)
		}
	}
	for name, mut := range map[string]func(t *panaC8Tags){
		"no stripes":   func(t *panaC8Tags) { t.stripeCount = 0 },
		"height":       func(t *panaC8Tags) { t.stripes[1].height = h - 2 },
		"too wide":     func(t *panaC8Tags) { t.stripes[1].left = 21 },
		"width sum":    func(t *panaC8Tags) { t.stripes[1].width = 18 },
		"extra stripe": func(t *panaC8Tags) { t.stripeCount = 3 },
		"narrow":       func(t *panaC8Tags) { t.stripes[0].width, t.stripes[1].width, t.stripes[1].left = 1, 39, 1 },
		"bits zero":    func(t *panaC8Tags) { t.stripes[0].bits = 0 },
		"bits 64":      func(t *panaC8Tags) { t.stripes[0].bits = 64 },
		"bits short":   func(t *panaC8Tags) { t.stripes[0].bits -= 64 },
		"bits huge":    func(t *panaC8Tags) { t.stripes[0].bits = 0xffffffff },
		"offset huge":  func(t *panaC8Tags) { t.stripes[1].off = 0xffffffff },
		"offset past":  func(t *panaC8Tags) { t.stripes[1].off += 1 << 20 },
		"height huge":  func(t *panaC8Tags) { t.stripes[0].height = 0xffff },
		"width huge":   func(t *panaC8Tags) { t.stripes[0].width = 0xffff },
	} {
		t.Run(name, func(t *testing.T) {
			tags, streams := base()
			file := panaC8File(w, h, tags, streams, true)
			mut(tags)
			file = panaC8File(w, h, tags, streams, false)
			if _, err := panaC8DecodeBytes(file); err == nil {
				t.Error("accepted")
			}
		})
	}
}

// TestPanaC8Tags checks the tag acceptance rules: wrong type or count is
// ignored, counts are clamped, payloads outside the file are errors.
func TestPanaC8Tags(t *testing.T) {
	const w, h = 8, 4
	pix := make([]uint16, w*h)
	tags := panaC8DefaultTags(h, w)
	p, n := panaC8Encode(pix, w, tags.stripes[0], tags)
	tags.stripes[0].bits = n
	parse := func(extra ...tiffEntry) (*panaC8Tags, error) {
		tg := *tags
		file := panaC8File(w, h, &tg, [][]byte{p}, true, extra...)
		tf, err := ParseTIFF(bytes.NewReader(file), int64(len(file)), 0)
		if err != nil {
			t.Fatal(err)
		}
		d, err := tf.IFD(tf.First)
		if err != nil {
			t.Fatal(err)
		}
		return panaC8ReadTags(d)
	}
	got, err := parse()
	if err != nil || got.stripeCount != 1 || got.codeLen != tags.codeLen || got.max != 0xffff || got.stripes[0].width != w {
		t.Fatalf("plain: %v %+v", err, got)
	}
	// Max as a LONG: ignored.
	if got, _ := parse(eLongs(tagPanaC8Max, 1000)); got.max != 0 {
		t.Errorf("LONG Max accepted: %d", got.max)
	}
	// Stripe count clamped to 5.
	if got, _ := parse(eShorts(tagPanaC8Stripes, 9)); got.stripeCount != 5 {
		t.Errorf("stripe count %d", got.stripeCount)
	}
	// Stripe count with count 2: ignored, hence no stripes.
	if _, err := parse(eShorts(tagPanaC8Stripes, 1, 1)); err == nil {
		t.Error("SHORT[2] stripe count accepted")
	}
	// Code table: element count above capacity is clamped, values clamped.
	ct := le.AppendUint16(nil, 999)
	for range 17 {
		ct = le.AppendUint16(le.AppendUint16(ct, 40), 0xffff)
	}
	if got, _ := parse(eBytes(tagPanaC8Codes, TUndefined, ct)); got.codeLen[16] != 16 || got.codeBits[0] != 0x0fff {
		t.Errorf("code table %v %v", got.codeLen, got.codeBits)
	}
	// Element count 2: the rest is 0.
	le.PutUint16(ct, 2)
	if got, _ := parse(eBytes(tagPanaC8Codes, TUndefined, ct)); got.codeLen[1] != 16 || got.codeLen[2] != 0 {
		t.Errorf("short code table %v", got.codeLen)
	}
	// Wrong count: ignored.
	if got, _ := parse(eBytes(tagPanaC8Codes, TUndefined, ct[:68])); got.codeLen != [17]uint8{} {
		t.Errorf("code table of 68 bytes accepted")
	}
	// Left column truncated to 16 bits; quant clamped to 64.
	lf := le.AppendUint16(nil, 1)
	lf = le.AppendUint32(lf, 0x10003)
	lf = append(lf, make([]byte, 50-len(lf))...)
	qt := le.AppendUint16(nil, 17)
	for range 17 {
		qt = le.AppendUint16(qt, 1000)
	}
	if got, _ := parse(eBytes(tagPanaC8StripeLft, TUndefined, lf), eBytes(tagPanaC8Quant, TUndefined, qt)); got.stripes[0].left != 3 || got.quant[5] != 64 {
		t.Errorf("left %d quant %d", got.stripes[0].left, got.quant[5])
	}
	// Payload outside the file.
	if _, err := parse(tiffEntry{tag: tagPanaC8StripeOff, typ: TUndefined, count: 50, at: 1 << 30}); err == nil {
		t.Error("payload outside the file accepted")
	}
	if _, err := parse(tiffEntry{tag: tagPanaC8Codes, typ: TUndefined, count: 70, at: 0xffffffff}); err == nil {
		t.Error("payload outside the file accepted")
	}
}

// TestPanaC8EndOfData checks the end-of-data rule: the 64-bit window of
// the last sample must fit in ceil(bits/64) words.
func TestPanaC8EndOfData(t *testing.T) {
	const w, h = 16, 4
	rng := rand.New(rand.NewSource(4))
	pix := panaC8Image(rng, w, h, 0xffff)
	tags := panaC8DefaultTags(h, w)
	p, n, lastPos := panaC8EncodeLast(pix, w, tags.stripes[0], tags)
	// The last sample's window, bits lastPos..lastPos+63, must lie in
	// ceil(bits/64) words.
	shortest := (lastPos+64+63)/64*64 - 63
	for _, c := range []struct {
		bits uint32
		ok   bool
	}{{n, true}, {shortest, true}, {shortest + 63, true}, {shortest - 1, false}, {65, false}} {
		tg := *tags
		tg.stripes[0].bits = c.bits
		_, err := panaC8DecodeBytes(panaC8File(w, h, &tg, [][]byte{p}, true))
		if (err == nil) != c.ok {
			t.Errorf("bits %d (last sample at %d): err %v, want ok=%v", c.bits, lastPos, err, c.ok)
		}
	}
}

// TestPanaC8Corrupt truncates, bit-flips and mutates tags of a valid file;
// the decoder must return (an image or an error) without panicking.
func TestPanaC8Corrupt(t *testing.T) {
	rng := rand.New(rand.NewSource(5))
	const w, h = 48, 24
	pix := panaC8Image(rng, w, h, 0xffff)
	file := panaC8Synthetic(pix, w, h, nil, 24, 24)
	if _, err := panaC8DecodeBytes(file); err != nil {
		t.Fatal(err)
	}
	for n := 0; n < len(file); n += 1 + n/16 {
		panaC8DecodeBytes(file[:n])
	}
	for range 2000 {
		f := bytes.Clone(file)
		for range 1 + rng.Intn(8) {
			i := rng.Intn(len(f))
			f[i] ^= 1 << rng.Intn(8)
		}
		panaC8DecodeBytes(f)
	}
	// Overwrite the value field or payload of each RawFormat 8 tag with
	// extreme values.
	tf, _ := ParseTIFF(bytes.NewReader(file), int64(len(file)), 0)
	d, _ := tf.IFD(tf.First)
	for tag := uint16(tagPanaC8CurveMode); tag <= tagPanaC8StripeH; tag++ {
		e := d.Entries[tag]
		for _, fill := range []byte{0x00, 0xff, 0x7f, 0x01} {
			f := bytes.Clone(file)
			for i := e.Offset; i < e.Offset+e.size() && i < int64(len(f)); i++ {
				f[i] = fill
			}
			panaC8DecodeBytes(f)
			// Same, keeping a sane element count.
			if e.Type == TUndefined {
				le.PutUint16(f[e.Offset:], 5)
				panaC8DecodeBytes(f)
			}
		}
	}
}

// panaC8Seeds returns small RawFormat 8 files for the fuzzers.
func panaC8Seeds() [][]byte {
	rng := rand.New(rand.NewSource(6))
	var out [][]byte
	pix := panaC8Image(rng, 24, 8, 0xffff)
	out = append(out, panaC8Synthetic(pix, 24, 8, nil, 24))
	out = append(out, panaC8Synthetic(pix, 24, 8, nil, 8, 7, 9))
	tags := panaC8DefaultTags(8, 12, 12)
	tags.quant = [17]uint8{0, 1, 2, 3, 5, 31, 33, 64}
	tags.curveKnee = [6]uint16{0, 100, 1000, 2000, 3000, 50000}
	tags.curveMode = [6]uint32{0x20, 0x3, 0x12, 0x1f, 0x0f, 0x1f}
	tags.max = 50000
	tags.codeLen[9] = 0
	var streams [][]byte
	for s := range 2 {
		p := make([]byte, 200)
		rng.Read(p)
		tags.stripes[s].bits = 1500
		streams = append(streams, p)
	}
	out = append(out, panaC8File(24, 8, tags, streams, true))
	return out
}

// FuzzPanaC8Synthetic runs small synthetic RawFormat 8 files through the RW2 container (tag
// reading, validation and decoding).
func FuzzPanaC8Synthetic(f *testing.F) {
	for _, s := range panaC8Seeds() {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		r := bytes.NewReader(data)
		im, err := Decode(r, int64(len(data)), Options{MetaOnly: true})
		if err != nil || im.W*im.H > 1<<18 {
			return
		}
		if im, err := Decode(r, int64(len(data)), Options{}); err == nil {
			checkImage(t, im, false)
		}
	})
}

// BenchmarkPanaC8 decodes the RawFormat 8 sample's mosaic (RAWROOM_SAMPLES).
func BenchmarkPanaC8(b *testing.B) {
	dir := os.Getenv("RAWROOM_SAMPLES")
	if dir == "" {
		b.Skip("RAWROOM_SAMPLES not set")
	}
	f, err := os.Open(filepath.Join(dir, "Panasonic_DC-G9M2__P1000019.RW2"))
	if err != nil {
		b.Skip(err)
	}
	defer f.Close()
	st, _ := f.Stat()
	tf, err := ParseTIFF(f, st.Size(), 0)
	if err != nil {
		b.Fatal(err)
	}
	d, err := tf.IFD(tf.First)
	if err != nil {
		b.Fatal(err)
	}
	tags, err := panaC8ReadTags(d)
	if err != nil {
		b.Fatal(err)
	}
	w, _ := d.Uint(tagPanaSensorWidth)
	h, _ := d.Uint(tagPanaSensorHeight)
	in := &rw2Info{w: int(w), h: int(h), r: f, size: st.Size(), c8: tags}
	var compressed int64
	for _, s := range tags.stripes[:tags.stripeCount] {
		compressed += int64(s.bits) / 8
	}
	data := make([]uint16, in.w*in.h)
	b.SetBytes(compressed)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if err := panaC8Decode(in, data); err != nil {
			b.Fatal(err)
		}
	}
}

// panaC8DecodeWith decodes file with the given chunk size and, when exact
// is set, with the reference reader for every table.
func panaC8DecodeWith(t *testing.T, file []byte, chunk int, exact bool) ([]uint16, error) {
	t.Helper()
	old := panaC8ChunkWords
	panaC8ChunkWords = chunk
	defer func() { panaC8ChunkWords = old }()
	r := bytes.NewReader(file)
	tf, err := ParseTIFF(r, int64(len(file)), 0)
	if err != nil {
		t.Fatal(err)
	}
	d, err := tf.IFD(tf.First)
	if err != nil {
		t.Fatal(err)
	}
	tags, err := panaC8ReadTags(d)
	if err != nil {
		return nil, err
	}
	w, _ := d.Uint(tagPanaSensorWidth)
	h, _ := d.Uint(tagPanaSensorHeight)
	in := &rw2Info{w: int(w), h: int(h), r: r, size: int64(len(file)), c8: tags}
	data := make([]uint16, in.w*in.h)
	if !exact {
		return data, panaC8Decode(in, data)
	}
	if err := panaC8Check(in, data); err != nil {
		return data, err
	}
	tb := panaC8BuildTables(tags)
	tb.exact = true
	for s := range tags.stripeCount {
		if err := panaC8DecodeStripe(r, in.size, &tags.stripes[s], tb, data, in.w); err != nil {
			return data, err
		}
	}
	return data, nil
}

// TestPanaC8Readers checks that the fast reader, the reference reader and
// every chunk size give the same result (output and failure), on random
// streams and tables.
func TestPanaC8Readers(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	for i := range 300 {
		file, tags := panaC8Random(rng, nil)
		if tags.stripeCount == 0 {
			continue
		}
		ref, refErr := panaC8DecodeWith(t, file, panaC8MaxChunk, false)
		if refErr != nil && !errors.Is(refErr, errPanaC8) {
			t.Fatalf("file %d: %v", i, refErr)
		}
		for _, c := range []struct {
			chunk int
			exact bool
		}{{1, false}, {2, false}, {3, false}, {7, false}, {1, true}, {5, true}, {panaC8MaxChunk, true}} {
			got, err := panaC8DecodeWith(t, file, c.chunk, c.exact)
			if (err == nil) != (refErr == nil) {
				t.Fatalf("file %d, chunk %d exact %v: err %v, reference %v", i, c.chunk, c.exact, err, refErr)
			}
			if err == nil && !slicesEqual(got, ref) {
				t.Fatalf("file %d, chunk %d exact %v: different output", i, c.chunk, c.exact)
			}
		}
	}
}

// TestPanaC8LargeStripe decodes stripes longer than a chunk.
func TestPanaC8LargeStripe(t *testing.T) {
	rng := rand.New(rand.NewSource(9))
	const w, h = 1200, 900
	pix := make([]uint16, w*h)
	for i := range pix {
		pix[i] = uint16(rng.Intn(1 << 14))
	}
	file := panaC8Synthetic(pix, w, h, nil, 600, 600)
	im, err := panaC8DecodeBytes(file)
	if err != nil {
		t.Fatal(err)
	}
	if !slicesEqual(im.Data, pix) {
		t.Fatal("wrong output")
	}
}
