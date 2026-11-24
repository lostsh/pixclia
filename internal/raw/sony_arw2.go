package raw

import (
	"encoding/binary"
	"fmt"
)

// Sony "ARW2" compressed raw (Compression 32767, 8 bits per photosite).
//
// Format, as publicly described (e.g. the "Sony ARW2" write-ups and
// ExifTool's SonyToneCurve documentation):
//
// Each row is coded independently in groups of 32 photosites stored in 32
// bytes: two 16-byte blocks, the first holding the 16 even photosites of the
// group (one CFA colour), the second the 16 odd ones. A block is a 128-bit
// little-endian word read from its least significant bit:
//
//	bits   0..10  max   (11 bits)
//	bits  11..21  min   (11 bits)
//	bits  22..25  imax  index of the photosite whose value is max
//	bits  26..29  imin  index of the photosite whose value is min
//	bits  30..127 14 deltas of 7 bits, for the other 14 photosites in order
//
// The deltas are scaled by 2^sh, where sh is the smallest value in 0..4
// with (max-min) < 0x80<<sh, then added to min and clamped to 11 bits.
//
// The 11-bit values are companded. Tag 0x7010 SonyToneCurve gives four
// knots of a piecewise linear curve on the 14-bit range; between knots
// the slope doubles (1, 2, 4, 8, 16). Linearised value = curve[v<<1].
//
// LibRaw convention (verified bit-exact against LibRaw 0.22 unprocessed
// raw output): the curve is built on a 0..0x3fff index from knots
// tag[i]>>2 & 0xfff, and the stored value is curve[v<<1] without a final
// shift, so the data is in the same 14-bit scale as Sony's uncompressed
// files (black 512, white 16383 from the tags).

// sonyCurve builds the 4096-entry decompanding table from the
// SonyToneCurve tag (four 16-bit knots).
func sonyCurve(knots []uint32) [4096]uint16 {
	var curve [4096]uint16
	k := [6]int{0, 0, 0, 0, 0, 4095}
	for i := 0; i < 4 && i < len(knots); i++ {
		k[i+1] = int(knots[i]>>2) & 0xfff
	}
	if len(knots) < 4 {
		// No curve: identity on the 12-bit index (never seen in practice).
		for i := range curve {
			curve[i] = uint16(i)
		}
		return curve
	}
	for i := range curve {
		curve[i] = uint16(i)
	}
	for seg := 0; seg < 5; seg++ {
		for j := k[seg] + 1; j <= k[seg+1] && j < 4096; j++ {
			curve[j] = curve[j-1] + uint16(1<<seg)
		}
	}
	return curve
}

// sonyARW2 decodes the whole strip at off into im.Data, rows in parallel.
func sonyARW2(d *IFD, im *Image, off int64) error {
	w, h := im.W, im.H
	if w%32 != 0 {
		return fmt.Errorf("ARW2 width %d not a multiple of 32: %w", w, ErrUnsupported)
	}
	curve := sonyCurve(d.Uints(tagSonyToneCurve))
	return arwReadRows(d.T.R, off, w, h, func(y0, y1 int, buf []byte) {
		for y := y0; y < y1; y++ {
			sonyARW2Row(buf[(y-y0)*w:(y-y0+1)*w], im.Data[y*w:(y+1)*w], &curve)
		}
	})
}

// sonyARW2Row decodes one row: src and dst have the row width (a
// multiple of 32).
func sonyARW2Row(src []byte, dst []uint16, curve *[4096]uint16) {
	for g := 0; g+32 <= len(src); g += 32 {
		for half := 0; half < 2; half++ {
			blk := src[g+16*half : g+16*half+16]
			lo := binary.LittleEndian.Uint64(blk)
			hi := binary.LittleEndian.Uint64(blk[8:])
			max := int(lo & 0x7ff)
			min := int(lo >> 11 & 0x7ff)
			imax := int(lo >> 22 & 0xf)
			imin := int(lo >> 26 & 0xf)
			sh := uint(0)
			for sh < 4 && 0x80<<sh <= max-min {
				sh++
			}
			// Deltas start at bit 30; keep a 128-bit window as lo/hi.
			bits := lo>>30 | hi<<34
			rest := hi >> 30 // bits beyond the first 64-bit window
			nb := 64
			out := dst[g+half:]
			for i := 0; i < 16; i++ {
				var v int
				switch i {
				case imax:
					v = max
				case imin:
					v = min
				default:
					if nb < 7 {
						bits |= rest << uint(nb)
						rest = 0
						nb += 34
					}
					v = int(bits&0x7f)<<sh + min
					if v > 0x7ff {
						v = 0x7ff
					}
					bits >>= 7
					nb -= 7
				}
				out[2*i] = curve[v<<1]
			}
		}
	}
}
