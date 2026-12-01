//go:build ignore

// pwaicons_gen draws the web app icons in ui/icons (DESIGN §29.9): a window, the
// meaning of mado, in the accent colour. Run `go run pwaicons_gen.go` here.
package main

import (
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
)

var (
	accent = color.NRGBA{0xc6, 0x61, 0x3f, 0xff}
	cream  = color.NRGBA{0xfa, 0xf9, 0xf5, 0xff}
)

// rrect is the signed distance to a rounded rectangle centred at (cx, cy).
func rrect(x, y, cx, cy, hw, hh, r float64) float64 {
	dx, dy := math.Abs(x-cx)-hw+r, math.Abs(y-cy)-hh+r
	out := math.Hypot(math.Max(dx, 0), math.Max(dy, 0))
	return out + math.Min(math.Max(dx, dy), 0) - r
}

// cover reports how a unit point (0..1) is painted: 0 empty, 1 background, 2 glyph.
func cover(x, y float64, rounded bool) int {
	bgR := 0.0
	if rounded {
		bgR = 0.22
	}
	if rrect(x, y, .5, .5, .5, .5, bgR) > 0 {
		return 0
	}
	// The window: a frame, a vertical and a horizontal bar.
	const half, stroke = 0.25, 0.05
	f := rrect(x, y, .5, .5, half, half, 0.05)
	if f <= 0 && f > -stroke {
		return 2
	}
	if f <= 0 && (math.Abs(x-.5) < stroke/2 || math.Abs(y-.5) < stroke/2) {
		return 2
	}
	return 1
}

func draw(size int, rounded bool) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	const ss = 4
	for py := 0; py < size; py++ {
		for px := 0; px < size; px++ {
			var bg, fg int
			for sy := 0; sy < ss; sy++ {
				for sx := 0; sx < ss; sx++ {
					x := (float64(px) + (float64(sx)+.5)/ss) / float64(size)
					y := (float64(py) + (float64(sy)+.5)/ss) / float64(size)
					switch cover(x, y, rounded) {
					case 1:
						bg++
					case 2:
						fg++
					}
				}
			}
			n := float64(bg + fg)
			if n == 0 {
				continue
			}
			t := float64(fg) / n
			mix := func(a, b uint8) uint8 { return uint8(math.Round(float64(a)*(1-t) + float64(b)*t)) }
			img.SetNRGBA(px, py, color.NRGBA{mix(accent.R, cream.R), mix(accent.G, cream.G), mix(accent.B, cream.B),
				uint8(math.Round(255 * n / ss / ss))})
		}
	}
	return img
}

func write(name string, img image.Image) {
	f, err := os.Create("ui/icons/" + name)
	if err != nil {
		panic(err)
	}
	defer f.Close()
	if err := png.Encode(f, img); err != nil {
		panic(err)
	}
}

func main() {
	write("icon-192.png", draw(192, true))
	write("icon-512.png", draw(512, true))
	write("maskable-512.png", draw(512, false)) // full bleed: the platform applies its mask
	write("apple-touch-icon.png", draw(180, false))
	svg := fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 100 100">`+
		`<rect width="100" height="100" rx="22" fill="#c6613f"/>`+
		`<g fill="none" stroke="#faf9f5" stroke-width="5">`+
		`<rect x="27.5" y="27.5" width="45" height="45" rx="2.5"/><path d="M50 25v50M25 50h50"/></g></svg>%s`, "\n")
	if err := os.WriteFile("ui/icons/icon.svg", []byte(svg), 0o644); err != nil {
		panic(err)
	}
}
