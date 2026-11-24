package colour

import (
	"errors"
	"sort"
)

// Spline is a natural cubic spline through a set of control points.
type Spline struct {
	x, y, m []float64 // m holds the second derivatives at the knots
}

// NewSpline builds a natural cubic spline (zero curvature at both ends)
// through points given as [x, y] pairs. Points are sorted by x; duplicate
// x values keep the last one.
func NewSpline(points [][2]float64) (*Spline, error) {
	if len(points) < 2 {
		return nil, errors.New("curve needs at least 2 points")
	}
	pts := append([][2]float64(nil), points...)
	sort.SliceStable(pts, func(i, j int) bool { return pts[i][0] < pts[j][0] })
	s := &Spline{}
	for _, p := range pts {
		if n := len(s.x); n > 0 && p[0] == s.x[n-1] {
			s.y[n-1] = p[1]
			continue
		}
		s.x = append(s.x, p[0])
		s.y = append(s.y, p[1])
	}
	n := len(s.x)
	if n < 2 {
		return nil, errors.New("curve needs at least 2 distinct x values")
	}
	// Solve the tridiagonal system for the second derivatives (Thomas algorithm).
	s.m = make([]float64, n)
	c := make([]float64, n)
	d := make([]float64, n)
	for i := 1; i < n-1; i++ {
		h0, h1 := s.x[i]-s.x[i-1], s.x[i+1]-s.x[i]
		diag := 2 * (h0 + h1)
		rhs := 6 * ((s.y[i+1]-s.y[i])/h1 - (s.y[i]-s.y[i-1])/h0)
		diag -= h0 * c[i-1]
		c[i] = h1 / diag
		d[i] = (rhs - h0*d[i-1]) / diag
	}
	for i := n - 2; i >= 1; i-- {
		s.m[i] = d[i] - c[i]*s.m[i+1]
	}
	return s, nil
}

// Eval returns the spline value at x; outside the knot range the end
// values are held constant.
func (s *Spline) Eval(x float64) float64 {
	n := len(s.x)
	if x <= s.x[0] {
		return s.y[0]
	}
	if x >= s.x[n-1] {
		return s.y[n-1]
	}
	i := sort.SearchFloat64s(s.x, x) - 1
	h := s.x[i+1] - s.x[i]
	a := (s.x[i+1] - x) / h
	b := (x - s.x[i]) / h
	return a*s.y[i] + b*s.y[i+1] + ((a*a*a-a)*s.m[i]+(b*b*b-b)*s.m[i+1])*h*h/6
}
