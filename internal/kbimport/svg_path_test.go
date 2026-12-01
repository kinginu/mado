package kbimport

import (
	"math"
	"math/rand"
	"strconv"
	"strings"
	"testing"
)

// absPoints evaluates path data to its absolute points (endpoints and control points).
func absPoints(t *testing.T, d string) [][2]float64 {
	t.Helper()
	var out [][2]float64
	var cx, cy, sx, sy float64
	var cmd byte
	i := 0
	skip := func() {
		for i < len(d) && (d[i] == ' ' || d[i] == ',') {
			i++
		}
	}
	next := func() float64 {
		skip()
		j := numEnd(d, i)
		if j == i {
			t.Fatalf("no number at %d in %q", i, d)
		}
		f, _ := strconv.ParseFloat(d[i:j], 64)
		i = j
		return f
	}
	for {
		skip()
		if i >= len(d) {
			break
		}
		if c := d[i]; strings.IndexByte("MmLlHhVvCcQqZz", c) >= 0 {
			cmd = c
			i++
		} else if cmd == 'M' {
			cmd = 'L'
		} else if cmd == 'm' {
			cmd = 'l'
		}
		rel := cmd >= 'a'
		pt := func() {
			x, y := next(), next()
			if rel {
				x, y = x+cx, y+cy
			}
			out = append(out, [2]float64{x, y})
		}
		switch cmd | 0x20 {
		case 'z':
			cx, cy = sx, sy
			out = append(out, [2]float64{cx, cy})
			continue
		case 'm', 'l':
			pt()
		case 'h':
			x := next()
			if rel {
				x += cx
			}
			out = append(out, [2]float64{x, cy})
		case 'v':
			y := next()
			if rel {
				y += cy
			}
			out = append(out, [2]float64{cx, y})
		case 'c':
			// control points are relative to the segment's start
			x0, y0 := cx, cy
			for k := 0; k < 3; k++ {
				x, y := next(), next()
				if rel {
					x, y = x+x0, y+y0
				}
				out = append(out, [2]float64{x, y})
			}
		case 'q':
			x0, y0 := cx, cy
			for k := 0; k < 2; k++ {
				x, y := next(), next()
				if rel {
					x, y = x+x0, y+y0
				}
				out = append(out, [2]float64{x, y})
			}
		}
		last := out[len(out)-1]
		cx, cy = last[0], last[1]
		if cmd|0x20 == 'm' {
			sx, sy = cx, cy
		}
	}
	return out
}

func TestShortPath(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	n := func() string { return strconv.FormatFloat((r.Float64()-0.5)*200, 'f', 6, 64) }
	for k := 0; k < 500; k++ {
		var b strings.Builder
		for s := 0; s < 1+r.Intn(3); s++ {
			b.WriteString("M" + n() + " " + n())
			for j := 0; j < 1+r.Intn(8); j++ {
				switch r.Intn(5) {
				case 0:
					b.WriteString("L" + n() + "," + n())
				case 1:
					b.WriteString("H" + n())
				case 2:
					b.WriteString("V" + n())
				case 3:
					b.WriteString("C" + n() + " " + n() + " " + n() + " " + n() + " " + n() + " " + n())
				case 4:
					b.WriteString("Q" + n() + " " + n() + " " + n() + " " + n())
				}
			}
			if r.Intn(2) == 0 {
				b.WriteString("Z")
			}
		}
		src := b.String()
		got := shortPath(src)
		if !strings.HasPrefix(got, "M") || len(got) >= len(src) {
			t.Fatalf("%q -> %q", src, got)
		}
		a, c := absPoints(t, src), absPoints(t, got)
		if len(a) != len(c) {
			t.Fatalf("%d points, want %d: %q -> %q", len(c), len(a), src, got)
		}
		for i := range a {
			for j := 0; j < 2; j++ {
				if math.Abs(math.Round(a[i][j]*100)/100-c[i][j]) > 1e-6 {
					t.Fatalf("point %d: %v, want %v: %q -> %q", i, c[i], a[i], src, got)
				}
			}
		}
	}
	for src, want := range map[string]string{
		"M0.5 0.5L1.25 -0.75H2V3Z": "M.5.5l.75-1.25h.75v3.75z",
		"M1 1L2 2L3 3":             "M1 1l1 1 1 1",
		"M0 0A5 5 0 0 1 10 0":      "M0 0a5 5 0 0 1 10 0",
		"M1 1 2 2":                 "M1 1l1 1",
		"M1 1ZM2 2z":               "M1 1zM2 2z",
	} {
		if got := shortPath(src); got != want {
			t.Errorf("%q -> %q, want %q", src, got, want)
		}
	}
}
