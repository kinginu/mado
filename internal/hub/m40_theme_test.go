package hub

import (
	"fmt"
	"math"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// M40: the colour theme setting and the contrast of the theme's main text pairs (DESIGN §40).

func TestThemeSetting(t *testing.T) {
	x := newChatHub(t)
	var me map[string]any
	x.do(t, "GET", "/api/me", nil, &me)
	if me["theme"] != "" {
		t.Fatalf("theme before any setting: %v", me["theme"])
	}
	if st := x.do(t, "PATCH", "/api/me", map[string]any{"theme": "sepia"}, nil); st != 400 {
		t.Fatalf("unknown theme: %d", st)
	}
	for _, v := range uiThemes {
		var got map[string]any
		if st := x.do(t, "PATCH", "/api/me", map[string]any{"theme": v}, &got); st != 200 || got["theme"] != v {
			t.Fatalf("set %s: %d %v", v, st, got)
		}
		x.do(t, "GET", "/api/me", nil, &me)
		if me["theme"] != v {
			t.Fatalf("GET /api/me after %s: %v", v, me["theme"])
		}
	}
}

// themeVars reads the custom properties of one rule of app.css.
func themeVars(t *testing.T, css, selector string) map[string]string {
	t.Helper()
	i := strings.Index(css, selector+" {")
	if i < 0 {
		t.Fatalf("no %s rule", selector)
	}
	body := css[i : i+strings.Index(css[i:], "\n}")]
	out := map[string]string{}
	for _, m := range regexp.MustCompile(`(--[a-z-]+): (#[0-9a-f]{6});`).FindAllStringSubmatch(body, -1) {
		out[m[1]] = m[2]
	}
	return out
}

func luminance(hex string) float64 {
	var c [3]float64
	for i := range c {
		v, _ := strconv.ParseUint(hex[1+2*i:3+2*i], 16, 8)
		s := float64(v) / 255
		if s <= 0.04045 {
			c[i] = s / 12.92
		} else {
			c[i] = math.Pow((s+0.055)/1.055, 2.4)
		}
	}
	return 0.2126*c[0] + 0.7152*c[1] + 0.0722*c[2]
}

func contrast(a, b string) float64 {
	la, lb := luminance(a), luminance(b)
	return (max(la, lb) + 0.05) / (min(la, lb) + 0.05)
}

// TestThemeContrast: text on every background and the accent on the page reach 4.5:1 in
// both themes. -v prints the table.
func TestThemeContrast(t *testing.T) {
	b, err := os.ReadFile("ui/app.css")
	if err != nil {
		t.Fatal(err)
	}
	light := themeVars(t, string(b), ":root")
	dark := themeVars(t, string(b), `:root[data-theme="dark"]`)
	pairs := [][2]string{
		{"--fg", "--bg"}, {"--fg", "--bg-side"}, {"--fg", "--bg-elev"}, {"--fg", "--bg-soft"}, {"--fg", "--bg-user"}, {"--fg", "--code-bg"},
		{"--fg-soft", "--bg"}, {"--muted", "--bg"}, {"--muted", "--bg-side"}, {"--muted", "--code-bg"}, {"--muted", "--bg-soft"},
		{"--accent", "--bg"}, {"--accent", "--bg-side"}, {"--accent", "--accent-soft"}, {"--accent-fg", "--accent"},
		{"--ok", "--bg"}, {"--warn", "--bg"}, {"--err", "--bg"}, {"--err", "--err-soft"}, {"--cred", "--bg"}, {"--cred", "--cred-soft"},
		{"--bg", "--fg"}, {"--bg", "--err"},
	}
	for _, p := range pairs {
		l, d := contrast(light[p[0]], light[p[1]]), contrast(dark[p[0]], dark[p[1]])
		t.Logf("%-12s on %-14s light %5.2f  dark %5.2f", p[0], p[1], l, d)
		for name, v := range map[string]float64{"light": l, "dark": d} {
			if v < 4.5 || math.IsNaN(v) {
				t.Errorf("%s: %s on %s is %s:1", name, p[0], p[1], fmt.Sprintf("%.2f", v))
			}
		}
	}
	if light["--bg"] != "#ffffff" {
		t.Errorf("the light page is %s, want pure white", light["--bg"])
	}
}
