package develop

import (
	"encoding/binary"
	"image"
	"math"

	"github.com/lostsh/pixclia/internal/raster"
)

// DNG OpcodeList3, written from the Adobe DNG Specification 1.7, chapter 7
// ("Opcode List Processing"). List 3 applies to the demosaiced image of
// the active area, in camera space, before colour conversion: the stage
// where cameras record lens distortion (WarpRectilinear, WarpFisheye),
// lateral chromatic aberration (per-plane warp coefficients) and
// vignetting (FixVignetteRadial) corrections.
//
// When a file has such opcodes the developer stages the whole active area
// as planar float32 camera RGB (white balanced, highlights reconstructed),
// runs the point opcodes in place, and fuses the last warp with the final
// pass: every output pixel of the default crop is mapped through the warp
// (per colour plane) and sampled with a Catmull-Rom bicubic filter before
// the colour matrix and tone curve. A warp that is not the last opcode is
// resampled into a new buffer.
//
// Coordinates: the spec's optical centre (Cx, Cy) is relative to the
// active area; distances are normalised by the distance from the centre
// to the farthest corner. Pixel centres sit at i+0.5. Values seen by the
// opcodes are normalised (0 = black, 1 = white, not white balanced): the
// staged values are divided by the white balance multiplier where an
// opcode is not linear (maps, deltas).

// Opcode IDs (DNG specification Table 7-1 and following).
const (
	opWarpRectilinear   = 1
	opWarpFisheye       = 2
	opFixVignetteRadial = 3
	opMapTable          = 7
	opMapPolynomial     = 8
	opDeltaPerRow       = 10
	opDeltaPerColumn    = 11
	opScalePerRow       = 12
	opScalePerColumn    = 13
)

// op3 is one parsed opcode.
type op3 struct {
	id int
	// warps: per-plane coefficients (radial kr0..kr3, tangential kt0, kt1
	// for WarpRectilinear), vignette: k0..k4 in coef[0].
	coef   [3][6]float64
	cx, cy float64 // optical centre, relative
	// area opcodes
	area                   image.Rectangle // relative to the active area
	plane, planes          int
	rowPitch, colPitch     int
	table                  []float64 // MapTable (normalised), per-row/column values
	poly                   []float64 // MapPolynomial coefficients
	isWarp, isPoint, isMap bool
}

// parseOpcodes3 returns the opcodes of an OpcodeList3 that the developer
// implements; unknown or malformed ones are skipped (the spec lets a
// reader skip optional opcodes; skipping a mandatory one renders the
// image without that correction rather than failing).
func parseOpcodes3(list []byte) []op3 {
	be := binary.BigEndian
	if len(list) < 4 {
		return nil
	}
	n := int(be.Uint32(list))
	p := list[4:]
	var ops []op3
	for i := 0; i < n && len(p) >= 16; i++ {
		id, size := int(be.Uint32(p)), int(be.Uint32(p[12:]))
		if size < 0 || 16+size > len(p) {
			break
		}
		b := p[16 : 16+size]
		p = p[16+size:]
		f64 := func(off int) float64 { return math.Float64frombits(be.Uint64(b[off:])) }
		u32 := func(off int) int { return int(be.Uint32(b[off:])) }
		var o op3
		o.id = id
		switch id {
		case opWarpRectilinear, opWarpFisheye:
			nk := 6
			if id == opWarpFisheye {
				nk = 4
			}
			if len(b) < 4 {
				continue
			}
			np := u32(0)
			if np != 1 && np != 3 || len(b) < 4+8*(np*nk+2) {
				continue
			}
			for pl := range 3 {
				src := min(pl, np-1)
				for k := range nk {
					o.coef[pl][k] = f64(4 + 8*(src*nk+k))
				}
			}
			o.cx, o.cy = f64(4+8*np*nk), f64(4+8*np*nk+8)
			o.isWarp = true
		case opFixVignetteRadial:
			if len(b) < 56 {
				continue
			}
			for k := range 5 {
				o.coef[0][k] = f64(8 * k)
			}
			o.cx, o.cy = f64(40), f64(48)
			o.isPoint = true
		case opMapTable, opMapPolynomial, opDeltaPerRow, opDeltaPerColumn, opScalePerRow, opScalePerColumn:
			if len(b) < 36 {
				continue
			}
			o.area = image.Rect(u32(4), u32(0), u32(12), u32(8))
			o.plane, o.planes = u32(16), u32(20)
			o.rowPitch, o.colPitch = max(u32(24), 1), max(u32(28), 1)
			cnt := u32(32)
			switch id {
			case opMapTable:
				if cnt < 1 || cnt > 65536 || len(b) < 36+2*cnt {
					continue
				}
				o.table = make([]float64, cnt)
				for k := range o.table {
					o.table[k] = float64(be.Uint16(b[36+2*k:])) / 65535
				}
			case opMapPolynomial:
				if cnt < 0 || cnt > 8 || len(b) < 36+8*(cnt+1) {
					continue
				}
				o.poly = make([]float64, cnt+1)
				for k := range o.poly {
					o.poly[k] = f64(36 + 8*k)
				}
			default:
				if cnt < 0 || cnt > 1<<20 || len(b) < 36+4*cnt {
					continue
				}
				o.table = make([]float64, cnt)
				for k := range o.table {
					o.table[k] = float64(math.Float32frombits(be.Uint32(b[36+4*k:])))
				}
			}
			o.isPoint = true
			o.isMap = id == opMapTable || id == opMapPolynomial || id == opDeltaPerRow || id == opDeltaPerColumn
		default:
			continue
		}
		ops = append(ops, o)
	}
	return ops
}

// stage is the staging buffer of the active area.
type stage struct {
	ops     []op3
	act     image.Rectangle // active area in Data
	sw, sh  int             // staged size
	s       float64         // staged pixel size in photosites
	x0, y0  float64         // Data coordinate of the staged image's left/top edge
	ox, oy  float64         // Data coordinate of the output's left/top edge
	fw, fh  int             // output size (before orientation)
	r, g, b []float32
}

// initStage sizes the staging buffers once the geometry is known and
// returns the output size.
func (p *pipeline) initStage(outCrop image.Rectangle) (int, int) {
	st := p.st
	st.sw, st.sh = p.ow, p.oh
	st.s = 1
	switch {
	case p.linearIn:
		st.s = float64(p.k)
	case p.half:
		st.s = float64(p.blockSize() * p.k)
	}
	st.x0, st.y0 = float64(p.cx), float64(p.cy)
	st.ox, st.oy = float64(outCrop.Min.X), float64(outCrop.Min.Y)
	st.fw = int(float64(outCrop.Dx()) / st.s)
	st.fh = int(float64(outCrop.Dy()) / st.s)
	n := st.sw * st.sh
	buf := make([]float32, 3*n)
	st.r, st.g, st.b = buf[:n:n], buf[n:2*n:2*n], buf[2*n:]
	return st.fw, st.fh
}

// emit hands one developed row (white-balanced camera RGB, planar) of the
// run's output geometry, starting at (ox, oy), to the finishing stage or
// to the staging buffer. (cx, cdx, cy) locate its pixels in crop
// coordinates for highlight reconstruction.
func (p *pipeline) emit(rs, gs, bs []float32, ox, oy int, cx, cdx, cy float32) {
	st := p.st
	if st == nil {
		p.finishRow(rs, gs, bs, p.base+oy*p.sy+ox*p.sx, p.sx, cx, cdx, cy)
		return
	}
	o := oy*st.sw + ox
	dr, dg, db := st.r[o:o+len(rs)], st.g[o:o+len(rs)], st.b[o:o+len(rs)]
	hlg := p.hlg
	icr, icg, icb := 1/p.clip[0], 1/p.clip[1], 1/p.clip[2]
	for x := range rs {
		r, g, b := rs[x], gs[x], bs[x]
		if hlg != nil {
			tr, tg, tb := r*icr, g*icg, b*icb
			if tr > fillLo || tg > fillLo || tb > fillLo {
				r, g, b = hlg.reconstruct(r, g, b, tr, tg, tb, cx+float32(x)*cdx, cy)
			}
		}
		dr[x], dg[x], db[x] = r, g, b
	}
}

// warpGeom is a warp opcode resolved to Data coordinates.
type warpGeom struct {
	op     *op3
	xc, yc float64 // optical centre
	m      float64 // normalising distance
}

func (st *stage) warpGeom(o *op3) warpGeom {
	a := st.act
	w := warpGeom{op: o}
	w.xc = float64(a.Min.X) + o.cx*float64(a.Dx())
	w.yc = float64(a.Min.Y) + o.cy*float64(a.Dy())
	for _, c := range [][2]float64{
		{float64(a.Min.X), float64(a.Min.Y)}, {float64(a.Max.X), float64(a.Min.Y)},
		{float64(a.Min.X), float64(a.Max.Y)}, {float64(a.Max.X), float64(a.Max.Y)},
	} {
		w.m = max(w.m, math.Hypot(c[0]-w.xc, c[1]-w.yc))
	}
	return w
}

// src maps the ideal position (x, y) (Data coordinates) to the position
// to sample in plane pl.
func (w *warpGeom) src(x, y float64, pl int) (float64, float64) {
	k := &w.op.coef[pl]
	dx, dy := (x-w.xc)/w.m, (y-w.yc)/w.m
	r2 := dx*dx + dy*dy
	if w.op.id == opWarpFisheye {
		r := math.Sqrt(r2)
		ratio := k[0]
		if r > 1e-12 {
			t := math.Atan(r)
			t2 := t * t
			ratio = t * (k[0] + t2*(k[1]+t2*(k[2]+t2*k[3]))) / r
		}
		return w.xc + w.m*dx*ratio, w.yc + w.m*dy*ratio
	}
	f := k[0] + r2*(k[1]+r2*(k[2]+r2*k[3]))
	xr := f*dx + k[4]*2*dx*dy + k[5]*(r2+2*dx*dx)
	yr := f*dy + k[5]*2*dx*dy + k[4]*(r2+2*dy*dy)
	return w.xc + w.m*xr, w.yc + w.m*yr
}

// runStage applies the opcodes to the staging buffer and finishes the
// output from it.
func (p *pipeline) runStage() {
	st := p.st
	p.hlg = nil // reconstruction was done while staging
	var last *warpGeom
	for i := range st.ops {
		o := &st.ops[i]
		switch {
		case o.isPoint:
			p.pointOp(o)
		case o.isWarp && i == len(st.ops)-1:
			w := st.warpGeom(o)
			last = &w
		case o.isWarp:
			w := st.warpGeom(o)
			p.resample(&w)
		}
	}
	p.finishStage(last)
}

// pointOp applies a per-pixel opcode in place.
func (p *pipeline) pointOp(o *op3) {
	st := p.st
	planes := [3][]float32{st.r, st.g, st.b}
	var vig warpGeom
	if o.id == opFixVignetteRadial {
		vig = st.warpGeom(o)
	}
	raster.ParallelRows(st.sh, func(y0, y1 int) {
		for y := y0; y < y1; y++ {
			cy := st.y0 + (float64(y)+0.5)*st.s // Data coordinate of the centre
			for x := range st.sw {
				cx := st.x0 + (float64(x)+0.5)*st.s
				i := y*st.sw + x
				if o.id == opFixVignetteRadial {
					dx, dy := (cx-vig.xc)/vig.m, (cy-vig.yc)/vig.m
					r2 := dx*dx + dy*dy
					k := &o.coef[0]
					g := float32(1 + r2*(k[0]+r2*(k[1]+r2*(k[2]+r2*(k[3]+r2*k[4])))))
					st.r[i] *= g
					st.g[i] *= g
					st.b[i] *= g
					continue
				}
				// Area opcodes address photosites of the active area.
				ax := int(cx) - st.act.Min.X
				ay := int(cy) - st.act.Min.Y
				if ax < o.area.Min.X || ax >= o.area.Max.X || ay < o.area.Min.Y || ay >= o.area.Max.Y ||
					(ax-o.area.Min.X)%o.colPitch != 0 && st.s == 1 || (ay-o.area.Min.Y)%o.rowPitch != 0 && st.s == 1 {
					continue
				}
				ri, ci := (ay-o.area.Min.Y)/o.rowPitch, (ax-o.area.Min.X)/o.colPitch
				for pl := o.plane; pl < o.plane+o.planes && pl < 3; pl++ {
					v := float64(planes[pl][i])
					mul := p.mul[pl]
					if o.isMap {
						v /= mul
					}
					switch o.id {
					case opMapTable:
						v = o.table[min(max(int(v*65535+0.5), 0), len(o.table)-1)]
					case opMapPolynomial:
						r := 0.0
						for k := len(o.poly) - 1; k >= 0; k-- {
							r = r*v + o.poly[k]
						}
						v = r
					case opDeltaPerRow:
						if ri < len(o.table) {
							v += o.table[ri]
						}
					case opDeltaPerColumn:
						if ci < len(o.table) {
							v += o.table[ci]
						}
					case opScalePerRow:
						if ri < len(o.table) {
							v *= o.table[ri]
						}
					case opScalePerColumn:
						if ci < len(o.table) {
							v *= o.table[ci]
						}
					}
					if o.isMap {
						v *= mul
					}
					planes[pl][i] = float32(max(v, 0))
				}
			}
		}
	})
}

// sample returns plane pl at staged position (u, v) (pixel centres at
// integers) with a Catmull-Rom bicubic filter, edges clamped.
func (st *stage) sample(pl []float32, u, v float64) float32 {
	fu, fv := math.Floor(u), math.Floor(v)
	iu, iv := int(fu), int(fv)
	wx := catmullRom(float32(u - fu))
	wy := catmullRom(float32(v - fv))
	w, h := st.sw, st.sh
	var sum float32
	if iu >= 1 && iv >= 1 && iu+2 < w && iv+2 < h {
		o := (iv-1)*w + iu - 1
		for j := range 4 {
			r := pl[o+j*w : o+j*w+4 : o+j*w+4]
			sum += wy[j] * (wx[0]*r[0] + wx[1]*r[1] + wx[2]*r[2] + wx[3]*r[3])
		}
		return sum
	}
	for j := range 4 {
		y := min(max(iv-1+j, 0), h-1)
		var row float32
		for i := range 4 {
			x := min(max(iu-1+i, 0), w-1)
			row += wx[i] * pl[y*w+x]
		}
		sum += wy[j] * row
	}
	return sum
}

// catmullRom returns the 4 Catmull-Rom (Keys a = −0.5) weights for
// fractional offset t.
func catmullRom(t float32) [4]float32 {
	t2, t3 := t*t, t*t*t
	return [4]float32{
		(-t3 + 2*t2 - t) / 2,
		(3*t3 - 5*t2 + 2) / 2,
		(-3*t3 + 4*t2 + t) / 2,
		(t3 - t2) / 2,
	}
}

// toStaged converts a Data coordinate to a staged pixel position.
func (st *stage) toStaged(x, y float64) (float64, float64) {
	return (x-st.x0)/st.s - 0.5, (y-st.y0)/st.s - 0.5
}

// resample applies a warp that is not the last opcode into new buffers.
func (p *pipeline) resample(w *warpGeom) {
	st := p.st
	n := st.sw * st.sh
	buf := make([]float32, 3*n)
	nr, ng, nb := buf[:n:n], buf[n:2*n:2*n], buf[2*n:]
	src := [3][]float32{st.r, st.g, st.b}
	dst := [3][]float32{nr, ng, nb}
	raster.ParallelRows(st.sh, func(y0, y1 int) {
		for y := y0; y < y1; y++ {
			cy := st.y0 + (float64(y)+0.5)*st.s
			for x := range st.sw {
				cx := st.x0 + (float64(x)+0.5)*st.s
				for pl := range 3 {
					u, v := st.toStaged(w.src(cx, cy, pl))
					dst[pl][y*st.sw+x] = clampf(st.sample(src[pl], u, v), p.clip[pl])
				}
			}
		}
	})
	st.r, st.g, st.b = nr, ng, nb
}

// finishStage samples the output crop from the staging buffer, through
// the last warp if any, and finishes it.
func (p *pipeline) finishStage(w *warpGeom) {
	st := p.st
	planes := [3][]float32{st.r, st.g, st.b}
	raster.ParallelRows(st.fh, func(y0, y1 int) {
		buf := make([]float32, 3*st.fw)
		rows := [3][]float32{buf[:st.fw], buf[st.fw : 2*st.fw], buf[2*st.fw:]}
		for y := y0; y < y1; y++ {
			cy := st.oy + (float64(y)+0.5)*st.s
			for x := range st.fw {
				cx := st.ox + (float64(x)+0.5)*st.s
				for pl := range 3 {
					sx, sy := cx, cy
					if w != nil {
						sx, sy = w.src(cx, cy, pl)
					}
					u, v := st.toStaged(sx, sy)
					rows[pl][x] = clampf(st.sample(planes[pl], u, v), p.clip[pl])
				}
			}
			p.finishRow(rows[0], rows[1], rows[2], p.base+y*p.sy, p.sx, 0, 0, 0)
		}
	})
}
