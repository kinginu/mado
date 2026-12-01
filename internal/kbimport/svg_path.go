package kbimport

import (
	"math"
	"strconv"
	"strings"
)

// shortPath rewrites path data compactly: coordinates rounded to hundredths in absolute
// space, then written relative (lower-case commands) except each subpath's moveto, which
// stays absolute so splitPath can cut there. Rounding happens before the differences, so
// no error accumulates. Data it cannot parse is only rounded.
func shortPath(d string) string {
	if out, ok := relPath(d); ok {
		return out
	}
	return compactPath(roundPath(d, 1))
}

// argCount is the number of arguments per segment of each command.
var argCount = map[byte]int{'m': 2, 'l': 2, 'h': 1, 'v': 1, 'c': 6, 's': 4, 'q': 4, 't': 2, 'a': 7, 'z': 0}

func relPath(d string) (string, bool) {
	type tok struct {
		cmd byte
		num float64
	}
	var toks []tok
	for i := 0; i < len(d); {
		c := d[i]
		switch {
		case c == ' ' || c == ',' || c == '\t' || c == '\n' || c == '\r':
			i++
		case strings.IndexByte("MmLlHhVvCcSsQqTtAaZz", c) >= 0:
			toks = append(toks, tok{cmd: c})
			i++
		default:
			j := numEnd(d, i)
			if j == i {
				return "", false
			}
			f, err := strconv.ParseFloat(d[i:j], 64)
			if err != nil || math.IsInf(f, 0) || math.Abs(f) > 1e9 {
				return "", false
			}
			toks = append(toks, tok{num: f})
			i = j
		}
	}
	w := &pathWriter{}
	var cx, cy, sx, sy int64 // current point and subpath start, in hundredths
	h := func(f float64) int64 { return int64(math.Round(f * 100)) }
	for i := 0; i < len(toks); {
		if toks[i].cmd == 0 {
			return "", false
		}
		cmd := toks[i].cmd
		i++
		lc := cmd | 0x20
		rel := cmd == lc
		n := argCount[lc]
		first := true
		for first || n > 0 && i < len(toks) && toks[i].cmd == 0 {
			first = false
			if n > 0 && (i+n > len(toks)) {
				return "", false
			}
			args := make([]float64, n)
			for k := 0; k < n; k++ {
				if toks[i+k].cmd != 0 {
					return "", false
				}
				args[k] = toks[i+k].num
			}
			i += n
			// absolute coordinates of a point argument pair
			pt := func(x, y float64) (int64, int64) {
				if rel {
					return cx + h(x), cy + h(y)
				}
				return h(x), h(y)
			}
			switch lc {
			case 'z':
				w.cmd('z')
				cx, cy = sx, sy
			case 'm':
				x, y := pt(args[0], args[1])
				w.cmd('M')
				w.num(x)
				w.num(y)
				cx, cy, sx, sy = x, y, x, y
				lc = 'l' // implicit lineto after moveto
				n = 2
			case 'l', 't':
				x, y := pt(args[0], args[1])
				w.cmd(lc)
				w.num(x - cx)
				w.num(y - cy)
				cx, cy = x, y
			case 'h':
				x := h(args[0])
				if rel {
					x += cx
				}
				w.cmd('h')
				w.num(x - cx)
				cx = x
			case 'v':
				y := h(args[0])
				if rel {
					y += cy
				}
				w.cmd('v')
				w.num(y - cy)
				cy = y
			case 'c', 's', 'q':
				w.cmd(lc)
				var x, y int64
				for k := 0; k+1 < n; k += 2 {
					x, y = pt(args[k], args[k+1])
					w.num(x - cx)
					w.num(y - cy)
				}
				cx, cy = x, y
			case 'a':
				x, y := pt(args[5], args[6])
				if args[3] != 0 && args[3] != 1 || args[4] != 0 && args[4] != 1 {
					return "", false
				}
				w.cmd('a')
				w.num(h(args[0]))
				w.num(h(args[1]))
				w.num(h(args[2]))
				w.flag(args[3])
				w.flag(args[4])
				w.num(x - cx)
				w.num(y - cy)
				cx, cy = x, y
			}
		}
	}
	return w.b.String(), true
}

// numEnd is the end of the number starting at i ([sign] digits [. digits] [e[sign]digits]).
func numEnd(d string, i int) int {
	j := i
	if j < len(d) && (d[j] == '-' || d[j] == '+') {
		j++
	}
	digits := false
	for j < len(d) && d[j] >= '0' && d[j] <= '9' {
		j++
		digits = true
	}
	if j < len(d) && d[j] == '.' {
		j++
		for j < len(d) && d[j] >= '0' && d[j] <= '9' {
			j++
			digits = true
		}
	}
	if !digits {
		return i
	}
	if j < len(d) && (d[j] == 'e' || d[j] == 'E') {
		k := j + 1
		if k < len(d) && (d[k] == '-' || d[k] == '+') {
			k++
		}
		if k < len(d) && d[k] >= '0' && d[k] <= '9' {
			for k < len(d) && d[k] >= '0' && d[k] <= '9' {
				k++
			}
			j = k
		}
	}
	return j
}

// pathWriter writes commands and numbers with the fewest separators: a command letter
// is repeated only when it changes, and a space only where the next number would
// otherwise merge with the previous one.
type pathWriter struct {
	b       strings.Builder
	last    byte // the last command written
	prevDot bool // the previous number has a decimal point
	prevNum bool
}

func (w *pathWriter) cmd(c byte) {
	if c == 'z' || c == 'M' || c != w.last {
		w.b.WriteByte(c)
		w.last = c
		w.prevNum = false
		return
	}
	// the same command again: its arguments simply continue
}

func (w *pathWriter) num(v int64) {
	s := hundredths(v)
	if w.prevNum {
		switch {
		case s[0] == '-':
		case s[0] == '.' && w.prevDot:
		default:
			w.b.WriteByte(' ')
		}
	}
	w.b.WriteString(s)
	w.prevNum = true
	w.prevDot = strings.IndexByte(s, '.') >= 0
}

func (w *pathWriter) flag(f float64) {
	if w.prevNum {
		w.b.WriteByte(' ')
	}
	if f != 0 {
		w.b.WriteByte('1')
	} else {
		w.b.WriteByte('0')
	}
	w.prevNum, w.prevDot = true, false
}

// hundredths formats v/100 without a leading zero or trailing zeros (-0.5 as -.5).
func hundredths(v int64) string {
	neg := v < 0
	if neg {
		v = -v
	}
	ip, fp := v/100, v%100
	s := ""
	if ip != 0 || fp == 0 {
		s = strconv.FormatInt(ip, 10)
	}
	if fp != 0 {
		f := strconv.FormatInt(fp+100, 10)[1:]
		s += "." + strings.TrimRight(f, "0")
	}
	if neg && s != "0" {
		s = "-" + s
	}
	return s
}
