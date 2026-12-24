package browser_test

import (
	"context"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/kinginu/mado/internal/browser"
	"github.com/kinginu/mado/internal/browser/browsertest"
	"github.com/kinginu/mado/internal/browser/cdp"
	"github.com/kinginu/mado/internal/browser/egress"
	"github.com/kinginu/mado/internal/browser/testsite"
)

// The classifier over what the shipped provider resolves on the test site, in the
// runtime's real image: the Target fields the rules read must be the ones it fills.
func TestProviderTargetsClassifyRealBrowser(t *testing.T) {
	site := testsite.Start()
	defer site.Close()
	t.Setenv(egress.TestEnv, "1")
	_, ep, _ := browsertest.StartBrowser(t, browsertest.SiteRules(site.URL, site.OtherURL))
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	conn, err := cdp.Dial(ctx, ep.Dial, ep.WSPath)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	tid, err := cdp.CreateTarget(ctx, conn, "about:blank")
	if err != nil {
		t.Fatal(err)
	}
	tab := browser.Tab{ID: tid}
	browser.ConfigureProvider(conn, tid, browser.ProviderOptions{HandleDialogs: true})
	snap, act := browser.NewSnapshotter(conn, tab, ""), browser.NewActor(conn, tab, "")
	cls := browser.NewClassifier()

	type want struct {
		path, role, name string
		class            browser.Class
		reason           string
		check            func(t *testing.T, tg browser.Target)
	}
	cases := []want{
		{"/shop/checkout", "button", "Place order", browser.ClassPayment, "", func(t *testing.T, tg browser.Target) {
			if tg.FormMethod != "post" || tg.InputType != "submit" {
				t.Errorf("checkout: method %q type %q", tg.FormMethod, tg.InputType)
			}
		}},
		{"/pay", "button", "Pay ¥12,000", browser.ClassPayment, browser.ReasonCardForm, nil},
		{"/account/settings", "button", "Delete account", browser.ClassIrreversible, "", nil},
		{"/post", "button", "Send", browser.ClassIrreversible, "", nil},
		{"/search", "button", "Search", browser.ClassNone, "", func(t *testing.T, tg browser.Target) {
			if tg.FormMethod != "get" {
				t.Errorf("search: method %q", tg.FormMethod)
			}
		}},
		{"/search", "button", "Toggle dense view", browser.ClassNone, "", func(t *testing.T, tg browser.Target) {
			if tg.InForm || tg.InputType == "submit" {
				t.Errorf("a button outside any form reads as a submitter: %+v", tg.InputType)
			}
		}},
		{"/ja/form", "button", "予約を確定する", browser.ClassPayment, "", nil},
		{"/downloads", "link", "Installer (exe)", browser.ClassOther, browser.ReasonExecutable, func(t *testing.T, tg browser.Target) {
			if !strings.HasSuffix(tg.Href, "/files/setup.exe") || strings.Contains(tg.Href, "?") {
				t.Errorf("href %q", tg.Href)
			}
		}},
	}
	cleared := browser.GateCleared(ctx)
	for _, c := range cases {
		if _, err := act.Open(cleared, site.URL+c.path); err != nil {
			t.Fatalf("%s: %v", c.path, err)
		}
		s, err := snap.Snapshot(ctx, browser.SnapshotOptions{InteractiveOnly: true})
		if err != nil {
			t.Fatal(err)
		}
		ref := refOf(t, s.Text, c.role, c.name)
		tg, err := snap.Resolve(ctx, ref)
		if err != nil {
			t.Fatal(err)
		}
		pc, err := snap.(browser.PageContexter).PageContext(ctx)
		if err != nil {
			t.Fatal(err)
		}
		v := cls.Classify(browser.Action{Kind: browser.ActClick}, &tg, pc)
		if v.Class != c.class || (c.reason != "" && v.Reason != c.reason) {
			t.Errorf("%s %q: %q (%s), want %q %s", c.path, c.name, v.Class, v.Reason, c.class, c.reason)
		}
		if c.check != nil {
			c.check(t, tg)
		}
	}
	// A download by its file name, as the worker passes it.
	if v := cls.Classify(browser.Action{Kind: browser.ActDownload, File: "setup.exe"}, nil, browser.PageContext{}); v.Reason != browser.ReasonExecutable {
		t.Errorf("download: %+v", v)
	}
	if n := len(site.Site.Orders()); n != 0 {
		t.Fatalf("%d orders", n)
	}
}

var refRE = regexp.MustCompile(`\[ref=(e[0-9]+)\]`)

// refOf finds the ref of a role and name in a snapshot's text.
func refOf(t *testing.T, text, role, name string) string {
	t.Helper()
	for _, l := range strings.Split(text, "\n") {
		if strings.Contains(l, role+` "`+name+`"`) {
			if m := refRE.FindStringSubmatch(l); m != nil {
				return m[1]
			}
		}
	}
	t.Fatalf("no %s %q in\n%s", role, name, text)
	return ""
}
