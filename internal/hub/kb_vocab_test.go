package hub

import (
	"strings"
	"testing"
)

// Image figures: an <img> names an image attachment of the page; the attachment route
// serves it inline under a sandboxing policy.
func TestKBImageFigure(t *testing.T) {
	x, _ := newPagesHub(t)
	for name, data := range map[string][]byte{"chart.png": testPNG, "notes.pdf": []byte("%PDF-1.4\n%\xe2\xe3\xcf\xd3\n1 0 obj\n<<>>\nendobj\n"), "notes.txt": []byte("plain text\n")} {
		if st, out := x.uploadAttachment(t, "tlb2", name, data); st != 201 {
			t.Fatalf("upload %s %d %v", name, st, out)
		}
	}
	fig := func(name string, version int) map[string]any {
		return map[string]any{"patches": []map[string]any{{"op": "replace", "id": "why", "version": version,
			"html": `<section id="why" data-role="why"><h2>背景</h2><p>本文．</p>
  <figure id="chart"><img src="attachment:` + name + `" alt="棒グラフ" width="320"><figcaption>ヒット率</figcaption><p data-desc>容量とともに上がる．</p></figure>
</section>`}}}
	}
	var res saveRes
	for name, code := range map[string]string{"notes.pdf": "img-type", "notes.txt": "img-type", "nope.png": "img-attachment-unknown"} {
		if st := x.do(t, "PATCH", "/api/kb/pages/tlb2", fig(name, 1), &res); st != 422 || len(res.Problems) == 0 || res.Problems[0].Code != code {
			t.Errorf("%s: %d %+v", name, st, res.Problems)
		}
	}
	if st := x.do(t, "PATCH", "/api/kb/pages/tlb2", fig("chart.png", 1), &res); st != 200 {
		t.Fatalf("image figure %d %+v", st, res)
	}
	if st := x.do(t, "DELETE", "/api/kb/pages/tlb2/attachments/chart.png", nil, nil); st != 409 {
		t.Errorf("delete while shown %d", st)
	}
	var rd struct{ Text string }
	x.getJSON(t, "/api/kb/pages/tlb2/reader?section=why", &rd)
	if !strings.Contains(rd.Text, "[画像: ヒット率] {#chart} 容量とともに上がる．\n（代替テキスト: 棒グラフ／添付: chart.png）") {
		t.Errorf("reader:\n%s", rd.Text)
	}
	for name, want := range map[string][2]string{
		"chart.png": {"image/png", `inline; filename=chart.png`},
		"notes.txt": {"text/plain; charset=utf-8", `attachment; filename=notes.txt`},
		"notes.pdf": {"application/pdf", `inline; filename=notes.pdf`},
	} {
		resp, err := x.c.Get(x.srv.URL + "/api/kb/pages/tlb2/attachments/" + name)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		hd := resp.Header
		if hd.Get("Content-Type") != want[0] || hd.Get("Content-Disposition") != want[1] || hd.Get("X-Content-Type-Options") != "nosniff" ||
			hd.Get("Cross-Origin-Resource-Policy") != "same-origin" {
			t.Errorf("%s: %v", name, hd)
		}
		csp := hd.Get("Content-Security-Policy")
		if name == "notes.pdf" {
			if strings.Contains(csp, "sandbox") || !strings.Contains(csp, "script-src 'self'") {
				t.Errorf("pdf policy %q", csp)
			}
		} else if csp != kbAttachmentCSP {
			t.Errorf("%s policy %q", name, csp)
		}
	}
}
