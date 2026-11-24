package raw

import (
	"encoding/binary"
	"fmt"
	"io"
)

// Panasonic RW2 decoders for RawFormat 1-5 and 7.
//
// RawFormat 1-5 store the data in 0x4000-byte blocks whose two halves are
// swapped: the block as stored is the logical block rotated by 0x2008
// bytes, i.e. logical[0:0x2008] = stored[0x1FF8:0x4000] and
// logical[0x2008:0x4000] = stored[0:0x1FF8]. The logical stream is then
// read in 16-byte words, each a 128-bit little-endian number.
//
// RawFormat 1-4 (most bodies up to 2019, including the GX80 and GH5):
// each 16-byte word codes 14 photosites of a row (2 interleaved CFA
// colours), read from the most significant bit down:
//
//   - Every third photosite (positions 2, 5, 8, 11) is preceded by a 2-bit
//     field s that sets the delta scale sh = 4 >> (3-s), i.e. 0, 1, 2 or 4.
//   - Each colour of the pair keeps a running value. Until the first
//     non-zero 8-bit code of that colour, a code v is a literal: the value
//     becomes v<<4 | next 4 bits (photosites 12 and 13 always take the 4
//     bits; earlier ones only when v != 0, a zero v leaving the value 0).
//   - After that, an 8-bit code d != 0 replaces the running value p by
//     p - (0x80<<sh) + (d<<sh); when the subtraction goes negative, or
//     sh is 4, only its low sh bits are kept before adding d<<sh. A zero
//     code repeats the previous value.
//
// The groups use exactly 128 bits whenever the camera wrote a non-zero
// literal first, which makes every 0x4000-byte block (1024 groups, 14336
// photosites) independent: blocks are decoded in parallel.
//
// RawFormat 5 (GH5S, G9 high-resolution mode): each 16-byte word holds 10
// 12-bit or 9 14-bit values packed from the least significant bit.
//
// RawFormat 7 (S5, S1R high-resolution mode): the same packing as 5 but
// without the block rotation, each row starting on a 16-byte word.

const (
	panaBlock = 0x4000
	panaSplit = 0x2008
)

// panaReadBlocks reads the rotated 0x4000-byte blocks [b0, b1) starting at
// off and calls fn with each block in logical order. Missing bytes at the
// end of the file read as zero.
func panaReadBlocks(r io.ReaderAt, off int64, b0, b1 int, fn func(k int, blk []byte)) error {
	const per = 64 // blocks per ReadAt (1 MiB)
	raw := make([]byte, per*panaBlock)
	var logical [panaBlock]byte
	for k := b0; k < b1; k += per {
		n := min(per, b1-k)
		buf := raw[:n*panaBlock]
		got, err := r.ReadAt(buf, off+int64(k)*panaBlock)
		if err != nil && err != io.EOF {
			return err
		}
		if got == 0 {
			return fmt.Errorf("raw data truncated at block %d", k)
		}
		clear(buf[got:])
		for i := 0; i < n; i++ {
			s := buf[i*panaBlock : (i+1)*panaBlock]
			copy(logical[:panaSplit], s[panaBlock-panaSplit:])
			copy(logical[panaSplit:], s[:panaBlock-panaSplit])
			fn(k+i, logical[:])
		}
	}
	return nil
}

// panaGroup14 decodes one RawFormat 4 group of 14 photosites from a
// 16-byte word into out (len(out) may be shorter at the image end).
func panaGroup14(word []byte, out []uint16) {
	lo := binary.LittleEndian.Uint64(word)
	hi := binary.LittleEndian.Uint64(word[8:])
	// take returns the next n most significant bits of hi:lo.
	take := func(n uint) int {
		v := int(hi >> (64 - n))
		hi = hi<<n | lo>>(64-n)
		lo <<= n
		return v
	}
	var (
		val     [2]int
		started [2]bool
		sh      uint
	)
	for i := 0; i < 14; i++ {
		if i%3 == 2 {
			sh = 4 >> (3 - uint(take(2)))
		}
		p := i & 1
		if started[p] {
			if d := take(8); d != 0 {
				val[p] -= 0x80 << sh
				if val[p] < 0 || sh == 4 {
					val[p] &= 1<<sh - 1
				}
				val[p] += d << sh
			}
		} else {
			v := take(8)
			started[p] = v != 0
			if v != 0 || i > 11 {
				val[p] = v<<4 | take(4)
			}
		}
		if i < len(out) {
			out[i] = uint16(val[p])
		}
	}
}

// panaV4 decodes RawFormat 1-4 into data (w*h values).
func panaV4(in *rw2Info, data []uint16) error {
	total := in.w * in.h
	groups := (total + 13) / 14
	blocks := (groups + 1023) / 1024
	var errs = make([]error, blocks)
	arwParallel(blocks, func(b0, b1 int) {
		err := panaReadBlocks(in.r, in.dataOff, b0, b1, func(k int, blk []byte) {
			for j := 0; j < 1024; j++ {
				px := (k*1024 + j) * 14
				if px >= total {
					return
				}
				panaGroup14(blk[16*j:16*j+16], data[px:min(px+14, total)])
			}
		})
		if err != nil {
			errs[b0] = err
		}
	})
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

// panaUnpackLSB unpacks n values of bits bits from a 16-byte word, least
// significant bit first.
func panaUnpackLSB(word []byte, bits uint, out []uint16, n int) {
	lo := binary.LittleEndian.Uint64(word)
	hi := binary.LittleEndian.Uint64(word[8:])
	mask := uint64(1)<<bits - 1
	for i := 0; i < n && i < len(out); i++ {
		out[i] = uint16(lo & mask)
		lo = lo>>bits | hi<<(64-bits)
		hi >>= bits
	}
}

func panaPixPerWord(bps int) (uint, int, error) {
	switch bps {
	case 12:
		return 12, 10, nil
	case 14:
		return 14, 9, nil
	}
	return 0, 0, fmt.Errorf("Panasonic packed raw with %d bits: %w", bps, ErrUnsupported)
}

// panaV5 decodes RawFormat 5. Not verified against a sample: no RawFormat
// 5 file was available.
func panaV5(in *rw2Info, data []uint16) error {
	bits, ppw, err := panaPixPerWord(in.bps)
	if err != nil {
		return err
	}
	if in.w%ppw != 0 {
		return fmt.Errorf("RawFormat 5 width %d: %w", in.w, ErrUnsupported)
	}
	total := in.w * in.h
	words := (total + ppw - 1) / ppw
	blocks := (words + 1023) / 1024
	errs := make([]error, blocks)
	arwParallel(blocks, func(b0, b1 int) {
		err := panaReadBlocks(in.r, in.dataOff, b0, b1, func(k int, blk []byte) {
			for j := 0; j < 1024; j++ {
				px := (k*1024 + j) * ppw
				if px >= total {
					return
				}
				panaUnpackLSB(blk[16*j:], bits, data[px:min(px+ppw, total)], ppw)
			}
		})
		if err != nil {
			errs[b0] = err
		}
	})
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

// panaV7 decodes RawFormat 7: rows of ceil(w/ppw) 16-byte words.
func panaV7(in *rw2Info, data []uint16) error {
	bits, ppw, err := panaPixPerWord(in.bps)
	if err != nil {
		return err
	}
	w := in.w
	wordsPerRow := (w + ppw - 1) / ppw
	return arwReadRows(in.r, in.dataOff, wordsPerRow*16, in.h, func(y0, y1 int, buf []byte) {
		for y := y0; y < y1; y++ {
			src := buf[(y-y0)*wordsPerRow*16:]
			row := data[y*w : (y+1)*w]
			for j := 0; j < wordsPerRow; j++ {
				x := j * ppw
				panaUnpackLSB(src[16*j:], bits, row[x:], min(ppw, w-x))
			}
		}
	})
}
