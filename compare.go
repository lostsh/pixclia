package main

import (
	"fmt"
	"io"
	"math"

	"github.com/lostsh/pixclia/internal/colour"
	"github.com/lostsh/pixclia/internal/imageio"
)

// CompareResult holds difference metrics between two images of the same
// size: MAE (mean absolute error over channels, % of full scale, like
// ImageMagick's normalised MAE), the mean colour of each and their
// difference in 8-bit levels, the mean CIE76 ΔE and the largest channel
// difference in 8-bit levels.
type CompareResult struct {
	A       string     `json:"a"`
	B       string     `json:"b"`
	Width   int        `json:"width"`
	Height  int        `json:"height"`
	MAE     float64    `json:"mae_percent"`
	MeanA   [3]float64 `json:"mean_a"`
	MeanB   [3]float64 `json:"mean_b"`
	Diff    [3]float64 `json:"mean_diff"`
	DeltaE  float64    `json:"delta_e76"`
	MaxDiff int        `json:"max_diff"`
}

func compareFiles(pathA, pathB string) (*CompareResult, error) {
	a, err := imageio.Load(pathA)
	if err != nil {
		return nil, err
	}
	b, err := imageio.Load(pathB)
	if err != nil {
		return nil, err
	}
	if a.W != b.W || a.H != b.H {
		return nil, &cliError{Code: "size_mismatch", Message: fmt.Sprintf("size mismatch: %dx%d vs %dx%d", a.W, a.H, b.W, b.H),
			Hint: "compare needs images of the same size; render both with the same --resize", exit: exitInvalid}
	}
	var absSum, de float64
	maxDiff := 0
	var meanA, meanB [3]float64
	n := a.W * a.H
	for i := 0; i < n; i++ {
		var la, lb [3]float64
		for c := 0; c < 3; c++ {
			va := float64(a.Pix[3*i+c])
			vb := float64(b.Pix[3*i+c])
			ga, gb := colour.LinearToSRGB(va), colour.LinearToSRGB(vb)
			absSum += math.Abs(ga - gb)
			if d := int(math.Abs(math.Round(ga*255) - math.Round(gb*255))); d > maxDiff {
				maxDiff = d
			}
			meanA[c] += ga
			meanB[c] += gb
			la[c], lb[c] = va, vb
		}
		l1, a1, b1 := colour.LinearToLab(la[0], la[1], la[2])
		l2, a2, b2 := colour.LinearToLab(lb[0], lb[1], lb[2])
		de += colour.DeltaE76(l1, a1, b1, l2, a2, b2)
	}
	r := &CompareResult{A: pathA, B: pathB, Width: a.W, Height: a.H, MaxDiff: maxDiff,
		MAE: round4(100 * absSum / float64(3*n)), DeltaE: round4(de / float64(n))}
	for c := range meanA {
		r.MeanA[c] = round4(meanA[c] * 255 / float64(n))
		r.MeanB[c] = round4(meanB[c] * 255 / float64(n))
		r.Diff[c] = round4(r.MeanB[c] - r.MeanA[c])
	}
	return r, nil
}

func round4(v float64) float64 { return math.Round(v*1e4) / 1e4 }

func cmdCompare(e *env, args []string) error {
	p, err := newFlags().parse(args)
	if err != nil {
		return err
	}
	if len(p.pos) != 2 {
		return usageErr("compare: give two files")
	}
	r, err := compareFiles(p.pos[0], p.pos[1])
	if err != nil {
		return err
	}
	return e.emit(r, func(w io.Writer) {
		fmt.Fprintf(w, "MAE %.2f%%  meanA %.1f,%.1f,%.1f  meanB %.1f,%.1f,%.1f  diff %+.1f,%+.1f,%+.1f  dE76 %.2f  max %d\n",
			r.MAE, r.MeanA[0], r.MeanA[1], r.MeanA[2], r.MeanB[0], r.MeanB[1], r.MeanB[2],
			r.Diff[0], r.Diff[1], r.Diff[2], r.DeltaE, r.MaxDiff)
	})
}
