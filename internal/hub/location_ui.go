package hub

import (
	"fmt"
	"net/http"
	"strings"

	"rsc.io/qr"
)

// Hub pieces of the location pages (DESIGN §30.12): the map settings the day page reads
// and the QR code of a device's setup link.

func init() {
	shellRoutes = append(shellRoutes, "GET /location")
}

// mapView is the "map" of GET /api/loc/status and /api/tiles/status: the vector
// basemap when the tiles directory holds one, else the raster proxy; nil when neither.
func (h *Hub) mapView() map[string]any {
	if v := h.vectorMapView(); v != nil {
		return v
	}
	if h.loc == nil || h.loc.tiles == nil {
		return nil
	}
	tc := h.loc.tiles
	return map[string]any{"kind": "raster", "tiles": "/api/loc/tiles/{z}/{x}/{y}.png", "max_zoom": tc.cfg.MaxZoom,
		"attribution": tc.cfg.Attribution, "tile_size": 256}
}

const maxQRText = 2048

// apiLocQR is POST /api/loc/qr {"text"}: the text as a QR code in SVG. It is a POST
// so a setup link, which holds a device token, stays out of URLs and logs.
func (h *Hub) apiLocQR(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	var in struct {
		Text string `json:"text"`
	}
	if !decodeBody(w, r, &in) {
		return
	}
	if in.Text == "" || len(in.Text) > maxQRText {
		apiError(w, http.StatusBadRequest, fmt.Sprintf("text: 1..%d bytes", maxQRText))
		return
	}
	svg, err := qrSVG(in.Text)
	if err != nil {
		apiError(w, http.StatusBadRequest, err.Error())
		return
	}
	w.Header().Set("Content-Type", "image/svg+xml")
	w.Header().Set("Cache-Control", "no-store")
	w.Write([]byte(svg))
}

// qrSVG draws a QR code as one path of unit squares with a quiet zone of four modules.
func qrSVG(text string) (string, error) {
	c, err := qr.Encode(text, qr.M)
	if err != nil {
		return "", err
	}
	n := c.Size + 8
	var b strings.Builder
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %d %d" shape-rendering="crispEdges">`, n, n)
	fmt.Fprintf(&b, `<rect width="%d" height="%d" fill="#fff"/><path fill="#000" d="`, n, n)
	for y := 0; y < c.Size; y++ {
		for x := 0; x < c.Size; x++ {
			if c.Black(x, y) {
				fmt.Fprintf(&b, "M%d %dh1v1h-1z", x+4, y+4)
			}
		}
	}
	b.WriteString(`"/></svg>`)
	return b.String(), nil
}
