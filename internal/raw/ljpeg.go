package raw

import (
	"errors"
	"fmt"
)

// Lossless JPEG (ITU-T T.81 process 14, SOF3) is the compression of Canon
// CR2, of most DNG files (Compression = 7) and of Sony's lossless ARW. This
// file implements the decoder from the specification: Annex B for the
// syntax, Annex C/F for Huffman tables and Annex H for prediction.
//
// The decoder hands rows of samples to a callback instead of returning one
// buffer, because every container lays the samples out differently (CR2
// slices, DNG tiles whose rows are split over two JPEG rows, ...): the
// callback copies them straight to their final place.

// LJPEG is a parsed lossless JPEG stream.
type LJPEG struct {
	Width, Height   int // frame size in samples per component (X, Y)
	Components      int // number of interleaved components (1..4)
	Precision       int // bits per sample (2..16)
	Predictor       int // selection value 1..7 (T.81 Table H.1)
	PointTransform  int // Pt: samples are stored as value << Pt
	RestartInterval int // in pixels (MCUs), 0 if none

	tables [4]*jpegHuff // per scan component, in interleaving order
	data   []byte
	scan   int // offset of the entropy-coded segment
}

// ErrLJPEG reports a malformed lossless JPEG stream.
var ErrLJPEG = errors.New("ljpeg: malformed stream")

// ParseLJPEG reads the headers of a lossless JPEG stream (SOI up to SOS).
// data must hold the whole stream; it is kept, not copied.
func ParseLJPEG(data []byte) (*LJPEG, error) {
	if len(data) < 4 || data[0] != 0xFF || data[1] != 0xD8 {
		return nil, fmt.Errorf("%w: no SOI", ErrLJPEG)
	}
	j := &LJPEG{data: data}
	var dht [4]*jpegHuff
	type comp struct{ id, h, v int }
	var comps []comp
	p := 2
	for {
		// Markers may be preceded by any number of 0xFF fill bytes (B.1.1.2).
		for p < len(data) && data[p] == 0xFF && p+1 < len(data) && data[p+1] == 0xFF {
			p++
		}
		if p+4 > len(data) || data[p] != 0xFF {
			return nil, fmt.Errorf("%w: bad marker at %d", ErrLJPEG, p)
		}
		m := data[p+1]
		l := int(data[p+2])<<8 | int(data[p+3])
		if l < 2 || p+2+l > len(data) {
			return nil, fmt.Errorf("%w: bad segment length", ErrLJPEG)
		}
		seg := data[p+4 : p+2+l]
		p += 2 + l
		switch {
		case m == 0xC3: // SOF3, lossless Huffman
			if len(seg) < 6 {
				return nil, fmt.Errorf("%w: short SOF", ErrLJPEG)
			}
			j.Precision = int(seg[0])
			j.Height = int(seg[1])<<8 | int(seg[2])
			j.Width = int(seg[3])<<8 | int(seg[4])
			j.Components = int(seg[5])
			if j.Components < 1 || j.Components > 4 || len(seg) < 6+3*j.Components {
				return nil, fmt.Errorf("%w: bad component count", ErrLJPEG)
			}
			for i := 0; i < j.Components; i++ {
				c := seg[6+3*i:]
				comps = append(comps, comp{int(c[0]), int(c[1] >> 4), int(c[1] & 15)})
				if c[1] != 0x11 {
					return nil, fmt.Errorf("%w: lossless JPEG with subsampled components", ErrUnsupported)
				}
			}
		case m >= 0xC0 && m <= 0xCF && m != 0xC4 && m != 0xC8 && m != 0xCC:
			return nil, fmt.Errorf("%w: JPEG SOF%d is not lossless Huffman", ErrUnsupported, m-0xC0)
		case m == 0xC4: // DHT
			for len(seg) >= 17 {
				class, id := seg[0]>>4, seg[0]&15
				var counts [16]uint8
				copy(counts[:], seg[1:17])
				n := 0
				for _, c := range counts {
					n += int(c)
				}
				if len(seg) < 17+n || id > 3 {
					return nil, fmt.Errorf("%w: bad DHT", ErrLJPEG)
				}
				t, err := newJPEGHuff(counts, seg[17:17+n])
				if err != nil {
					return nil, err
				}
				if class == 0 {
					dht[id] = t
				}
				seg = seg[17+n:]
			}
		case m == 0xDD: // DRI
			if len(seg) >= 2 {
				j.RestartInterval = int(seg[0])<<8 | int(seg[1])
			}
		case m == 0xDA: // SOS
			if j.Components == 0 || len(seg) == 0 {
				return nil, fmt.Errorf("%w: SOS before SOF", ErrLJPEG)
			}
			ns := int(seg[0])
			if ns != j.Components || len(seg) < 1+2*ns+3 {
				return nil, fmt.Errorf("%w: scan does not cover all components", ErrUnsupported)
			}
			for i := 0; i < ns; i++ {
				tid := seg[2+2*i] >> 4
				if tid > 3 || dht[tid] == nil {
					return nil, fmt.Errorf("%w: missing Huffman table", ErrLJPEG)
				}
				j.tables[i] = dht[tid]
			}
			j.Predictor = int(seg[1+2*ns])
			j.PointTransform = int(seg[3+2*ns] & 15)
			j.scan = p
			if j.Predictor < 1 || j.Predictor > 7 {
				return nil, fmt.Errorf("%w: predictor %d", ErrLJPEG, j.Predictor)
			}
			if j.Precision < 2 || j.Precision > 16 || j.PointTransform >= j.Precision {
				return nil, fmt.Errorf("%w: precision %d", ErrLJPEG, j.Precision)
			}
			if j.Width == 0 || j.Height == 0 {
				return nil, fmt.Errorf("%w: empty frame", ErrLJPEG)
			}
			// Every sample takes at least one bit; a frame far larger
			// than its data would only decode noise, slowly.
			if int64(j.Width)*int64(j.Height)*int64(j.Components) > int64(len(data))*maxSamplesPerByte {
				return nil, fmt.Errorf("%w: %d×%d frame in %d bytes", ErrLJPEG, j.Width, j.Height, len(data))
			}
			if j.RestartInterval > 0 && j.RestartInterval%j.Width != 0 {
				return nil, fmt.Errorf("%w: restart interval not a whole number of rows", ErrUnsupported)
			}
			return j, nil
		case m == 0xD9:
			return nil, fmt.Errorf("%w: EOI before SOS", ErrLJPEG)
		}
		// APPn, COM, DQT, DNL... are skipped.
	}
}

// DecodeRows decodes the scan and calls fn once per row, in order, with
// the row's Width*Components interleaved samples. row is reused for the
// next call, so fn must copy what it keeps.
func (j *LJPEG) DecodeRows(fn func(y int, row []uint16)) error {
	w := j.Width * j.Components
	buf := make([]uint16, 3*w)
	cur, prev, out := buf[:w], buf[w:2*w], buf[2*w:]
	d := make([]int32, w)
	br := newJPEGBits(j.data[j.scan:])
	rowsPerRestart := 0
	if j.RestartInterval > 0 {
		rowsPerRestart = j.RestartInterval / j.Width
	}
	first := true
	for y := 0; y < j.Height; y++ {
		if rowsPerRestart > 0 && y > 0 && y%rowsPerRestart == 0 {
			if err := br.restart(); err != nil {
				return err
			}
			first = true
		}
		j.decodeRow(&br, cur, prev, d, first)
		first = false
		if j.PointTransform > 0 {
			for i, v := range cur {
				out[i] = v << j.PointTransform
			}
			fn(y, out)
		} else {
			fn(y, cur)
		}
		cur, prev = prev, cur
	}
	return nil
}

// Decode decodes the whole stream into one interleaved buffer of
// Width*Height*Components samples.
func (j *LJPEG) Decode() ([]uint16, error) {
	w := j.Width * j.Components
	pix := make([]uint16, w*j.Height)
	err := j.DecodeRows(func(y int, row []uint16) { copy(pix[y*w:], row) })
	return pix, err
}

// DecodeLJPEG parses and decodes a lossless JPEG stream.
func DecodeLJPEG(data []byte) (*LJPEG, []uint16, error) {
	j, err := ParseLJPEG(data)
	if err != nil {
		return nil, nil, err
	}
	pix, err := j.Decode()
	return j, pix, err
}

// decodeRow decodes one row into cur, using d as scratch for the
// differences. prev is the previous row (unused when first is set).
// Prediction follows T.81 H.1.2.1: the first row of a scan or restart
// interval predicts from the left neighbour (from 2^(P-Pt-1) for its first
// sample), the first sample of other rows from the one above, and
// everything else with the selected predictor. Arithmetic is modulo 2^16
// (H.1.2.1).
func (j *LJPEG) decodeRow(br *jpegBits, cur, prev []uint16, d []int32, first bool) {
	nc := j.Components
	br.diffs(d, &j.tables, nc)
	for c := 0; c < nc; c++ {
		var p int32
		if first {
			p = 1 << (j.Precision - j.PointTransform - 1)
		} else {
			p = int32(prev[c])
		}
		cur[c] = uint16(p + d[c])
	}
	pred := j.Predictor
	if first {
		pred = 1
	}
	switch pred {
	case 1:
		for i := nc; i < len(cur); i++ {
			cur[i] = uint16(int32(cur[i-nc]) + d[i])
		}
	case 2:
		for i := nc; i < len(cur); i++ {
			cur[i] = uint16(int32(prev[i]) + d[i])
		}
	default:
		for i := nc; i < len(cur); i++ {
			p := ljpegPredict(pred, int32(cur[i-nc]), int32(prev[i]), int32(prev[i-nc]))
			cur[i] = uint16(p + d[i])
		}
	}
}

// predict implements the predictors of T.81 Table H.1 (Ra left, Rb above,
// Rc above-left).
func ljpegPredict(sel int, ra, rb, rc int32) int32 {
	switch sel {
	case 1:
		return ra
	case 2:
		return rb
	case 3:
		return rc
	case 4:
		return ra + rb - rc
	case 5:
		return ra + (rb-rc)>>1
	case 6:
		return rb + (ra-rc)>>1
	default:
		return (ra + rb) >> 1
	}
}
