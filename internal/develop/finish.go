package develop

// orientAffine returns the oriented output size and the affine map from an
// unoriented pixel (x, y) of a w×h image to its index in the oriented
// output: base + x*sx + y*sy. It follows the EXIF orientation semantics of
// imageio's orientMap (copied here as an affine form so the hot loops need
// no function call per pixel; develop cannot import imageio, which imports
// develop).
func orientAffine(w, h, o int) (ow, oh, base, sx, sy int) {
	switch o {
	case 2: // mirror horizontally: y*w + (w-1-x)
		return w, h, w - 1, -1, w
	case 3: // rotate 180: (h-1-y)*w + (w-1-x)
		return w, h, (h-1)*w + w - 1, -1, -w
	case 4: // mirror vertically: (h-1-y)*w + x
		return w, h, (h - 1) * w, 1, -w
	case 5: // transpose: x*h + y
		return h, w, 0, h, 1
	case 6: // rotate 90 clockwise: x*h + (h-1-y)
		return h, w, h - 1, h, -1
	case 7: // transverse: (w-1-x)*h + (h-1-y)
		return h, w, (w-1)*h + h - 1, -h, -1
	case 8: // rotate 90 counter-clockwise: (w-1-x)*h + y
		return h, w, (w - 1) * h, -h, 1
	default:
		return w, h, 0, 1, w
	}
}

// finishRow converts one row of white-balanced camera RGB (planar) to the
// output: highlight reconstruction, colour matrix with exposure, gamut
// compression, base curve, and the store at oriented index idx, idx+step...
// Pixel x of the row is at crop coordinates (cx+x·cdx, cy), used to look
// up the highlight chroma grid.
func (p *pipeline) finishRow(rs, gs, bs []float32, idx, step int, cx, cdx, cy float32) {
	out := p.out.Pix
	m00, m01, m02 := p.m[0], p.m[1], p.m[2]
	m10, m11, m12 := p.m[3], p.m[4], p.m[5]
	m20, m21, m22 := p.m[6], p.m[7], p.m[8]
	hlg := p.hlg
	fill := hlg != nil
	icr, icg, icb := 1/p.clip[0], 1/p.clip[1], 1/p.clip[2]
	bc := p.curve
	mix := bc.lumaMix
	gs = gs[:len(rs)]
	bs = bs[:len(rs)]
	for x := range rs {
		r, g, b := rs[x], gs[x], bs[x]
		if fill {
			tr, tg, tb := r*icr, g*icg, b*icb
			if tr > fillLo || tg > fillLo || tb > fillLo {
				r, g, b = hlg.reconstruct(r, g, b, tr, tg, tb, cx+float32(x)*cdx, cy)
			}
		}
		R := m00*r + m01*g + m02*b
		G := m10*r + m11*g + m12*b
		B := m20*r + m21*g + m22*b
		// Gamut compression: colours outside sRGB come out with a negative
		// channel. Desaturate toward the pixel's luminance just enough to
		// bring the lowest channel to 0: luminance and hue are kept and
		// the mapping is continuous (no hard clip of one channel, which
		// shifts hue and creates edges in saturated gradients).
		if mn := min3(R, G, B); mn < 0 {
			Y := 0.2126*R + 0.7152*G + 0.0722*B
			if Y <= 0 {
				R, G, B = 0, 0, 0
			} else {
				t := Y / (Y - mn)
				R = Y + t*(R-Y)
				G = Y + t*(G-Y)
				B = Y + t*(B-Y)
			}
		}
		if !bc.linear {
			pr, pg, pb := bc.at(R), bc.at(G), bc.at(B)
			Y := 0.2126*R + 0.7152*G + 0.0722*B
			if Y > 0 {
				fy := bc.at(Y)
				k := fy / Y
				lr, lg, lb := R*k, G*k, B*k
				if mx := max3(lr, lg, lb); mx > 1 {
					t := (1 - fy) / (mx - fy)
					lr = fy + t*(lr-fy)
					lg = fy + t*(lg-fy)
					lb = fy + t*(lb-fy)
				}
				R = pr + mix*(lr-pr)
				G = pg + mix*(lg-pg)
				B = pb + mix*(lb-pb)
			} else {
				R, G, B = pr, pg, pb
			}
		}
		o := out[3*idx : 3*idx+3 : 3*idx+3]
		o[0], o[1], o[2] = pos(R), pos(G), pos(B)
		idx += step
	}
}

// smooth is the highlight fill weight: smoothstep(fillLo, fillHi, t).
func smooth(t float32) float32 {
	if t <= fillLo {
		return 0
	}
	if t >= fillHi {
		return 1
	}
	u := (t - fillLo) * (1 / (fillHi - fillLo))
	return u * u * (3 - 2*u)
}

// Float helpers with plain comparisons. The min and max builtins handle
// NaN and signed zeros, which costs several branches per call in the hot
// loops; our values are never NaN.

func pos(x float32) float32 {
	if x > 0 {
		return x
	}
	return 0
}

// clampf clamps x to [0, hi].
func clampf(x, hi float32) float32 {
	if x > hi {
		return hi
	}
	if x > 0 {
		return x
	}
	return 0
}

func max3(a, b, c float32) float32 {
	if b > a {
		a = b
	}
	if c > a {
		a = c
	}
	return a
}

func min3(a, b, c float32) float32 {
	if b < a {
		a = b
	}
	if c < a {
		a = c
	}
	return a
}
