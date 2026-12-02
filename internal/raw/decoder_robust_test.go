package raw

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math/rand"
	"os"
	"sort"
	"testing"
)

// Robustness of the CRX and RawFormat 8 decoders on corrupt versions of
// every sample: truncations, random byte flips, zeroed and 0xFF ranges in
// the image data, and mutated header fields (CMP1 fields, CRX tile and
// plane headers, Panasonic IFD0 tags) including zero and huge values.
// Every decode must, within the deadline and the memory bound, return an
// error or an image of the size the (corrupt) file declares; a panic,
// even one recovered by raw.Decode, is a failure.
//
// The default runs a deterministic subset of the variants of each file;
// RAWROOM_LONG=1 (or -long) runs all of them, plus more seeds and
// truncation points.

func mustRead(t testing.TB, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// corruptCase is one variant of a sample.
type corruptCase struct {
	group string
	name  string
	file  func() []byte // the whole corrupt file, decoded with raw.Decode
	// direct CRX decode instead of a file (truncated sample data).
	crx     *crxHeader
	crxData []byte
}

// patched returns a copy of data with b written at off.
func patched(data []byte, off int, b []byte) []byte {
	c := append([]byte(nil), data...)
	copy(c[off:], b)
	return c
}

func fill(data []byte, off, n int, v byte) []byte {
	c := append([]byte(nil), data...)
	end := min(off+n, len(c))
	for i := max(off, 0); i < end; i++ {
		c[i] = v
	}
	return c
}

// flips flips k random bytes (xor with a non-zero value) in [lo, hi).
func flips(data []byte, lo, hi, k int, seed int64) []byte {
	c := append([]byte(nil), data...)
	if hi <= lo {
		return c
	}
	rng := rand.New(rand.NewSource(seed))
	for i := 0; i < k; i++ {
		c[lo+rng.Intn(hi-lo)] ^= byte(1 + rng.Intn(255))
	}
	return c
}

func be32(v uint32) []byte { return binary.BigEndian.AppendUint32(nil, v) }
func be16(v uint16) []byte { return binary.BigEndian.AppendUint16(nil, v) }
func le32(v uint32) []byte { return binary.LittleEndian.AppendUint32(nil, v) }
func le16(v uint16) []byte { return binary.LittleEndian.AppendUint16(nil, v) }

// u32Values are the replacement values for a 32-bit size or offset.
func u32Values(orig uint32) []uint32 {
	return []uint32{0, 1, 2, orig - 1, orig + 1, orig / 2, orig * 2, 0x7FFF, 0xFFFF, 0x10000, 0x7FFFFFFF, 0xFFFFFFFF}
}

func u16Values(orig uint16) []uint16 {
	return []uint16{0, 1, orig - 1, orig + 1, orig / 2, orig * 2, 0x7FFF, 0x8000, 0xFFFF}
}

// commonCases are the variants that only need the image data range
// [lo, hi) of the file: truncations, flips and filled ranges.
func commonCases(data []byte, lo, hi int, name string) []corruptCase {
	var cs []corruptCase
	n := len(data)
	trunc := func(k int) {
		if k >= 0 && k < n {
			cs = append(cs, corruptCase{group: "truncate", name: fmt.Sprintf("truncate at %d", k), file: func() []byte { return data[:k] }})
		}
	}
	for _, k := range []int{0, 1, 7, 8, 12, 16, 64, 512, 4096} {
		trunc(k)
	}
	span := hi - lo
	for _, k := range []int{lo - 1, lo, lo + 1, lo + 16, lo + 0x70, lo + 4096, lo + span/100, lo + span/4, lo + span/2, lo + 3*span/4, lo + 99*span/100, hi - 16, hi - 2, hi - 1, n - 16, n - 2, n - 1} {
		trunc(k)
	}
	if longTests() {
		for i := 1; i < 200; i++ {
			trunc(int(int64(n) * int64(i) / 200))
		}
		for k := 0; k < min(lo, 8192); k += 97 {
			trunc(k)
		}
	}

	seeds := 2
	if longTests() {
		seeds = 12
	}
	base := fnvBytes(name)
	for s := 0; s < seeds; s++ {
		seed := base + int64(s)
		for _, k := range []int{1, 16, 1024} {
			cs = append(cs, corruptCase{group: "flip", name: fmt.Sprintf("%d flips seed %d", k, seed),
				file: func() []byte { return flips(data, lo, hi, k, seed) }})
		}
		// Flips concentrated at the start of the data (tile, plane,
		// stripe headers and the first coded rows).
		cs = append(cs, corruptCase{group: "flip", name: fmt.Sprintf("8 flips in the first 4 KiB seed %d", seed),
			file: func() []byte { return flips(data, lo, min(lo+4096, hi), 8, seed) }})
	}

	for _, v := range []byte{0, 0xFF} {
		for _, r := range []struct {
			what   string
			off, n int
		}{
			{"first 16 bytes", lo, 16},
			{"first 4 KiB", lo, 4096},
			{"4 KiB after 0x70", lo + 0x70, 4096},
			{"1 MiB in the middle", lo + span/2, 1 << 20},
			{"last 4 KiB", hi - 4096, 4096},
			{"second half", lo + span/2, span},
		} {
			cs = append(cs, corruptCase{group: "fill", name: fmt.Sprintf("%#x over %s", v, r.what),
				file: func() []byte { return fill(data, r.off, r.n, v) }})
		}
	}
	return cs
}

// cr3Cases adds CR3-specific variants: CMP1 fields, the CRX headers at
// the start of the image sample, and truncated sample data given to
// crxDecode directly (raw.Decode refuses a sample that overruns the file).
func cr3Cases(t *testing.T, data []byte, name string) []corruptCase {
	f, err := parseCR3(bytes.NewReader(data), int64(len(data)))
	if err != nil || f.mainTrack < 0 {
		t.Fatalf("parse CR3: %v", err)
	}
	tr := f.tracks[f.mainTrack]
	off64, n64, ok := tr.sample(0)
	if !ok {
		t.Fatal("no image sample")
	}
	off, n := int(off64), int(n64)
	cmp1At := bytes.Index(data, append([]byte("CMP1"), tr.cmp1...))
	if cmp1At < 0 {
		t.Fatal("CMP1 box not found")
	}
	cmp1At += 4
	cs := commonCases(data, off, off+n, name)

	be := binary.BigEndian
	pl := tr.cmp1
	field := func(what string, at int, b []byte) {
		cs = append(cs, corruptCase{group: "cmp1", name: fmt.Sprintf("CMP1 %s = %x", what, b),
			file: func() []byte { return patched(data, cmp1At+at, b) }})
	}
	for _, fl := range []struct {
		what string
		at   int
	}{{"width", 8}, {"height", 12}, {"tile width", 16}, {"tile height", 20}, {"mdat header size", 28}} {
		for _, v := range u32Values(be.Uint32(pl[fl.at:])) {
			field(fl.what, fl.at, be32(v))
		}
	}
	for _, v := range []uint16{0, 0x100, 0x200, 0x300, 0xFFFF} {
		field("version", 4, be16(v))
	}
	for _, v := range []byte{0, 1, 8, 10, 12, 13, 15, 16, 17, 32, 255} {
		field("bits", 24, []byte{v})
	}
	for _, planes := range []byte{0, 1, 2, 3, 4, 5, 8, 15} {
		for _, cfa := range []byte{pl[25] & 15, 3, 4, 15} {
			field("planes|cfa", 25, []byte{planes<<4 | cfa})
		}
	}
	for _, enc := range []byte{0, 1, 2, 3, 4, 15} {
		for _, lv := range []byte{0, 1, 2, 3, 4, 15} {
			field("enc|levels", 26, []byte{enc<<4 | lv})
		}
	}
	for _, v := range []byte{0, 0x40, 0x80, 0xC0, 0xFF} {
		field("tile flags", 27, []byte{v})
	}
	field("extended header flag", 32, []byte{0x80})
	field("extended header flag", 32, []byte{0xFF})

	// CRX headers at the start of the sample (tile, plane and subband
	// headers: sizes, flags, quantisation fields).
	hdrSize := min(int(be.Uint32(pl[28:])), n, 1<<16)
	for i := 0; i+4 <= hdrSize; i += 2 {
		for _, v := range u32Values(be.Uint32(data[off+i:])) {
			if i%4 == 0 || v == 0 || v == 0xFFFFFFFF {
				cs = append(cs, corruptCase{group: "crxhdr", name: fmt.Sprintf("sample header u32 at %d = %#x", i, v),
					file: func() []byte { return patched(data, off+i, be32(v)) }})
			}
		}
		for _, v := range []uint16{0, 0xFF01, 0xFF02, 0xFF03, 0xFF13, 0xFFFF} {
			cs = append(cs, corruptCase{group: "crxhdr", name: fmt.Sprintf("sample header u16 at %d = %#x", i, v),
				file: func() []byte { return patched(data, off+i, be16(v)) }})
		}
	}

	// Truncated and extended sample data, decoded directly.
	hdr := tr.hdr
	sample := data[off : off+n]
	for _, k := range []int{0, 1, 12, hdrSize / 2, hdrSize, hdrSize + 1, hdrSize + 64, n / 4, n / 2, n - 1024, n - 16, n - 1} {
		if k >= 0 && k < n {
			cs = append(cs, corruptCase{group: "crxtrunc", name: fmt.Sprintf("crxDecode on %d of %d bytes", k, n), crx: &hdr, crxData: sample[:k]})
		}
	}
	if longTests() {
		for i := 1; i < 64; i++ {
			k := int(int64(n) * int64(i) / 64)
			cs = append(cs, corruptCase{group: "crxtrunc", name: fmt.Sprintf("crxDecode on %d of %d bytes", k, n), crx: &hdr, crxData: sample[:k]})
		}
	}
	padded := append(append([]byte(nil), sample...), make([]byte, 4096)...)
	cs = append(cs, corruptCase{group: "crxtrunc", name: "crxDecode with 4 KiB of zeros appended", crx: &hdr, crxData: padded})
	// Header fields changed after parsing (a decoder must not trust the
	// header struct to match the data either).
	for _, mut := range []struct {
		what string
		f    func(h *crxHeader)
	}{
		{"levels 0", func(h *crxHeader) { h.imageLevels = 0 }},
		{"levels 3", func(h *crxHeader) { h.imageLevels = 3 }},
		{"cfa 3", func(h *crxHeader) { h.cfaLayout = 3 }},
		{"bits 16", func(h *crxHeader) { h.nBits = 16 }},
		{"bits 8", func(h *crxHeader) { h.nBits = 8 }},
		{"enc 3 median 14", func(h *crxHeader) { h.encType, h.medianBits = 3, 14 }},
	} {
		h := hdr
		mut.f(&h)
		cs = append(cs, corruptCase{group: "crxtrunc", name: "crxDecode with header " + mut.what, crx: &h, crxData: sample})
	}
	return cs
}

// rf8Tags are the IFD0 tags a RawFormat 8 file carries beyond the older
// formats (0x39-0x48), plus the generic ones the decoder depends on.
func rw2TagsToMutate(tag uint16) bool {
	switch tag {
	case tagPanaSensorWidth, tagPanaSensorHeight, tagPanaBitsPerSmp, tagPanaRawFormat, tagPanaRawDataOff, TagStripOffsets:
		return true
	}
	return tag >= 0x39 && tag <= 0x48
}

// rw2Cases adds RW2 variants: every RawFormat 8 related IFD0 tag mutated
// (value words, counts and types).
func rw2Cases(t *testing.T, data []byte, name string) []corruptCase {
	tf, err := ParseTIFF(bytes.NewReader(data), int64(len(data)), 0)
	if err != nil {
		t.Fatal(err)
	}
	ifd, err := tf.IFD(tf.First)
	if err != nil {
		t.Fatal(err)
	}
	lo := int64(len(data))
	if v, ok := ifd.Uint(tagPanaRawDataOff); ok && int64(v) < lo {
		lo = int64(v)
	} else if v, ok := ifd.Uint(TagStripOffsets); ok && int64(v) < lo {
		lo = int64(v)
	}
	cs := commonCases(data, int(lo), len(data), name)

	le := binary.LittleEndian
	ifdOff := int(ifd.Offset)
	cnt := int(le.Uint16(data[ifdOff:]))
	for i := 0; i < cnt; i++ {
		ent := ifdOff + 2 + 12*i
		tag := le.Uint16(data[ent:])
		if !rw2TagsToMutate(tag) {
			continue
		}
		e := ifd.Entries[tag]
		at := int(e.Offset)
		size := int(e.Count)
		if int(e.Type) < len(typeSize) {
			size *= typeSize[e.Type]
		}
		add := func(what string, off int, b []byte) {
			cs = append(cs, corruptCase{group: "tag", name: fmt.Sprintf("tag %#x %s = %x", tag, what, b),
				file: func() []byte { return patched(data, off, b) }})
		}
		switch {
		case e.Type == TShort && e.Count == 1:
			for _, v := range u16Values(le.Uint16(data[at:])) {
				add("value", at, le16(v))
			}
		case e.Type == TLong && e.Count == 1:
			for _, v := range u32Values(le.Uint32(data[at:])) {
				add("value", at, le32(v))
			}
		default:
			for w := 0; w+2 <= size && at+w+2 <= len(data); w += 2 {
				for _, v := range []uint16{0, 1, le.Uint16(data[at+w:]) + 1, le.Uint16(data[at+w:]) ^ 0x8000, 0x7FFF, 0xFFFF} {
					add(fmt.Sprintf("word %d", w/2), at+w, le16(v))
				}
				if w+4 <= size {
					for _, v := range []uint32{0, 0x7FFFFFFF, 0xFFFFFFFF, le.Uint32(data[at+w:]) * 2} {
						add(fmt.Sprintf("u32 at byte %d", w), at+w, le32(v))
					}
				}
			}
		}
		for _, c := range []uint32{0, 1, e.Count - 1, e.Count + 1, 0xFFFFFFFF} {
			add("count", ent+4, le32(c))
		}
		for _, ty := range []uint16{TByte, TShort, TLong, TUndefined} {
			if ty != e.Type {
				add("type", ent+2, le16(ty))
			}
		}
	}
	return cs
}

// pickCases keeps every case in long mode; otherwise a deterministic
// subset: up to quota cases per group, spread over the group.
func pickCases(cs []corruptCase, name string) []corruptCase {
	if longTests() {
		return cs
	}
	quota := map[string]int{"truncate": 12, "flip": 8, "fill": 6, "cmp1": 14, "crxhdr": 10, "crxtrunc": 8, "tag": 30}
	groups := map[string][]corruptCase{}
	var order []string
	for _, c := range cs {
		if _, ok := groups[c.group]; !ok {
			order = append(order, c.group)
		}
		groups[c.group] = append(groups[c.group], c)
	}
	rng := rand.New(rand.NewSource(fnvBytes(name)))
	var out []corruptCase
	for _, g := range order {
		l := groups[g]
		q := quota[g]
		if q == 0 || len(l) <= q {
			out = append(out, l...)
			continue
		}
		idx := rng.Perm(len(l))[:q]
		sort.Ints(idx)
		for _, i := range idx {
			out = append(out, l[i])
		}
	}
	return out
}

// checkCorrupt decodes one corrupt variant and checks the invariants.
func checkCorrupt(t *testing.T, c corruptCase) {
	t.Helper()
	if c.crx != nil {
		hdr := *c.crx
		out := make([]uint16, hdr.fWidth*hdr.fHeight)
		r := watch(t, c.name, func() (*Image, error) { return nil, crxDecode(hdr, c.crxData, out) })
		if r.panicked != nil {
			t.Errorf("%s: %v", c.name, r.err)
		}
		if b := allocBound(int64(len(out))*2, int64(len(c.crxData))); r.alloc > b {
			t.Errorf("%s: allocated %d bytes, bound %d", c.name, r.alloc, b)
		}
		return
	}
	data := c.file()
	meta, merr := Decode(bytes.NewReader(data), int64(len(data)), Options{MetaOnly: true})
	if recoveredPanic(merr) {
		t.Errorf("%s: MetaOnly: %v", c.name, merr)
	}
	r := watch(t, c.name, func() (*Image, error) { return Decode(bytes.NewReader(data), int64(len(data)), Options{}) })
	if r.panicked != nil || recoveredPanic(r.err) {
		t.Errorf("%s: %v", c.name, r.err)
		return
	}
	var out int64
	if merr == nil {
		out = int64(meta.W) * int64(meta.H) * int64(max(meta.Channels, 1)) * 2
	}
	if b := allocBound(out, int64(len(data))); r.alloc > b {
		t.Errorf("%s: allocated %d bytes, bound %d (declared output %d bytes)", c.name, r.alloc, b, out)
	}
	if r.err != nil {
		return
	}
	im := r.img
	switch {
	case merr != nil:
		t.Errorf("%s: full decode succeeded but MetaOnly failed: %v", c.name, merr)
	case im.W != meta.W || im.H != meta.H || im.Channels != meta.Channels:
		t.Errorf("%s: decoded %d×%d×%d, header says %d×%d×%d", c.name, im.W, im.H, im.Channels, meta.W, meta.H, meta.Channels)
	case len(im.Data) != im.W*im.H*im.Channels:
		t.Errorf("%s: %d values for %d×%d×%d", c.name, len(im.Data), im.W, im.H, im.Channels)
	}
}

// TestCorruptSamples runs the corrupt variants of every CR3 and
// RawFormat 8 sample.
func TestCorruptSamples(t *testing.T) {
	for _, s := range decodeSamples(t, true) {
		t.Run(s.name, func(t *testing.T) {
			data := mustRead(t, s.path)
			var cs []corruptCase
			if s.kind == "CR3" {
				cs = cr3Cases(t, data, s.name)
			} else {
				cs = rw2Cases(t, data, s.name)
			}
			cs = pickCases(cs, s.name)
			t.Logf("%d variants", len(cs))
			for _, c := range cs {
				checkCorrupt(t, c)
				if t.Failed() && hung.Load() {
					return
				}
			}
		})
	}
}

// TestCorruptSynthetic needs no samples: the synthetic CR3 and RW2 files
// of the fuzz seeds, through every corrupt variant (all of them, as the
// files are small).
func TestCorruptSynthetic(t *testing.T) {
	rng := rand.New(rand.NewSource(3))
	files := map[string][]byte{
		"cr3 seed":   cr3Seed(rng),
		"rw2 8 seed": rw2Seed(8, rng),
	}
	for name, data := range files {
		t.Run(name, func(t *testing.T) {
			var cs []corruptCase
			if name == "cr3 seed" {
				cs = cr3Cases(t, data, name)
			} else {
				cs = rw2Cases(t, data, name)
			}
			for _, c := range cs {
				checkCorrupt(t, c)
			}
		})
	}
}
