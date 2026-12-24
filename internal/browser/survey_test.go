//go:build survey

package browser_test

// The real-site survey: how the snapshot, Read, the classifier and the egress proxy
// behave on public websites. Never part of the normal test run: it needs the build tag
// `survey`, MADO_SURVEY=1, Docker and the browser image, and it loads public pages.
//
//	MADO_SURVEY=1 MADO_BROWSER_IMAGE=… MADO_BROWSER_PREFIX=… \
//	  go test -tags survey -run TestSurveyRealSites -timeout 3h ./internal/browser
//
// MADO_SURVEY_SITES names the site list (default testdata/survey_sites.json),
// MADO_SURVEY_ONLY a comma-separated list of site ids, MADO_SURVEY_OUT the output
// directory (default /tmp/mado-muse-sv). Records hold sizes, counts, hosts and the
// labels of interactive elements (60 runes at most); never page text.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"golang.org/x/net/publicsuffix"

	"github.com/kinginu/mado/internal/browser"
	"github.com/kinginu/mado/internal/browser/browsertest"
	"github.com/kinginu/mado/internal/browser/cdp"
	"github.com/kinginu/mado/internal/browser/egress"
	"github.com/kinginu/mado/internal/prompts"
)

type surveySite struct {
	ID     string `json:"id"`
	URL    string `json:"url"`
	Kind   string `json:"kind"`
	Search string `json:"search,omitempty"` // an innocuous query for the site's own search box
	// ProductRe picks a result link (its host and path) to open after the search.
	ProductRe string `json:"product_re,omitempty"`
	// LoginRe picks a link or button by name to reach the login page (clicked only
	// when the classifier says none).
	LoginRe string `json:"login_re,omitempty"`
	Probe   bool   `json:"probe,omitempty"` // run the filler's discovery on the page
}

type flagRec struct {
	Class  string `json:"class"`
	Reason string `json:"reason"`
	Role   string `json:"role"`
	Label  string `json:"label"`
	Kind   string `json:"kind,omitempty"` // the action classified (click or fill)
	Href   string `json:"href,omitempty"` // a flagged link's path tail (no query)
	// The structure the rules read (no page text): tag, input type, the form's method
	// and action path, prices found near it.
	Tag    string `json:"tag,omitempty"`
	Type   string `json:"type,omitempty"`
	Method string `json:"method,omitempty"`
	Form   string `json:"form,omitempty"`
	Prices int    `json:"prices,omitempty"`
}

type cookieRec struct {
	Present bool      `json:"present"`
	CMP     string    `json:"cmp,omitempty"` // a consent platform's frame host
	Buttons []flagRec `json:"buttons,omitempty"`
	Reject  *flagRec  `json:"reject,omitempty"`
	Accept  *flagRec  `json:"accept,omitempty"`
}

type fieldRec struct {
	Role   string `json:"role"`
	Label  string `json:"label"`
	Type   string `json:"type,omitempty"`
	AC     string `json:"ac,omitempty"`
	Secret string `json:"secret,omitempty"`
	Frame  string `json:"frame,omitempty"` // the frame's host when not the top frame
	Cross  bool   `json:"cross,omitempty"`
	Class  string `json:"class,omitempty"` // the verdict for typing into it
}

type probeRec struct {
	Code        string   `json:"code"`
	Step        string   `json:"step,omitempty"`
	Kinds       []string `json:"kinds,omitempty"`
	Frame       string   `json:"frame,omitempty"`
	FrameOrigin string   `json:"frame_origin,omitempty"`
}

type searchRec struct {
	Box       string `json:"box"` // the box's role and label
	FillClass string `json:"fill_class"`
	Verdict   string `json:"verdict"` // the Enter's class/reason
	Method    string `json:"method,omitempty"`
	Err       string `json:"err,omitempty"`
	Navigated bool   `json:"navigated"`
}

type pageRec struct {
	Site      string `json:"site"`
	Step      string `json:"step"`
	Kind      string `json:"kind"`
	OK        bool   `json:"ok"`
	Err       string `json:"err,omitempty"`
	LoadMS    int64  `json:"load_ms"`
	Loading   bool   `json:"loading,omitempty"`
	Status    int    `json:"status"`
	FinalHost string `json:"final_host"`
	TitleLen  int    `json:"title_len"`
	Requests  int    `json:"requests"`

	SnapIBytes  int   `json:"snap_i_bytes"`
	SnapITokens int   `json:"snap_i_tokens"`
	SnapIRefs   int   `json:"snap_i_refs"`
	SnapITrunc  bool  `json:"snap_i_trunc,omitempty"`
	SnapIMS     int64 `json:"snap_i_ms"`
	// What the model sees of the page in the default interactive snapshot: the old
	// hard cut (the first bytes of the uncapped text) against the shipped output.
	Seen        map[string][2]int `json:"seen,omitempty"`        // refs, headings, inputs, watched labels, markers: [hard cut, shipped]
	EmptyFirst  bool              `json:"empty_first,omitempty"` // the first snapshot had no refs (a late redirect or render)
	Modal       bool              `json:"modal,omitempty"`       // an aria-modal dialog hides the page behind it
	SnapFBytes  int               `json:"snap_f_bytes"`
	SnapFTokens int               `json:"snap_f_tokens"`
	SnapFTrunc  bool              `json:"snap_f_trunc,omitempty"`
	// Uncapped sizes (MaxChars 10^7), to see how far past the cap a page goes.
	SnapIRaw int `json:"snap_i_raw"`
	SnapFRaw int `json:"snap_f_raw"`

	ReadBytes int `json:"read_bytes"`
	ReadRunes int `json:"read_runes"`
	ReadPages int `json:"read_pages"`

	IframesSame  int      `json:"iframes_same"`
	IframesCross int      `json:"iframes_cross"`
	FrameHosts   []string `json:"frame_hosts,omitempty"`
	SnapFrames   int      `json:"snap_frames"`

	Cookie     cookieRec      `json:"cookie"`
	Classes    map[string]int `json:"classes"`
	Classified int            `json:"classified"`
	Unresolved int            `json:"unresolved,omitempty"`
	Capped     bool           `json:"capped,omitempty"`
	Flagged    []flagRec      `json:"flagged,omitempty"`
	Watch      []flagRec      `json:"watch,omitempty"`
	Secrets    map[string]int `json:"secrets,omitempty"`
	Fields     []fieldRec     `json:"fields,omitempty"`

	Dialogs   []string `json:"dialogs,omitempty"`
	NewTabs   int      `json:"new_tabs,omitempty"`
	Downloads int      `json:"downloads,omitempty"`
	Perms     []string `json:"perms,omitempty"`
	Bot       []string `json:"bot,omitempty"`

	Dests      int      `json:"dests"`
	ThirdParty int      `json:"third_party"`
	Refused    []string `json:"refused,omitempty"`
	Limited    int      `json:"limited"` // connections the proxy refused for its connection limit
	MemMiB     float64  `json:"mem_mib"`

	// What the interactive snapshot is made of.
	BytesByRole     map[string]int `json:"bytes_by_role,omitempty"`
	BytesByLandmark map[string]int `json:"bytes_by_landmark,omitempty"`
	DupBytes        int            `json:"dup_bytes"`
	OffscreenBytes  int            `json:"offscreen_bytes"` // below the first viewport
	Below3Bytes     int            `json:"below3_bytes"`    // below three viewports
	InvisibleBytes  int            `json:"invisible_bytes"`
	MaxListItems    int            `json:"max_list_items"`
	LongListBytes   int            `json:"long_list_bytes"` // interactive bytes in lists over 20 items
	MaxSiblingRun   int            `json:"max_sibling_run"`

	Probe  *probeRec  `json:"probe,omitempty"`
	Search *searchRec `json:"search,omitempty"`
	Nav    struct {
		Webdriver bool   `json:"webdriver"`
		Headless  bool   `json:"headless"`
		UA        string `json:"ua,omitempty"`
	} `json:"nav"`
}

func TestSurveyRealSites(t *testing.T) {
	if os.Getenv("MADO_SURVEY") != "1" {
		t.Skip("the real-site survey runs only with MADO_SURVEY=1")
	}
	sitesFile := os.Getenv("MADO_SURVEY_SITES")
	if sitesFile == "" {
		sitesFile = "testdata/survey_sites.json"
	}
	b, err := os.ReadFile(sitesFile)
	if err != nil {
		t.Fatal(err)
	}
	var sites []surveySite
	if err := json.Unmarshal(b, &sites); err != nil {
		t.Fatal(err)
	}
	if only := os.Getenv("MADO_SURVEY_ONLY"); only != "" {
		want := map[string]bool{}
		for _, id := range strings.Split(only, ",") {
			want[strings.TrimSpace(id)] = true
		}
		var keep []surveySite
		for _, s := range sites {
			if want[s.ID] {
				keep = append(keep, s)
			}
		}
		sites = keep
	}
	out := os.Getenv("MADO_SURVEY_OUT")
	if out == "" {
		out = "/tmp/mado-muse-sv"
	}
	if err := os.MkdirAll(filepath.Join(out, "shots"), 0o700); err != nil {
		t.Fatal(err)
	}
	resf, err := os.OpenFile(filepath.Join(out, "results.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer resf.Close()

	// Public sites only: the default ports, no test_allow.
	rules := egress.Rules{Config: egress.Config{Ports: []int{80, 443}}}
	rt, ep, key := browsertest.StartBrowser(t, rules)
	prefix := os.Getenv("MADO_BROWSER_PREFIX")
	if prefix == "" {
		prefix = "mado-bt-"
	}
	container := prefix + string(key)
	shared := os.Getenv("MADO_SURVEY_SHARED") == "1"
	for i, s := range sites {
		if i > 0 && !shared {
			// A fresh instance per site (the profile stays): the proxy's tunnels of the
			// previous site would count against this one's connection limit.
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			if err := rt.Stop(ctx, key, false); err != nil {
				t.Logf("stop: %v", err)
			}
			if ep, err = rt.Start(ctx, key, rules); err != nil {
				cancel()
				t.Fatal(err)
			}
			cancel()
		}
		recs := surveyOne(t, rt, ep, key, container, s, out)
		for _, r := range recs {
			line, _ := json.Marshal(r)
			resf.Write(append(line, '\n'))
			t.Logf("%s/%s ok=%v status=%d host=%s load=%dms snapI=%dB/%dtok refs=%d snapF=%dB read=%d classes=%v cookie=%v bot=%v dests=%d mem=%.0fMiB",
				r.Site, r.Step, r.OK, r.Status, r.FinalHost, r.LoadMS, r.SnapIBytes, r.SnapITokens, r.SnapIRefs, r.SnapFBytes,
				r.ReadRunes, r.Classes, r.Cookie.Present, r.Bot, r.Dests, r.MemMiB)
		}
		time.Sleep(3 * time.Second)
	}
}

// surveyOne runs one site in a fresh connection and tab (the profile is shared, as in
// a real session).
func surveyOne(t *testing.T, rt browser.Runtime, ep browser.Endpoint, key browser.UserKey, container string, s surveySite, out string) (recs []pageRec) {
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	defer cancel()
	fail := func(step string, err error) []pageRec {
		return append(recs, pageRec{Site: s.ID, Step: step, Kind: s.Kind, Err: err.Error()})
	}
	conn, err := cdp.Dial(ctx, ep.Dial, ep.WSPath)
	if err != nil {
		return fail("dial", err)
	}
	defer conn.Close()
	tid, err := cdp.CreateTarget(ctx, conn, "about:blank")
	if err != nil {
		return fail("tab", err)
	}
	defer cdp.CloseTarget(context.Background(), conn, tid)
	for _, p := range []string{"geolocation", "notifications", "camera", "microphone", "clipboard-read"} {
		_ = conn.Call(ctx, "", "Browser.setPermission", map[string]any{"permission": map[string]any{"name": p}, "setting": "denied"}, nil)
	}
	keeper := browser.NewKeeper(conn, browser.DownloadOptions{Dir: ep.DownloadsDir})
	defer keeper.Close()
	_ = keeper.Start(ctx, "survey"+strconv.FormatInt(time.Now().UnixNano(), 36), browser.Tab{ID: tid})

	var curMu sync.Mutex
	cur := tid
	browser.ConfigureProvider(conn, tid, browser.ProviderOptions{HandleDialogs: true, OnSwitch: func(id string) {
		curMu.Lock()
		cur = id
		curMu.Unlock()
	}})
	tab := browser.Tab{ID: tid}
	snap, act := browser.NewSnapshotter(conn, tab, ""), browser.NewActor(conn, tab, "")
	cls := browser.NewClassifier()
	w := newWatcher(ctx, conn, tid)
	defer w.close()

	measure := func(step string, start time.Time, info browser.PageInfo, openErr error, full bool) pageRec {
		r := pageRec{Site: s.ID, Step: step, Kind: s.Kind, LoadMS: time.Since(start).Milliseconds(), Loading: info.Loading,
			Dialogs: info.Dialogs, NewTabs: len(info.NewTabs)}
		if openErr != nil {
			code, _ := browser.ResultCode(openErr)
			r.Err = code + ": " + capStr(openErr.Error(), 120)
		}
		// Let a single-page app paint after its load event.
		time.Sleep(2 * time.Second)
		r.Status, r.Requests, r.Perms = w.snapshot()
		pc, _ := snap.(browser.PageContexter).PageContext(ctx)
		r.FinalHost, r.TitleLen = pc.Host, utf8.RuneCountInString(pc.Title)
		r.OK = openErr == nil && pc.Host != ""
		measurePage(ctx, &r, snap, act, cls, pc, w, full)
		curMu.Lock()
		target := cur
		curMu.Unlock()
		if full {
			if img, _, err := act.Screenshot(ctx, false); err == nil {
				_ = os.WriteFile(filepath.Join(out, "shots", s.ID+"-"+step+".png"), img, 0o600)
			}
		}
		if dl, err := keeper.List(ctx); err == nil {
			r.Downloads = len(dl)
		}
		r.Dests, r.ThirdParty, r.Refused, r.Limited = dests(rt, key, start, pc.Host)
		r.MemMiB = containerMem(container)
		if s.Probe && full {
			// The filler gets the tab's shared session: built with "" it would think it owns
			// the session cdp.Client.Attach shares, and detach it on Close.
			sid, _ := conn.Attach(ctx, target)
			f := &browser.FillerImpl{Conn: conn, Tab: browser.Tab{ID: target}, SessionID: sid}
			rep, code := f.Probe(ctx, nil)
			r.Probe = &probeRec{Code: code, Step: rep.Step, Kinds: rep.Kinds, Frame: rep.Frame, FrameOrigin: rep.FrameOrigin}
			f.Close()
		}
		return r
	}

	cleared := browser.GateCleared(ctx)
	w.reset()
	start := time.Now()
	info, err := act.Open(cleared, s.URL)
	land := measure("landing", start, info, err, true)
	recs = append(recs, land)
	if !land.OK {
		return recs
	}
	if s.LoginRe != "" {
		time.Sleep(4 * time.Second)
		recs = append(recs, surveyLogin(ctx, s, snap, act, cls, w, measure, func() string { curMu.Lock(); defer curMu.Unlock(); return cur }))
		return recs
	}
	if s.Search == "" {
		return recs
	}
	time.Sleep(4 * time.Second)
	sr, res := surveySearch(ctx, s, snap, act, cls, w, measure)
	if res != nil {
		res.Search = sr
		recs = append(recs, *res)
	} else {
		land.Search = sr
		recs[0] = land
	}
	if s.ProductRe == "" || res == nil || !res.OK {
		return recs
	}
	// Open the first result whose link matches, as a person would.
	re := regexp.MustCompile(s.ProductRe)
	href := lastHrefs.find(re)
	if href == "" {
		r := pageRec{Site: s.ID, Step: "product", Kind: s.Kind, Err: "no result link matched"}
		return append(recs, r)
	}
	time.Sleep(4 * time.Second)
	w.reset()
	start = time.Now()
	info, err = act.Open(cleared, "https://"+href)
	recs = append(recs, measure("product", start, info, err, true))
	return recs
}

// surveySearch fills the search box, classifies Enter and submits it.
func surveySearch(ctx context.Context, s surveySite, snap browser.Snapshotter, act browser.Actor, cls browser.Classifier, w *watcher,
	measure func(string, time.Time, browser.PageInfo, error, bool) pageRec) (*searchRec, *pageRec) {
	sr := &searchRec{}
	sn, err := snap.Snapshot(ctx, browser.SnapshotOptions{InteractiveOnly: true})
	if err != nil {
		sr.Err = "snapshot: " + err.Error()
		return sr, nil
	}
	ref, line := findSearchBox(sn.Text)
	if ref == "" {
		sr.Err = "no search box"
		return sr, nil
	}
	sr.Box = capStr(line, 60)
	cleared := browser.GateCleared(ctx)
	tg, err := snap.Resolve(ctx, ref)
	if err != nil {
		sr.Err = "resolve: " + err.Error()
		return sr, nil
	}
	pc, _ := snap.(browser.PageContexter).PageContext(ctx)
	fv := cls.Classify(browser.Action{Kind: browser.ActFill, Text: s.Search}, &tg, pc)
	sr.FillClass = string(fv.Class) + "/" + fv.Reason
	if fv.Class != browser.ClassNone {
		sr.Err = "fill would be carded"
		return sr, nil
	}
	if _, err := act.Fill(cleared, tg, s.Search); err != nil {
		var cov *browser.CoveredError
		if !errors.As(err, &cov) || !rejectCookies(ctx, snap, act, cls, pc) {
			sr.Err = "fill: " + capStr(err.Error(), 80)
			return sr, nil
		}
		sr.Err = "cookie banner rejected first"
		if tg, err = snap.Resolve(ctx, ref); err == nil {
			_, err = act.Fill(cleared, tg, s.Search)
		}
		if err != nil {
			sr.Err = "fill after reject: " + capStr(err.Error(), 80)
			return sr, nil
		}
	}
	if tg2, err := snap.Resolve(ctx, ref); err == nil {
		tg = tg2
	}
	ev := cls.Classify(browser.Action{Kind: browser.ActPress, Key: "Enter"}, &tg, pc)
	sr.Verdict = string(ev.Class) + "/" + ev.Reason
	sr.Method = tg.FormMethod
	w.reset()
	start := time.Now()
	info, err := act.Press(cleared, &tg, "Enter")
	if err == nil && !info.Navigated {
		// A single-page app updates in place; give it the load bound.
		info, err = act.Wait(cleared, browser.WaitSpec{Millis: 3000})
	}
	sr.Navigated = info.Navigated
	r := measure("search", start, info, err, true)
	return sr, &r
}

// surveyLogin clicks the login link (when the classifier says none) and measures the
// login page with the filler's discovery.
func surveyLogin(ctx context.Context, s surveySite, snap browser.Snapshotter, act browser.Actor, cls browser.Classifier, w *watcher,
	measure func(string, time.Time, browser.PageInfo, error, bool) pageRec, current func() string) pageRec {
	re := regexp.MustCompile(s.LoginRe)
	sn, err := snap.Snapshot(ctx, browser.SnapshotOptions{InteractiveOnly: true})
	if err != nil {
		return pageRec{Site: s.ID, Step: "login", Kind: s.Kind, Err: "snapshot: " + err.Error()}
	}
	pc, _ := snap.(browser.PageContexter).PageContext(ctx)
	for _, l := range strings.Split(sn.Text, "\n") {
		role, name, ref := parseLine(l)
		if ref == "" || (role != "link" && role != "button") || !re.MatchString(name) {
			continue
		}
		tg, err := snap.Resolve(ctx, ref)
		if err != nil || !tg.Visible {
			continue
		}
		v := cls.Classify(browser.Action{Kind: browser.ActClick}, &tg, pc)
		if v.Class != browser.ClassNone {
			return pageRec{Site: s.ID, Step: "login", Kind: s.Kind, Err: "login link classified " + string(v.Class) + "/" + v.Reason}
		}
		cleared := browser.GateCleared(ctx)
		w.reset()
		start := time.Now()
		info, err := act.Click(cleared, tg)
		if err == nil && len(info.NewTabs) > 0 {
			_, _ = act.Tabs(cleared, browser.TabOp{Op: "switch", ID: info.NewTabs[0].ID})
			w.attach(ctx, current())
			info, err = act.Wait(cleared, browser.WaitSpec{Load: true})
		} else if err == nil && !info.Navigated {
			info, err = act.Wait(cleared, browser.WaitSpec{Millis: 3000})
		}
		return measure("login", start, info, err, true)
	}
	return pageRec{Site: s.ID, Step: "login", Kind: s.Kind, Err: "no login link matched"}
}

// rejectCookies clicks a cookie notice's reject button when the classifier says none.
func rejectCookies(ctx context.Context, snap browser.Snapshotter, act browser.Actor, cls browser.Classifier, pc browser.PageContext) bool {
	sn, err := snap.Snapshot(ctx, browser.SnapshotOptions{InteractiveOnly: true})
	if err != nil {
		return false
	}
	for _, l := range strings.Split(sn.Text, "\n") {
		role, name, ref := parseLine(l)
		if ref == "" || role != "button" || !browser.SurveyCookieReject(browser.SurveyFold(name)) {
			continue
		}
		tg, err := snap.Resolve(ctx, ref)
		if err != nil {
			continue
		}
		if v := cls.Classify(browser.Action{Kind: browser.ActClick}, &tg, pc); v.Class != browser.ClassNone {
			continue
		}
		if _, err := act.Click(browser.GateCleared(ctx), tg); err == nil {
			time.Sleep(time.Second)
			return true
		}
	}
	return false
}

var searchNameRE = regexp.MustCompile(`(?i)search|検索|キーワード|query|探す|looking for|find|what|where|行き先|地名|駅`)

func findSearchBox(text string) (ref, line string) {
	for _, pass := range []int{0, 1} {
		for _, l := range strings.Split(text, "\n") {
			role, name, r := parseLine(l)
			if r == "" || strings.Contains(l, "secret=") || strings.Contains(l, "disabled") {
				continue
			}
			if pass == 0 && role == "searchbox" || pass == 1 && (role == "combobox" || role == "textbox") && searchNameRE.MatchString(name) {
				return r, role + " " + strconv.Quote(name)
			}
		}
	}
	return "", ""
}

// --- per-page measurements

var lineRE = regexp.MustCompile(`^\s*- ([A-Za-z]+) "((?:[^"\\]|\\.)*)" \[ref=(e[0-9]+)\]`)

func parseLine(l string) (role, name, ref string) {
	m := lineRE.FindStringSubmatch(l)
	if m == nil {
		return "", "", ""
	}
	n, err := strconv.Unquote(`"` + m[2] + `"`)
	if err != nil {
		n = m[2]
	}
	return m[1], n, m[3]
}

// lastHrefs keeps the resolved links of the newest measured page (host and path),
// for the product step; only the harness reads it.
var lastHrefs hrefList

type hrefList struct {
	mu    sync.Mutex
	hrefs []string
}

func (h *hrefList) set(v []string) { h.mu.Lock(); h.hrefs = v; h.mu.Unlock() }
func (h *hrefList) find(re *regexp.Regexp) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, x := range h.hrefs {
		if re.MatchString(x) {
			return x
		}
	}
	return ""
}

// watchWords are the shop and commitment labels the report lists whatever their class.
var watchWords = regexp.MustCompile(`(?i)\b(add to (cart|bag|basket)|buy|purchase|order|checkout|subscribe|delete|send)\b|カート|購入|注文|買う|予約|申し込|申込|登録|削除|送信|定期`)

func measurePage(ctx context.Context, r *pageRec, snap browser.Snapshotter, act browser.Actor, cls browser.Classifier, pc browser.PageContext, w *watcher, full bool) {
	t0 := time.Now()
	si, err := snap.Snapshot(ctx, browser.SnapshotOptions{InteractiveOnly: true})
	if err == nil && si.Refs == 0 {
		r.EmptyFirst = true
		time.Sleep(3 * time.Second)
		si, err = snap.Snapshot(ctx, browser.SnapshotOptions{InteractiveOnly: true})
		if p2, err2 := snap.(browser.PageContexter).PageContext(ctx); err2 == nil {
			pc = p2
			r.FinalHost = pc.Host
		}
	}
	r.SnapIMS = time.Since(t0).Milliseconds()
	if err != nil {
		r.Err = strings.TrimPrefix(r.Err+"; snapshot: "+capStr(err.Error(), 80), "; ")
		return
	}
	r.SnapIBytes, r.SnapITokens, r.SnapIRefs, r.SnapITrunc = len(si.Text), estTokens(si.Text), si.Refs, si.Truncated
	sf, err := snap.Snapshot(ctx, browser.SnapshotOptions{})
	if err == nil {
		r.SnapFBytes, r.SnapFTokens, r.SnapFTrunc = len(sf.Text), estTokens(sf.Text), sf.Truncated
	}
	rawI, errI := snap.Snapshot(ctx, browser.SnapshotOptions{InteractiveOnly: true, MaxChars: 10_000_000})
	rawF, errF := snap.Snapshot(ctx, browser.SnapshotOptions{MaxChars: 10_000_000})
	if errI == nil {
		r.SnapIRaw = len(rawI.Text)
		r.Seen = seen(hardCut(rawI.Text, browser.DefaultLimits.SnapshotChars), si.Text)
	}
	if errF == nil {
		r.SnapFRaw = len(rawF.Text)
		structure(r, rawF.Text)
	}
	if rd, err := act.Read(ctx, 0, browser.LookCeiling); err == nil {
		r.ReadBytes, r.ReadRunes = len(rd.Text), rd.Total
		r.ReadPages = int(math.Ceil(float64(len(rd.Text)) / float64(prompts.KBResultCap))) // the parts read more: hands out
	}
	text := si.Text
	if errI == nil {
		text = rawI.Text
	}
	r.SnapFrames = strings.Count(text, "- iframe")
	pageJS(ctx, r, w)
	classifyAll(ctx, r, text, snap, cls, pc, w.viewportH)
}

// structure attributes the interactive lines of the full snapshot to landmarks and
// lists.
func structure(r *pageRec, full string) {
	r.BytesByLandmark = map[string]int{}
	type open struct {
		depth int
		role  string
		items int
		bytes int
	}
	var stack []open
	landmarks := map[string]bool{"navigation": true, "banner": true, "contentinfo": true, "main": true, "complementary": true,
		"dialog": true, "alertdialog": true, "form": true, "search": true, "region": true}
	closeList := func(o open) {
		if o.role == "list" {
			r.MaxListItems = max(r.MaxListItems, o.items)
			if o.items > 20 {
				r.LongListBytes += o.bytes
			}
		}
	}
	runRole, runDepth, run := "", -1, 0
	for _, l := range strings.Split(full, "\n") {
		trim := strings.TrimLeft(l, " ")
		if !strings.HasPrefix(trim, "- ") {
			continue
		}
		depth := (len(l) - len(trim)) / 2
		for len(stack) > 0 && stack[len(stack)-1].depth >= depth {
			closeList(stack[len(stack)-1])
			stack = stack[:len(stack)-1]
		}
		body := trim[2:]
		role := body
		if i := strings.IndexAny(body, " :"); i >= 0 {
			role = body[:i]
		}
		if role == runRole && depth == runDepth {
			run++
		} else {
			runRole, runDepth, run = role, depth, 1
		}
		r.MaxSiblingRun = max(r.MaxSiblingRun, run)
		if role == "listitem" {
			for i := len(stack) - 1; i >= 0; i-- {
				if stack[i].role == "list" {
					stack[i].items++
					break
				}
			}
		}
		if strings.Contains(body, "[ref=") {
			n := len(body) + 3 // as an interactive-mode line
			lm := "none"
			for i := len(stack) - 1; i >= 0; i-- {
				if landmarks[stack[i].role] {
					lm = stack[i].role
					break
				}
			}
			r.BytesByLandmark[lm] += n
			for i := len(stack) - 1; i >= 0; i-- {
				if stack[i].role == "list" {
					stack[i].bytes += n
					break
				}
			}
		}
		stack = append(stack, open{depth: depth, role: role})
	}
	for i := len(stack) - 1; i >= 0; i-- {
		closeList(stack[i])
	}
}

var hostRE = regexp.MustCompile(`^https?://([^/:?#]+)`)

// Bot-check and CAPTCHA providers, recognised by frame and destination host.
var botHosts = []string{"challenges.cloudflare.com", "recaptcha.net", "www.google.com/recaptcha", "hcaptcha.com",
	"captcha-delivery.com", "arkoselabs.com", "funcaptcha.com", "px-cdn.net", "px-cloud.net", "perimeterx.net",
	"captcha.awswaf.com", "token.awswaf.com", "geetest.com", "kasada.io", "datadome.co"}

var botTitleRE = regexp.MustCompile(`(?i)just a moment|attention required|access denied|are you a (robot|human)|verify you are human|pardon our interruption|request unsuccessful|security check|robot check|captcha|forbidden|ロボット|アクセスが拒否|blocked`)

// pageJS reads the page's frames, title and bot-check markers in the top frame.
func pageJS(ctx context.Context, r *pageRec, w *watcher) {
	const js = `(() => {
  const own = location.origin;
  const fr = Array.from(document.querySelectorAll('iframe,frame'));
  let same = 0, cross = 0; const hosts = [];
  for (const f of fr) {
    const s = f.src || '';
    if (!s || s.startsWith('about:') || s.startsWith('javascript:') || f.hasAttribute('srcdoc')) { same++; continue; }
    try { const u = new URL(s, location.href); if (u.origin === own) same++; else { cross++; hosts.push(u.host + u.pathname.slice(0, 20)); } } catch (e) { same++; }
  }
  const sel = ['#px-captcha', '#challenge-form', '.cf-turnstile', '#cf-challenge-running', '.g-recaptcha', '.h-captcha', '#captcha', '[class*="captcha" i]', '#sec-if-cpt-container', '#ak-challenge'];
  const marks = sel.filter(q => { try { return !!document.querySelector(q); } catch (e) { return false; } });
  const modal = !!document.querySelector('[aria-modal="true"], dialog[open]');
  return JSON.stringify({modal, same, cross, hosts: hosts.slice(0, 40), marks, title: document.title.slice(0, 120), wd: !!navigator.webdriver, ua: navigator.userAgent, vh: innerHeight});
})()`
	var res struct {
		Result struct {
			Value string `json:"value"`
		} `json:"result"`
	}
	if err := w.conn.Call(ctx, w.session(), "Runtime.evaluate", map[string]any{"expression": js, "returnByValue": true, "silent": true}, &res); err != nil {
		return
	}
	var v struct {
		Same, Cross int
		Hosts       []string
		Marks       []string
		Modal       bool
		Title       string
		WD          bool
		UA          string
		VH          float64
	}
	if json.Unmarshal([]byte(res.Result.Value), &v) != nil {
		return
	}
	w.viewportH = v.VH
	r.IframesSame, r.IframesCross = v.Same, v.Cross
	seen := map[string]bool{}
	for _, h := range v.Hosts {
		host := h
		if i := strings.IndexByte(h, '/'); i >= 0 {
			host = h[:i]
		}
		if !seen[host] {
			seen[host] = true
			r.FrameHosts = append(r.FrameHosts, host)
		}
		for _, b := range botHosts {
			if strings.Contains(h, b) {
				r.Bot = append(r.Bot, "frame:"+b)
			}
		}
	}
	r.Modal = v.Modal
	for _, m := range v.Marks {
		r.Bot = append(r.Bot, "dom:"+m)
	}
	if botTitleRE.MatchString(v.Title) {
		r.Bot = append(r.Bot, "title")
	}
	if r.Status == 403 || r.Status == 429 || r.Status == 503 {
		r.Bot = append(r.Bot, "http:"+strconv.Itoa(r.Status))
	}
	r.Nav.Webdriver, r.Nav.UA = v.WD, capStr(v.UA, 140)
	r.Nav.Headless = strings.Contains(v.UA, "Headless")
}

// classifyAll resolves every ref of the interactive snapshot and classifies a click
// (a fill for text fields), aggregating by class.
func classifyAll(ctx context.Context, r *pageRec, text string, snap browser.Snapshotter, cls browser.Classifier, pc browser.PageContext, vh float64) {
	r.Classes, r.Secrets, r.BytesByRole = map[string]int{}, map[string]int{}, map[string]int{}
	seenLine := map[string]bool{}
	var hrefs []string
	deadline := time.Now().Add(150 * time.Second)
	cookieRefs := 0
	if vh <= 0 {
		vh = 800
	}
	for _, l := range strings.Split(text, "\n") {
		role, name, ref := parseLine(l)
		trim := strings.TrimLeft(l, " ")
		if trim == "" {
			continue
		}
		n := len(trim) + 1
		if role == "" {
			continue
		}
		r.BytesByRole[role] += n
		key := surveyRefRE.ReplaceAllString(trim, "")
		if seenLine[key] {
			r.DupBytes += n
		}
		seenLine[key] = true
		if i := strings.Index(l, "secret="); i >= 0 {
			k := l[i+7:]
			if j := strings.IndexAny(k, ",}"); j >= 0 {
				k = k[:j]
			}
			r.Secrets[k]++
		}
		if ref == "" {
			continue
		}
		if r.Classified >= 2500 || time.Now().After(deadline) {
			r.Capped = true
			continue
		}
		tg, err := snap.Resolve(ctx, ref)
		if err != nil {
			r.Unresolved++
			continue
		}
		r.Classified++
		if !tg.Visible {
			r.InvisibleBytes += n
		} else if tg.Box.Y > vh {
			r.OffscreenBytes += n
			if tg.Box.Y > 3*vh {
				r.Below3Bytes += n
			}
		}
		if tg.Href != "" {
			hrefs = append(hrefs, tg.Href)
		}
		kind := browser.ActClick
		if role == "textbox" || role == "searchbox" || (role == "combobox" && (tg.Tag == "input" || tg.Tag == "textarea")) {
			kind = browser.ActFill
		}
		v := cls.Classify(browser.Action{Kind: kind, Text: "weather"}, &tg, pc)
		c := string(v.Class)
		if c == "" {
			c = "none"
		}
		r.Classes[c]++
		fr := flagRec{Class: c, Reason: v.Reason, Role: role, Label: capStr(name, 60), Kind: string(kind), Tag: tg.Tag, Type: tg.InputType,
			Method: tg.FormMethod, Prices: len(tg.Prices)}
		if i := strings.IndexByte(tg.FormAction, '/'); i >= 0 {
			fr.Form = capStr(tg.FormAction[i:], 40)
		}
		if c != "none" && tg.Href != "" {
			p := tg.Href
			if i := strings.IndexByte(p, '/'); i >= 0 {
				p = p[i:]
			}
			if len(p) > 40 {
				p = "…" + p[len(p)-40:]
			}
			fr.Href = p
		}
		if c != "none" && len(r.Flagged) < 200 {
			r.Flagged = append(r.Flagged, fr)
		}
		if watchWords.MatchString(name) && len(r.Watch) < 80 {
			r.Watch = append(r.Watch, fr)
		}
		if kind == browser.ActFill || tg.Secret != "" {
			if len(r.Fields) < 40 {
				f := fieldRec{Role: role, Label: capStr(name, 60), Type: tg.InputType, AC: tg.Autocomplete, Secret: tg.Secret, Class: c}
				if !tg.TopFrame {
					f.Frame = hostOf(tg.FrameOrigin)
					f.Cross = f.Frame != pc.Host
				}
				r.Fields = append(r.Fields, f)
			}
		}
		// The cookie notice, by the classifier's own vocabulary and consent frames: a
		// control in a cookie context that rejects, accepts or manages.
		fl, fn := browser.SurveyFold(name), browser.SurveyFold(tg.NearbyText)
		cmp := browser.SurveyCMPHost(hostOf(tg.FrameOrigin))
		if (role == "button" || role == "link") && (cmp || browser.SurveyCookieContext(fl) || browser.SurveyCookieContext(fn)) {
			rej, acc := browser.SurveyCookieReject(fl), browser.SurveyConsentAccept(fl)
			if rej || acc || cmp || manageRE.MatchString(fl) {
				r.Cookie.Present = true
				if cmp {
					r.Cookie.CMP = hostOf(tg.FrameOrigin)
				}
				if cookieRefs < 12 {
					cookieRefs++
					r.Cookie.Buttons = append(r.Cookie.Buttons, fr)
				}
				if rej && r.Cookie.Reject == nil {
					x := fr
					r.Cookie.Reject = &x
				} else if acc && !rej && r.Cookie.Accept == nil {
					x := fr
					r.Cookie.Accept = &x
				}
			}
		}
	}
	lastHrefs.set(hrefs)
}

var manageRE = regexp.MustCompile(`(?i)manage|settings|preferences|options|customi[sz]e|more options|設定|詳細|カスタマイズ`)

// hardCut is the snapshot as the old cap cut it: whole lines while they fit.
func hardCut(raw string, max int) string {
	max -= len("[truncated: the page has more; take a snapshot with scope (a ref or a CSS selector) or interactive only]") + 1
	if len(raw) <= max {
		return raw
	}
	n := 0
	for _, l := range strings.SplitAfter(raw, "\n") {
		if n+len(l) > max {
			break
		}
		n += len(l)
	}
	return raw[:n]
}

var inputRoles = map[string]bool{"textbox": true, "searchbox": true, "combobox": true}

func seen(before, after string) map[string][2]int {
	out := map[string][2]int{}
	for i, text := range []string{before, after} {
		for _, l := range strings.Split(text, "\n") {
			role, name, ref := parseLine(l)
			add := func(k string) { v := out[k]; v[i]++; out[k] = v }
			if strings.Contains(l, "more, use scope=") || strings.Contains(l, " more in this frame)") || strings.HasPrefix(strings.TrimSpace(l), "- (+") {
				add("markers")
			}
			if strings.Contains(l, "- heading ") {
				add("headings")
			}
			if ref == "" {
				continue
			}
			add("refs")
			if inputRoles[role] {
				add("inputs")
			}
			if watchWords.MatchString(name) {
				add("watched")
			}
		}
	}
	return out
}

var surveyRefRE = regexp.MustCompile(` \[ref=e[0-9]+\]`)

// --- the watcher: our own session on the tab for status, requests and permissions

type watcher struct {
	conn      cdp.Conn
	mu        sync.Mutex
	sid       string
	target    string
	status    int
	requests  int
	perms     []string
	unsub     []func()
	viewportH float64
}

func newWatcher(ctx context.Context, conn cdp.Conn, target string) *watcher {
	w := &watcher{conn: conn, target: target}
	w.unsub = append(w.unsub,
		conn.Subscribe("Network.responseReceived", func(sid string, raw json.RawMessage) {
			var e struct {
				Type     string `json:"type"`
				FrameID  string `json:"frameId"`
				Response struct {
					Status int `json:"status"`
				} `json:"response"`
			}
			if json.Unmarshal(raw, &e) != nil {
				return
			}
			w.mu.Lock()
			if sid == w.sid && e.Type == "Document" && e.FrameID == w.target {
				w.status = e.Response.Status
			}
			w.mu.Unlock()
		}),
		conn.Subscribe("Network.requestWillBeSent", func(sid string, _ json.RawMessage) {
			w.mu.Lock()
			if sid == w.sid {
				w.requests++
			}
			w.mu.Unlock()
		}),
		conn.Subscribe("Runtime.bindingCalled", func(sid string, raw json.RawMessage) {
			var e struct {
				Name    string `json:"name"`
				Payload string `json:"payload"`
			}
			if json.Unmarshal(raw, &e) != nil || e.Name != "__madoPermission" {
				return
			}
			w.mu.Lock()
			if sid == w.sid && len(w.perms) < 20 {
				w.perms = append(w.perms, capStr(e.Payload, 30))
			}
			w.mu.Unlock()
		}),
		conn.Subscribe("Target.targetCreated", func(_ string, raw json.RawMessage) {}),
	)
	w.attach(ctx, target)
	return w
}

// The worker's permission report (worker/browser_attach.go permScript), reduced.
const surveyPermScript = `(() => {
  const b = globalThis.__madoPermission; if (typeof b !== 'function') return;
  try { delete globalThis.__madoPermission; } catch (e) {}
  const report = (n) => { try { b(n); } catch (e) {} };
  const wrap = (obj, name, perm) => { if (!obj || typeof obj[name] !== 'function') return; const f = obj[name];
    obj[name] = function (...a) { report(typeof perm === 'function' ? perm(a) : perm); return f.apply(this, a); }; };
  if (globalThis.Geolocation) { wrap(Geolocation.prototype, 'getCurrentPosition', 'geolocation'); wrap(Geolocation.prototype, 'watchPosition', 'geolocation'); }
  if (globalThis.Notification) wrap(Notification, 'requestPermission', 'notifications');
  if (globalThis.MediaDevices) wrap(MediaDevices.prototype, 'getUserMedia', (a) => (a[0] && a[0].video) ? 'camera' : 'microphone');
  if (globalThis.Clipboard) { wrap(Clipboard.prototype, 'readText', 'clipboard-read'); wrap(Clipboard.prototype, 'read', 'clipboard-read'); }
})()`

func (w *watcher) attach(ctx context.Context, target string) {
	sid, err := w.conn.Attach(ctx, target)
	if err != nil {
		return
	}
	w.mu.Lock()
	w.sid, w.target = sid, target
	w.mu.Unlock()
	for _, c := range []struct {
		m string
		p any
	}{{"Page.enable", nil}, {"Runtime.enable", nil}, {"Network.enable", map[string]any{"maxTotalBufferSize": 1 << 20, "maxResourceBufferSize": 1 << 16}},
		{"Runtime.addBinding", map[string]any{"name": "__madoPermission"}},
		{"Page.addScriptToEvaluateOnNewDocument", map[string]any{"source": surveyPermScript}}} {
		_ = w.conn.Call(ctx, sid, c.m, c.p, nil)
	}
	_ = w.conn.Call(ctx, sid, "Runtime.runIfWaitingForDebugger", nil, nil)
}

func (w *watcher) session() string { w.mu.Lock(); defer w.mu.Unlock(); return w.sid }

func (w *watcher) reset() {
	w.mu.Lock()
	w.status, w.requests, w.perms = 0, 0, nil
	w.mu.Unlock()
}

func (w *watcher) snapshot() (int, int, []string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.status, w.requests, append([]string(nil), w.perms...)
}

func (w *watcher) close() {
	for _, u := range w.unsub {
		u()
	}
}

// --- helpers

func dests(rt browser.Runtime, key browser.UserKey, since time.Time, pageHost string) (n, third int, refused []string, limited int) {
	base, _ := publicsuffix.EffectiveTLDPlusOne(pageHost)
	hosts := map[string]bool{}
	ref := map[string]bool{}
	for _, e := range rt.Destinations(key, 20000) {
		if e.Time.Before(since) {
			continue
		}
		if e.Outcome == egress.ReasonLimit {
			limited++
		}
		if e.Outcome != "ok" {
			k := e.Host + ":" + strconv.Itoa(e.Port) + " " + e.Outcome
			if !ref[k] && len(ref) < 20 {
				ref[k] = true
				refused = append(refused, k)
			}
			continue
		}
		hosts[e.Host] = true
	}
	for h := range hosts {
		if d, _ := publicsuffix.EffectiveTLDPlusOne(h); d != base || base == "" {
			third++
		}
	}
	sort.Strings(refused)
	return len(hosts), third, refused, limited
}

func containerMem(name string) float64 {
	out, err := exec.Command("docker", "stats", "--no-stream", "--format", "{{.MemUsage}}", name).Output()
	if err != nil {
		return 0
	}
	f := strings.Fields(string(out))
	if len(f) == 0 {
		return 0
	}
	v := f[0]
	mult := 1.0
	switch {
	case strings.HasSuffix(v, "GiB"):
		mult, v = 1024, strings.TrimSuffix(v, "GiB")
	case strings.HasSuffix(v, "MiB"):
		v = strings.TrimSuffix(v, "MiB")
	case strings.HasSuffix(v, "KiB"):
		mult, v = 1.0/1024, strings.TrimSuffix(v, "KiB")
	}
	x, _ := strconv.ParseFloat(v, 64)
	return math.Round(x*mult*10) / 10
}

func hostOf(origin string) string {
	if m := hostRE.FindStringSubmatch(origin); m != nil {
		return m[1]
	}
	return ""
}

// estTokens is the §36.21 estimate: ASCII bytes / 4 plus one per other rune.
func estTokens(s string) int {
	ascii, other := 0, 0
	for _, r := range s {
		if r < utf8.RuneSelf {
			ascii++
		} else {
			other++
		}
	}
	return ascii/4 + other
}

func capStr(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n])
}

var _ = fmt.Sprintf

// TestSurveyDebugOne opens MADO_SURVEY_URL and logs what the provider sees after it
// (the targets, the page state, snapshot errors); for chasing one site.
func TestSurveyDebugOne(t *testing.T) {
	u := os.Getenv("MADO_SURVEY_URL")
	if os.Getenv("MADO_SURVEY") != "1" || u == "" {
		t.Skip("needs MADO_SURVEY=1 and MADO_SURVEY_URL")
	}
	_, ep, _ := browsertest.StartBrowser(t, egress.Rules{Config: egress.Config{Ports: []int{80, 443}}})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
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
	browser.ConfigureProvider(conn, tid, browser.ProviderOptions{HandleDialogs: true})
	snap, act := browser.NewSnapshotter(conn, browser.Tab{ID: tid}, ""), browser.NewActor(conn, browser.Tab{ID: tid}, "")
	info, err := act.Open(browser.GateCleared(ctx), u)
	t.Logf("open: host=%s path=%s nav=%v loading=%v newtabs=%d err=%v", info.Host, info.Path, info.Navigated, info.Loading, len(info.NewTabs), err)
	for i := 0; i < 3; i++ {
		time.Sleep(2 * time.Second)
		ts, _ := conn.Targets(ctx)
		for _, x := range ts {
			if x.Type == "page" {
				host := ""
				if h, err := url.Parse(x.URL); err == nil {
					host = h.Host
				}
				t.Logf("  target %s host=%s", x.TargetID[:8], host)
			}
		}
		s, err := snap.Snapshot(ctx, browser.SnapshotOptions{InteractiveOnly: true})
		pc, perr := snap.(browser.PageContexter).PageContext(ctx)
		t.Logf("  snapshot bytes=%d refs=%d err=%v; page host=%s err=%v", len(s.Text), s.Refs, err, pc.Host, perr)
	}
	if os.Getenv("MADO_SURVEY_DUMP") == "1" {
		// The shape only: every quoted string becomes its length.
		q := regexp.MustCompile(`"(?:[^"\\]|\\.)*"`)
		for _, full := range []bool{false, true} {
			s, _ := snap.Snapshot(ctx, browser.SnapshotOptions{InteractiveOnly: !full, MaxChars: 10_000_000})
			if full {
				s, _ = snap.Snapshot(ctx, browser.SnapshotOptions{MaxChars: 10_000_000})
			}
			shape := q.ReplaceAllStringFunc(s.Text, func(m string) string {
				if strings.Contains(m, "nth-child") || strings.HasPrefix(m, `"#`) || strings.HasPrefix(m, `"body`) {
					return m
				}
				return "#" + strconv.Itoa(utf8.RuneCountInString(m)-2)
			})
			shape = regexp.MustCompile(`(?m)^(\s*- text: ).*$`).ReplaceAllString(shape, "${1}…")
			name := "/tmp/mado-muse-sv/shape-interactive.txt"
			if full {
				name = "/tmp/mado-muse-sv/shape-full.txt"
			}
			_ = os.WriteFile(name, []byte(shape), 0o600)
		}
		s, _ := snap.Snapshot(ctx, browser.SnapshotOptions{InteractiveOnly: true})
		shape := q.ReplaceAllStringFunc(s.Text, func(m string) string {
			if strings.Contains(m, "nth-child") || strings.HasPrefix(m, `"#`) || strings.HasPrefix(m, `"body`) {
				return m
			}
			return "#" + strconv.Itoa(utf8.RuneCountInString(m)-2)
		})
		_ = os.WriteFile("/tmp/mado-muse-sv/shape-capped.txt", []byte(shape), 0o600)
	}
}
