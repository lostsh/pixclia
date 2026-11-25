package develop

import "math"

// Ratio Corrected Demosaicing (RCD).
//
// Written from the description of L. Sanz Rodríguez's RCD (2017): a
// directional interpolation that decides between vertical and horizontal
// (and between the two diagonals) from local high-pass energy, and
// interpolates green with ratios to a low-pass "luminance" instead of
// colour differences, which avoids the overshoot of difference-based
// methods at sharp edges of saturated colours. Our formulation:
//
//  1. Directional discrimination. The 7-tap high-pass
//     [1, −3, −1, 6, −1, −3, 1] responds to neither of the two
//     interleaved colours of a CFA line (its even taps −3, 6, −3 and its
//     odd taps 1, −1, −1, 1 both sum to zero) nor to a linear ramp, so it
//     measures real structure only. Its squared response summed over 3
//     pixels along each direction gives V and H energies, and
//     vh = V/(V+H) (near 1: strong vertical variation, interpolate
//     horizontally).
//  2. Low-pass filter. The 3×3 binomial kernel [1 2 1; 2 4 2; 1 2 1]
//     weights R, G and B as 1:2:1 at every CFA position, so
//     lpf ≈ 4×(a luminance) without demosaicing.
//  3. Green at red/blue sites. From each of the 4 neighbours,
//     G ≈ G(nb)·L(i)/L(nb) with L(nb) estimated as the mean of L(i) and
//     L two pixels away (the ratio correction). The N/S estimates are
//     averaged with inverse squared gradient weights, likewise E/W, and
//     the two directions are blended with vh (taken from the 4 diagonal
//     neighbours instead when they are more decisive, which stabilises
//     the choice along edges).
//  4. Red/blue at blue/red sites, from the 4 diagonal neighbours: same
//     scheme on the colour difference (X − G) with a diagonal
//     discrimination pq computed like vh along the diagonals.
//  5. Red and blue at green sites from the 4 orthogonal neighbours (which
//     now have both), on colour differences, blended with vh.
//
// Every step uses only already computed values within a few pixels, so the
// whole thing runs on cache-resident tiles; rcdBorder is the tile margin
// the steps consume.
const rcdBorder = 8

const (
	rcdEps  = 1e-5
	rcdEps2 = 1e-10
)

// abs32 and disc are branch free: on real, noisy data the comparisons
// are unpredictable, and mispredicted branches cost several times the
// arithmetic of the whole step.
func abs32(x float32) float32 {
	return math.Float32frombits(math.Float32bits(x) &^ (1 << 31))
}

// disc blends a pixel's discrimination with its neighbours': the one
// farther from 0.5 (more decisive) wins.
func disc(central, neigh float32) float32 {
	d := abs32(0.5-central) - abs32(0.5-neigh) // < 0: neigh is more decisive
	mask := uint32(int32(math.Float32bits(d)) >> 31)
	return math.Float32frombits(math.Float32bits(central)&^mask | math.Float32bits(neigh)&mask)
}

func demosaicRCD(t *tile, border int) {
	s, w, h := t.s, t.w, t.h
	c, r, g, b := t.c, t.r, t.g, t.b
	// Plane use: t1 holds vh for the whole run; r and b are scratch
	// (energies, lpf, pq) until steps 4 and 5 write their final values.
	vh := t.t1

	// Step 1: high-pass energies. hv² -> r, hh² -> b.
	for y := 3; y < h-3; y++ {
		for x := 3; x < w-3; x++ {
			i := y*s + x
			v := (c[i-3*s] - c[i-s] - c[i+s] + c[i+3*s]) - 3*(c[i-2*s]+c[i+2*s]) + 6*c[i]
			r[i] = v * v
		}
	}
	for y := 3; y < h-3; y++ {
		for x := 3; x < w-3; x++ {
			i := y*s + x
			v := (c[i-3] - c[i-1] - c[i+1] + c[i+3]) - 3*(c[i-2]+c[i+2]) + 6*c[i]
			b[i] = v * v
		}
	}
	for y := 4; y < h-4; y++ {
		for x := 4; x < w-4; x++ {
			i := y*s + x
			V := r[i-s] + r[i] + r[i+s]
			H := b[i-1] + b[i] + b[i+1]
			vh[i] = (V + rcdEps2) / (V + H + 2*rcdEps2)
		}
	}

	// Step 2: low-pass -> b (the energies are no longer needed).
	lpf := b
	for y := 1; y < h-1; y++ {
		for x := 1; x < w-1; x++ {
			i := y*s + x
			lpf[i] = c[i] + 0.5*(c[i-1]+c[i+1]+c[i-s]+c[i+s]) +
				0.25*(c[i-s-1]+c[i-s+1]+c[i+s-1]+c[i+s+1])
		}
	}

	// Step 3: green.
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			if t.lc[y&1][x&1] == 1 {
				g[y*s+x] = c[y*s+x]
			}
		}
	}
	for y := 5; y < h-5; y++ {
		x0 := 5
		if t.lc[y&1][x0&1] == 1 {
			x0++
		}
		for x := x0; x < w-5; x += 2 {
			i := y*s + x
			L := lpf[i]
			ci := c[i]
			gN := c[i-s] * 2 * L / (rcdEps + L + lpf[i-2*s])
			gS := c[i+s] * 2 * L / (rcdEps + L + lpf[i+2*s])
			gW := c[i-1] * 2 * L / (rcdEps + L + lpf[i-2])
			gE := c[i+1] * 2 * L / (rcdEps + L + lpf[i+2])
			cv := abs32(c[i-s] - c[i+s])
			ch := abs32(c[i-1] - c[i+1])
			dN := rcdEps + cv + abs32(ci-c[i-2*s]) + abs32(c[i-s]-c[i-3*s])
			dS := rcdEps + cv + abs32(ci-c[i+2*s]) + abs32(c[i+s]-c[i+3*s])
			dW := rcdEps + ch + abs32(ci-c[i-2]) + abs32(c[i-1]-c[i-3])
			dE := rcdEps + ch + abs32(ci-c[i+2]) + abs32(c[i+1]-c[i+3])
			wN, wS, wW, wE := 1/(dN*dN), 1/(dS*dS), 1/(dW*dW), 1/(dE*dE)
			V := (wN*gN + wS*gS) / (wN + wS)
			H := (wW*gW + wE*gE) / (wW + wE)
			d := disc(vh[i], 0.25*(vh[i-s-1]+vh[i-s+1]+vh[i+s-1]+vh[i+s+1]))
			g[i] = V + d*(H-V)
		}
	}

	// Step 4a: diagonal energies at red/blue sites: P (NW-SE) -> r,
	// Q (NE-SW) -> b (lpf is no longer needed).
	dp, dq := s+1, s-1
	for y := 4; y < h-4; y++ {
		x0 := 4
		if t.lc[y&1][x0&1] == 1 {
			x0++
		}
		for x := x0; x < w-4; x += 2 {
			i := y*s + x
			v := (c[i-3*dp] - c[i-dp] - c[i+dp] + c[i+3*dp]) - 3*(c[i-2*dp]+c[i+2*dp]) + 6*c[i]
			u := (c[i-3*dq] - c[i-dq] - c[i+dq] + c[i+3*dq]) - 3*(c[i-2*dq]+c[i+2*dq]) + 6*c[i]
			r[i] = v * v
			b[i] = u * u
		}
	}
	// pq at red/blue sites, stored at the green site to the right (i+1),
	// which is free in both r and b until step 5.
	for y := 5; y < h-5; y++ {
		x0 := 5
		if t.lc[y&1][x0&1] == 1 {
			x0++
		}
		for x := x0; x < w-5; x += 2 {
			i := y*s + x
			P := r[i-dp] + r[i] + r[i+dp]
			Q := b[i-dq] + b[i] + b[i+dq]
			r[i+1] = (P + rcdEps2) / (P + Q + 2*rcdEps2)
		}
	}
	// Step 4b: the missing one of red/blue at red/blue sites. The pq of
	// the site is at r[i+1], those of its diagonal neighbours at
	// r[i±dp+1], r[i±dq+1]. Results go to a temporary (b's green sites
	// are also free: store at b[i+1]) so the r writes do not clobber pq.
	for y := 6; y < h-6; y++ {
		x0 := 6
		if t.lc[y&1][x0&1] == 1 {
			x0++
		}
		for x := x0; x < w-6; x += 2 {
			i := y*s + x
			ci := c[i]
			dNW, dSE := c[i-dp]-g[i-dp], c[i+dp]-g[i+dp]
			dNE, dSW := c[i-dq]-g[i-dq], c[i+dq]-g[i+dq]
			cp := abs32(c[i-dp] - c[i+dp])
			cq := abs32(c[i-dq] - c[i+dq])
			gNW := rcdEps + cp + abs32(ci-c[i-2*dp])
			gSE := rcdEps + cp + abs32(ci-c[i+2*dp])
			gNE := rcdEps + cq + abs32(ci-c[i-2*dq])
			gSW := rcdEps + cq + abs32(ci-c[i+2*dq])
			wNW, wSE, wNE, wSW := 1/(gNW*gNW), 1/(gSE*gSE), 1/(gNE*gNE), 1/(gSW*gSW)
			P := (wNW*dNW + wSE*dSE) / (wNW + wSE)
			Q := (wNE*dNE + wSW*dSW) / (wNE + wSW)
			d := disc(r[i+1], 0.25*(r[i-dp+1]+r[i+dp+1]+r[i-dq+1]+r[i+dq+1]))
			b[i+1] = g[i] + P + d*(Q-P)
		}
	}
	// Move the step 4 results in place: at a red site r = c, b = estimate;
	// at a blue site the reverse.
	for y := 6; y < h-6; y++ {
		x0 := 6
		if t.lc[y&1][x0&1] == 1 {
			x0++
		}
		for x := x0; x < w-6; x += 2 {
			i := y*s + x
			est := b[i+1]
			if t.lc[y&1][x&1] == 0 {
				r[i], b[i] = c[i], est
			} else {
				r[i], b[i] = est, c[i]
			}
		}
	}

	// Step 5: red and blue at green sites from the orthogonal neighbours.
	for y := 7; y < h-7; y++ {
		x0 := 7
		if t.lc[y&1][x0&1] != 1 {
			x0++
		}
		for x := x0; x < w-7; x += 2 {
			i := y*s + x
			gi := g[i]
			gn, gs, gw, ge := g[i-s], g[i+s], g[i-1], g[i+1]
			gvN := abs32(gi - g[i-2*s])
			gvS := abs32(gi - g[i+2*s])
			ghW := abs32(gi - g[i-2])
			ghE := abs32(gi - g[i+2])
			d := disc(vh[i], 0.25*(vh[i-s-1]+vh[i-s+1]+vh[i+s-1]+vh[i+s+1]))
			for _, pl := range [2][]float32{r, b} {
				n, so, we, ea := pl[i-s], pl[i+s], pl[i-1], pl[i+1]
				cv := abs32(n - so)
				ch := abs32(we - ea)
				dN := rcdEps + cv + gvN
				dS := rcdEps + cv + gvS
				dW := rcdEps + ch + ghW
				dE := rcdEps + ch + ghE
				wN, wS, wW, wE := 1/(dN*dN), 1/(dS*dS), 1/(dW*dW), 1/(dE*dE)
				V := (wN*(n-gn) + wS*(so-gs)) / (wN + wS)
				H := (wW*(we-gw) + wE*(ea-ge)) / (wW + wE)
				pl[i] = gi + V + d*(H-V)
			}
		}
	}
}
