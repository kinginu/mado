package browser_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/kinginu/mado/internal/browser"
)

// tab is a minimal CDP page client for the runtime's integration tests (the real
// client is cdp.Conn): the browser connection plus a flattened page session.
type tab struct {
	d   *browser.RawDevTools
	sid string
	id  string
}

// openTab attaches to the instance's first page target, or creates one.
func openTab(t *testing.T, ctx context.Context, ep browser.Endpoint, fresh bool) *tab {
	t.Helper()
	d, err := browser.DialRawDevTools(ctx, ep.Dial, ep.WSPath)
	if err != nil {
		t.Fatalf("devtools: %v", err)
	}
	t.Cleanup(func() { d.Close() })
	var id string
	if !fresh {
		var ts struct {
			TargetInfos []struct{ TargetID, Type string } `json:"targetInfos"`
		}
		if err := d.Call(ctx, "", "Target.getTargets", nil, &ts); err != nil {
			t.Fatal(err)
		}
		for _, x := range ts.TargetInfos {
			if x.Type == "page" {
				id = x.TargetID
				break
			}
		}
	}
	if id == "" {
		var r struct{ TargetID string }
		if err := d.Call(ctx, "", "Target.createTarget", map[string]any{"url": "about:blank"}, &r); err != nil {
			t.Fatal(err)
		}
		id = r.TargetID
	}
	var a struct{ SessionID string }
	if err := d.Call(ctx, "", "Target.attachToTarget", map[string]any{"targetId": id, "flatten": true}, &a); err != nil {
		t.Fatal(err)
	}
	return &tab{d: d, sid: a.SessionID, id: id}
}

// navigate loads url and waits for the document; it returns Chromium's error text.
func (tb *tab) navigate(t *testing.T, ctx context.Context, url string) string {
	t.Helper()
	var r struct {
		ErrorText string `json:"errorText"`
	}
	if err := tb.d.Call(ctx, tb.sid, "Page.navigate", map[string]any{"url": url}, &r); err != nil {
		t.Fatalf("navigate %s: %v", url, err)
	}
	if r.ErrorText != "" {
		return r.ErrorText
	}
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if tb.eval(t, ctx, "document.readyState") == "complete" {
			return ""
		}
		time.Sleep(100 * time.Millisecond)
	}
	return "timeout"
}

// eval evaluates expr in the page and returns the value as a string.
func (tb *tab) eval(t *testing.T, ctx context.Context, expr string) string {
	t.Helper()
	var r struct {
		Result struct {
			Value json.RawMessage `json:"value"`
		} `json:"result"`
		ExceptionDetails *struct{ Text string } `json:"exceptionDetails"`
	}
	if err := tb.d.Call(ctx, tb.sid, "Runtime.evaluate", map[string]any{"expression": expr, "returnByValue": true, "awaitPromise": true}, &r); err != nil {
		return "error: " + err.Error()
	}
	if r.ExceptionDetails != nil {
		return "exception: " + r.ExceptionDetails.Text
	}
	var s string
	if json.Unmarshal(r.Result.Value, &s) == nil {
		return s
	}
	return strings.TrimSpace(string(r.Result.Value))
}

// deepText is the page's text including open shadow roots (Chromium's WebUI pages).
const deepText = `(() => { const out = []; const walk = (n) => {
  if (n.shadowRoot) walk(n.shadowRoot);
  for (const c of n.childNodes) { if (c.nodeType === 3) out.push(c.textContent); else walk(c); } };
  walk(document.documentElement); return out.join(" ").replace(/\s+/g, " "); })()`
