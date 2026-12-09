package pmtiles

import (
	"fmt"
	"math"
)

// maxZoom is the deepest zoom whose tile ids fit in a uint64.
const maxZoom = 31

// maxLat is the latitude where Web Mercator tiles end.
const maxLat = 85.0511287798066

// zoomBase is the id of tile z/0/0: the count of tiles in all shallower zooms.
func zoomBase(z uint8) uint64 {
	return ((uint64(1) << (2 * uint64(z))) - 1) / 3
}

// ZxyToID returns the Hilbert tile id of z/x/y. It panics on z > 31 or x, y >= 2^z.
func ZxyToID(z uint8, x, y uint32) uint64 {
	if z > maxZoom || uint64(x) >= 1<<z || uint64(y) >= 1<<z {
		panic(fmt.Sprintf("pmtiles: tile %d/%d/%d out of range", z, x, y))
	}
	return zoomBase(z) + hilbertD(z, uint64(x), uint64(y))
}

// hilbertD is the position of x,y on the Hilbert curve filling a 2^z square.
func hilbertD(z uint8, x, y uint64) uint64 {
	n := uint64(1) << z
	var d uint64
	for s := n >> 1; s > 0; s >>= 1 {
		var rx, ry uint64
		if x&s != 0 {
			rx = 1
		}
		if y&s != 0 {
			ry = 1
		}
		d += s * s * ((3 * rx) ^ ry)
		x, y = hilbertRot(n, x, y, rx, ry)
	}
	return d
}

func hilbertRot(n, x, y, rx, ry uint64) (uint64, uint64) {
	if ry == 0 {
		if rx == 1 {
			x = n - 1 - x
			y = n - 1 - y
		}
		x, y = y, x
	}
	return x, y
}

// IDToZxy is the inverse of ZxyToID. It panics on ids beyond zoom 31.
func IDToZxy(id uint64) (z uint8, x, y uint32) {
	for z = 0; z <= maxZoom; z++ {
		if z == maxZoom || id < zoomBase(z+1) {
			break
		}
	}
	d := id - zoomBase(z)
	if d >= uint64(1)<<(2*uint64(z)) {
		panic(fmt.Sprintf("pmtiles: tile id %d out of range", id))
	}
	n := uint64(1) << z
	var tx, ty uint64
	for s := uint64(1); s < n; s <<= 1 {
		rx := 1 & (d / 2)
		ry := 1 & (d ^ rx)
		tx, ty = hilbertRot(s, tx, ty, rx, ry)
		tx += s * rx
		ty += s * ry
		d /= 4
	}
	return z, uint32(tx), uint32(ty)
}

// TileBounds returns the [minLon, minLat, maxLon, maxLat] of tile z/x/y.
func TileBounds(z uint8, x, y uint32) [4]float64 {
	n := float64(uint64(1) << z)
	lon := func(x float64) float64 { return x/n*360 - 180 }
	lat := func(y float64) float64 { return math.Atan(math.Sinh(math.Pi*(1-2*y/n))) * 180 / math.Pi }
	return [4]float64{lon(float64(x)), lat(float64(y) + 1), lon(float64(x) + 1), lat(float64(y))}
}

// intersects reports whether two [minLon, minLat, maxLon, maxLat] rectangles share
// area; touching edges do not count, so a neighbour tile is not pulled in.
func intersects(a, b [4]float64) bool {
	return a[0] < b[2] && a[2] > b[0] && a[1] < b[3] && a[3] > b[1]
}

// tileRect is the inclusive x/y range of the tiles at zoom z sharing area with bbox.
func tileRect(bbox [4]float64, z uint8) (x0, y0, x1, y1 uint32) {
	n := float64(uint64(1) << z)
	fx := func(lon float64) float64 { return (lon + 180) / 360 * n }
	fy := func(lat float64) float64 {
		lat = math.Max(-maxLat, math.Min(maxLat, lat)) * math.Pi / 180
		return (1 - math.Log(math.Tan(lat)+1/math.Cos(lat))/math.Pi) / 2 * n
	}
	clamp := func(v float64) uint32 {
		return uint32(math.Max(0, math.Min(n-1, v)))
	}
	// Floor of the low edge and ceil-1 of the high edge drop tiles that only touch.
	x0 = clamp(math.Floor(fx(bbox[0])))
	x1 = clamp(math.Ceil(fx(bbox[2])) - 1)
	y0 = clamp(math.Floor(fy(bbox[3])))
	y1 = clamp(math.Ceil(fy(bbox[1])) - 1)
	x1 = max(x1, x0)
	y1 = max(y1, y0)
	return
}
