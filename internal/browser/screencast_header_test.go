package browser

import (
	"math"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/kinginu/mado/internal/proto"
)

// A page controls its URL: whatever it is, the frame header stays encodable, so the
// person's view never freezes while the page and the model go on.
func TestCapURLKeepsHeaderEncodable(t *testing.T) {
	long := "https://example.com/?" + strings.Repeat("a", 5000)
	cases := map[string]string{
		"ampersands": "https://example.com/?" + strings.Repeat("&", 600),
		"angles":     "https://example.com/" + strings.Repeat("<>", 400),
		"quotes":     "https://example.com/" + strings.Repeat(`"\`, 400),
		"controls":   "https://example.com/" + strings.Repeat("\x01\x7f", 400),
		"invalid":    "https://example.com/" + strings.Repeat("\xff\xfe", 400),
		"separators": "https://example.com/" + strings.Repeat("  ", 300),
		"cjk":        "https://例え.jp/" + strings.Repeat("日本語", 400),
		"emoji":      "https://example.com/" + strings.Repeat("😀", 400),
		"long":       long,
	}
	for name, u := range cases {
		h := proto.MediaHeader{BrowserSessionID: strings.Repeat("b", 64), Seq: math.MaxInt64, Width: 1 << 30, Height: 1 << 30,
			DeviceWidth: -math.MaxFloat64, DeviceHeight: math.MaxFloat64, OffsetTop: -math.SmallestNonzeroFloat64,
			PageScale: math.MaxFloat64, ScrollX: -math.MaxFloat64, ScrollY: math.MaxFloat64, TS: math.MinInt64,
			DPR: math.MaxFloat64, URL: capURL(u)}
		if _, err := proto.EncodeMedia(1, h, []byte{1}); err != nil {
			t.Errorf("%s: %v (url %d bytes)", name, err, len(h.URL))
		}
		if !utf8.ValidString(h.URL) {
			t.Errorf("%s: invalid UTF-8 kept", name)
		}
		if !strings.HasPrefix(u, "https://") || len(h.URL) < 20 {
			t.Errorf("%s: %q", name, h.URL)
		}
	}
	if got := capURL("https://example.com/a?b=1&c=2"); got != "https://example.com/a?b=1&c=2" {
		t.Fatalf("a short URL changed: %q", got)
	}
}

// The encoder never fails on the URL: it drops it rather than the frame.
func TestEncodeMediaDropsAnOversizedURL(t *testing.T) {
	h := proto.MediaHeader{BrowserSessionID: "b", URL: strings.Repeat("&", 2000)}
	b, err := proto.EncodeMedia(1, h, []byte{1})
	if err != nil {
		t.Fatal(err)
	}
	_, got, _, err := proto.DecodeMedia(b)
	if err != nil || got.URL != "" || got.BrowserSessionID != "b" {
		t.Fatalf("%+v %v", got, err)
	}
}
