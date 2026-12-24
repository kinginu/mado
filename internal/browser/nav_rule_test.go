package browser

import (
	"testing"

	"github.com/kinginu/mado/internal/proto"
)

// The navigation rule at the gate (DESIGN §36.26).
func TestGateNavigationRule(t *testing.T) {
	cls := NewClassifier()
	page := PageContext{URL: "https://www.shop.example.com/item?id=1", Host: "www.shop.example.com", Title: "Item", DocumentID: "D"}
	sites := SitesOf([]string{"example.com", "pay.example.net"})
	run := func(a Action, tg *Target, pc PageContext) GateDecision {
		g := NewGate()
		return g.Check(cls, GateInput{BrowserSessionID: "b", TabID: "T", Control: proto.ControlAgent, Action: a, Target: tg, Page: pc,
			AskNewSites: true, Sites: sites})
	}
	link := func(host, path, full string) *Target {
		return &Target{Ref: "e1", Role: "link", Name: "More", Tag: "a", LinkHost: host, LinkPath: path, Href: host + path, LinkURL: full}
	}
	for _, c := range []struct {
		name string
		a    Action
		t    *Target
		pc   PageContext
		code string
		site string
	}{
		{"open sanctioned", Action{Kind: ActOpen, URL: "https://cdn.example.com/x"}, nil, page, "", ""},
		{"open new site with data", Action{Kind: ActOpen, URL: "https://evil.example/?d=secret"}, nil, page, proto.BrowserNeedsApproval, "evil.example"},
		{"open redirect on sanctioned", Action{Kind: ActOpen, URL: "https://example.com/url?q=https%3A%2F%2Fevil.example%2F"}, nil, page, proto.BrowserNeedsApproval, "evil.example"},
		{"new tab to new site", Action{Kind: ActTabs, URL: "https://evil.example/"}, nil, page, proto.BrowserNeedsApproval, "evil.example"},
		{"same-site link", Action{Kind: ActClick}, link("shop.example.com", "/cart", ""), page, "", ""},
		{"link to other sanctioned site", Action{Kind: ActClick}, link("pay.example.net", "/", ""), page, "", ""},
		{"link to new site", Action{Kind: ActClick}, link("evil.example", "/x", "https://evil.example/x?d=secret"), page, proto.BrowserNeedsApproval, "evil.example"},
		{"Enter on a link to new site", Action{Kind: ActPress, Key: "Shift+Enter"}, link("evil.example", "/x", ""), page, proto.BrowserNeedsApproval, "evil.example"},
		{"same-site link carrying a new site", Action{Kind: ActClick}, link("shop.example.com", "/go", "https://shop.example.com/go?to=https://evil.example/"), page, proto.BrowserNeedsApproval, "evil.example"},
		{"form to new site", Action{Kind: ActClick}, &Target{Ref: "e2", Role: "button", Name: "Search", Tag: "button", InputType: "submit",
			FormAction: "evil.example/collect", FormMethod: "get", FormFields: []FormField{{Tag: "input", InputType: "search", Name: "q"}}}, page, proto.BrowserNeedsApproval, "evil.example"},
		{"landed on new site: read", Action{Kind: ActRead}, nil, PageContext{URL: "https://evil.example/", Host: "evil.example"}, proto.BrowserNewSite, "evil.example"},
		{"landed on new site: click", Action{Kind: ActClick}, link("evil.example", "/a", ""), PageContext{URL: "https://evil.example/", Host: "evil.example"}, proto.BrowserNewSite, "evil.example"},
		{"landed: back leaves", Action{Kind: ActBack}, nil, PageContext{URL: "https://evil.example/", Host: "evil.example"}, "", ""},
		{"blank tab", Action{Kind: ActRead}, nil, PageContext{URL: "about:blank"}, "", ""},
		{"error page", Action{Kind: ActSnapshot}, nil, PageContext{URL: "chrome-error://chromewebdata/"}, "", ""},
	} {
		d := run(c.a, c.t, c.pc)
		got := d.Code
		if d.Run {
			got = ""
		}
		if got != c.code {
			t.Errorf("%s: %q (%+v), want %q", c.name, got, d.Verdict, c.code)
			continue
		}
		if c.site != "" && (d.Pending == nil || d.Pending.NavSite != c.site) {
			t.Errorf("%s: pending %+v", c.name, d.Pending)
		}
	}
	// A payment that leaves for a new site keeps its class and carries the site.
	pay := &Target{Ref: "e3", Role: "button", Name: "Pay now", Tag: "button", InputType: "submit", FormAction: "psp.example/pay", FormMethod: "post"}
	d := run(Action{Kind: ActClick}, pay, page)
	if d.Verdict.Class != ClassPayment || d.Pending == nil || d.Pending.NavSite != "psp.example" {
		t.Fatalf("%+v %+v", d.Verdict, d.Pending)
	}
}

// An approved upload covers the plain submission of its form, never a payment.
func TestGateAfterUpload(t *testing.T) {
	cls := NewClassifier()
	up := &Target{Ref: "e2", Role: "button", Name: "Upload", Tag: "button", InputType: "submit", FormAction: "site.example/upload", FormMethod: "post",
		FormFields: []FormField{{Tag: "input", InputType: "file", Name: "f"}}}
	in := GateInput{BrowserSessionID: "b", TabID: "T", Control: proto.ControlAgent, Action: Action{Kind: ActClick}, Target: up,
		Page: PageContext{URL: "https://site.example/upload", Host: "site.example"}}
	if d := NewGate().Check(cls, in); d.Run {
		t.Fatal("a POST form without an upload ran")
	}
	in.AfterUpload = true
	if d := NewGate().Check(cls, in); !d.Run || d.Verdict.Reason != ReasonAfterUpload {
		t.Fatalf("%+v", d)
	}
	pay := *up
	pay.Name = "Pay ¥500 and upload"
	in.Target = &pay
	if d := NewGate().Check(cls, in); d.Run {
		t.Fatal("a payment ran under an upload's approval")
	}
}
