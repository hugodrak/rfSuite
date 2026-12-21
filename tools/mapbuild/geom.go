package main

import "math"

// vertex in level-world units (Web Mercator, world = 2^level * extent).
// H marks the edge that ends at this vertex as hidden: it lies on a tile
// cut, a dataset split seam or a clip boundary and must not be stroked.
type vtx struct {
	X, Y float64
	H    bool
}

func mercX(lon float64, world float64) float64 { return (lon + 180) / 360 * world }

func mercY(lat float64, world float64) float64 {
	lat = math.Max(-85.05, math.Min(85.05, lat))
	r := lat * math.Pi / 180
	return (1 - math.Log(math.Tan(r)+1/math.Cos(r))/math.Pi) / 2 * world
}

// project converts a lon/lat part; seams flags axis-parallel source edges
// (osmdata split polygons are cut along constant lon/lat lines).
func project(part []pt, world float64, seams bool) []vtx {
	out := make([]vtx, len(part))
	for i, p := range part {
		out[i] = vtx{X: mercX(p.X, world), Y: mercY(p.Y, world)}
		if seams && i > 0 && (p.X == part[i-1].X || p.Y == part[i-1].Y) {
			out[i].H = true
		}
	}
	return out
}

// simplify runs Douglas-Peucker with tolerance tol. Vertices where the
// hidden flag changes are always kept so seams stay seams.
func simplify(p []vtx, tol float64) []vtx {
	n := len(p)
	if n < 3 || tol <= 0 {
		return p
	}
	keep := make([]bool, n)
	keep[0], keep[n-1] = true, true
	for i := 1; i < n-1; i++ {
		if p[i].H != p[i+1].H {
			keep[i] = true
		}
	}
	t2 := tol * tol
	type span struct{ a, b int }
	stack := []span{}
	a := 0
	for i := 1; i < n; i++ {
		if keep[i] {
			stack = append(stack, span{a, i})
			a = i
		}
	}
	for len(stack) > 0 {
		s := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if s.b-s.a < 2 {
			continue
		}
		best, bi := -1.0, -1
		for i := s.a + 1; i < s.b; i++ {
			if d := segDist2(p[i], p[s.a], p[s.b]); d > best {
				best, bi = d, i
			}
		}
		if best > t2 {
			keep[bi] = true
			stack = append(stack, span{s.a, bi}, span{bi, s.b})
		}
	}
	out := make([]vtx, 0, n/4+2)
	hid := true
	for i := 0; i < n; i++ {
		if i > 0 {
			hid = hid && p[i].H
		}
		if keep[i] {
			v := p[i]
			if i > 0 {
				v.H = hid
			}
			out = append(out, v)
			hid = true
		}
	}
	return out
}

func segDist2(p, a, b vtx) float64 {
	dx, dy := b.X-a.X, b.Y-a.Y
	l := dx*dx + dy*dy
	if l == 0 {
		dx, dy = p.X-a.X, p.Y-a.Y
		return dx*dx + dy*dy
	}
	t := ((p.X-a.X)*dx + (p.Y-a.Y)*dy) / l
	t = math.Max(0, math.Min(1, t))
	x, y := a.X+t*dx-p.X, a.Y+t*dy-p.Y
	return x*x + y*y
}

func ringArea(p []vtx) float64 {
	s := 0.0
	for i := range p {
		j := (i + 1) % len(p)
		s += p[i].X*p[j].Y - p[j].X*p[i].Y
	}
	return math.Abs(s) / 2
}

func lineLen(p []vtx) float64 {
	s := 0.0
	for i := 1; i < len(p); i++ {
		s += math.Hypot(p[i].X-p[i-1].X, p[i].Y-p[i-1].Y)
	}
	return s
}

type rect struct{ x0, y0, x1, y1 float64 }

// clipRing is Sutherland-Hodgman against r. New edges along the clip
// boundary are hidden; cut edges keep their flag. The ring is treated as
// closed (a repeated closing vertex is harmless).
func clipRing(p []vtx, r rect) []vtx {
	for e := 0; e < 4 && len(p) > 0; e++ {
		in := func(v vtx) bool {
			switch e {
			case 0:
				return v.X >= r.x0
			case 1:
				return v.X <= r.x1
			case 2:
				return v.Y >= r.y0
			}
			return v.Y <= r.y1
		}
		cut := func(a, b vtx) vtx {
			var t float64
			switch e {
			case 0:
				t = (r.x0 - a.X) / (b.X - a.X)
			case 1:
				t = (r.x1 - a.X) / (b.X - a.X)
			case 2:
				t = (r.y0 - a.Y) / (b.Y - a.Y)
			default:
				t = (r.y1 - a.Y) / (b.Y - a.Y)
			}
			v := vtx{X: a.X + t*(b.X-a.X), Y: a.Y + t*(b.Y-a.Y)}
			switch e { // snap exactly onto the boundary
			case 0:
				v.X = r.x0
			case 1:
				v.X = r.x1
			case 2:
				v.Y = r.y0
			default:
				v.Y = r.y1
			}
			return v
		}
		out := make([]vtx, 0, len(p)+4)
		prev := p[len(p)-1]
		for _, cur := range p {
			ci, pi := in(cur), in(prev)
			switch {
			case ci && pi:
				out = append(out, cur)
			case pi && !ci:
				v := cut(prev, cur)
				v.H = cur.H
				out = append(out, v)
			case !pi && ci:
				v := cut(prev, cur)
				v.H = true
				out = append(out, v, cur)
			}
			prev = cur
		}
		p = out
	}
	return p
}

// clipLine clips a polyline to r, returning the visible pieces.
func clipLine(p []vtx, r rect) [][]vtx {
	var out [][]vtx
	var cur []vtx
	flush := func() {
		if len(cur) >= 2 {
			out = append(out, cur)
		}
		cur = nil
	}
	for i := 1; i < len(p); i++ {
		a, b := p[i-1], p[i]
		t0, t1, ok := liangBarsky(a, b, r)
		if !ok {
			flush()
			continue
		}
		pa := lerp(a, b, t0)
		pb := lerp(a, b, t1)
		if len(cur) == 0 || t0 > 0 {
			flush()
			cur = append(cur, pa)
		}
		cur = append(cur, pb)
		if t1 < 1 {
			flush()
		}
	}
	flush()
	return out
}

func lerp(a, b vtx, t float64) vtx {
	if t == 0 {
		return a
	}
	if t == 1 {
		return b
	}
	return vtx{X: a.X + t*(b.X-a.X), Y: a.Y + t*(b.Y-a.Y)}
}

func liangBarsky(a, b vtx, r rect) (float64, float64, bool) {
	t0, t1 := 0.0, 1.0
	dx, dy := b.X-a.X, b.Y-a.Y
	for _, c := range [4][2]float64{{-dx, a.X - r.x0}, {dx, r.x1 - a.X}, {-dy, a.Y - r.y0}, {dy, r.y1 - a.Y}} {
		p, q := c[0], c[1]
		if p == 0 {
			if q < 0 {
				return 0, 0, false
			}
			continue
		}
		t := q / p
		if p < 0 {
			if t > t1 {
				return 0, 0, false
			}
			t0 = math.Max(t0, t)
		} else {
			if t < t0 {
				return 0, 0, false
			}
			t1 = math.Min(t1, t)
		}
	}
	return t0, t1, true
}

// pointInRing: even-odd test in lon/lat.
func pointInRing(x, y float64, ring []pt) bool {
	in := false
	for i, j := 0, len(ring)-1; i < len(ring); j, i = i, i+1 {
		a, b := ring[i], ring[j]
		if (a.Y > y) != (b.Y > y) && x < (b.X-a.X)*(y-a.Y)/(b.Y-a.Y)+a.X {
			in = !in
		}
	}
	return in
}
