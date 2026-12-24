package cdp

import (
	"context"
	"encoding/json"
	"errors"
)

// Small typed wrappers for the methods mado uses more than once. Anything else goes
// through Conn.Call with a map of parameters.

// Discover turns on target discovery and flat auto-attach at the browser level, so
// new tabs are reported (Target.targetCreated/Destroyed) and attached at once.
func Discover(ctx context.Context, c Conn) error {
	if err := c.Call(ctx, "", "Target.setDiscoverTargets", map[string]any{"discover": true}, nil); err != nil {
		return err
	}
	return c.Call(ctx, "", "Target.setAutoAttach", map[string]any{
		"autoAttach": true, "waitForDebuggerOnStart": false, "flatten": true,
		"filter": []map[string]any{{"type": "page", "exclude": false}, {"exclude": true}},
	}, nil)
}

// CreateTarget opens a new tab on url and returns its target id.
func CreateTarget(ctx context.Context, c Conn, url string) (string, error) {
	var r struct {
		TargetID string `json:"targetId"`
	}
	err := c.Call(ctx, "", "Target.createTarget", map[string]any{"url": url}, &r)
	return r.TargetID, err
}

// ActivateTarget brings a tab to the front.
func ActivateTarget(ctx context.Context, c Conn, targetID string) error {
	return c.Call(ctx, "", "Target.activateTarget", map[string]any{"targetId": targetID}, nil)
}

// CloseTarget closes a tab.
func CloseTarget(ctx context.Context, c Conn, targetID string) error {
	return c.Call(ctx, "", "Target.closeTarget", map[string]any{"targetId": targetID}, nil)
}

// Navigate loads url in the session's top frame; a navigation error (net::ERR_…) is
// returned as an error.
func Navigate(ctx context.Context, c Conn, sessionID, url string) error {
	var r struct {
		ErrorText string `json:"errorText"`
	}
	if err := c.Call(ctx, sessionID, "Page.navigate", map[string]any{"url": url}, &r); err != nil {
		return err
	}
	if r.ErrorText != "" {
		return errors.New("cdp: navigate: " + r.ErrorText)
	}
	return nil
}

// ExceptionError is a script exception of Evaluate.
type ExceptionError struct{ Text string }

func (e *ExceptionError) Error() string { return "cdp: script exception: " + e.Text }

// Evaluate runs expr in the session's main world (awaiting a promise) and decodes its
// JSON value into out (nil = drop it).
func Evaluate(ctx context.Context, c Conn, sessionID, expr string, out any) error {
	var r struct {
		Result struct {
			Value json.RawMessage `json:"value"`
		} `json:"result"`
		ExceptionDetails *struct {
			Text      string `json:"text"`
			Exception *struct {
				Description string `json:"description"`
			} `json:"exception"`
		} `json:"exceptionDetails"`
	}
	err := c.Call(ctx, sessionID, "Runtime.evaluate", map[string]any{"expression": expr, "returnByValue": true,
		"awaitPromise": true}, &r)
	if err != nil {
		return err
	}
	if r.ExceptionDetails != nil {
		t := r.ExceptionDetails.Text
		if r.ExceptionDetails.Exception != nil {
			t = r.ExceptionDetails.Exception.Description
		}
		return &ExceptionError{Text: t}
	}
	if out == nil || len(r.Result.Value) == 0 {
		return nil
	}
	return json.Unmarshal(r.Result.Value, out)
}

// LayoutViewport is the CSS-pixel layout viewport of Page.getLayoutMetrics.
type LayoutViewport struct {
	PageX        float64 `json:"pageX"`
	PageY        float64 `json:"pageY"`
	ClientWidth  float64 `json:"clientWidth"`
	ClientHeight float64 `json:"clientHeight"`
}

// LayoutMetrics returns the session's CSS layout viewport.
func LayoutMetrics(ctx context.Context, c Conn, sessionID string) (LayoutViewport, error) {
	var r struct {
		CSS    *LayoutViewport `json:"cssLayoutViewport"`
		Legacy LayoutViewport  `json:"layoutViewport"`
	}
	if err := c.Call(ctx, sessionID, "Page.getLayoutMetrics", nil, &r); err != nil {
		return LayoutViewport{}, err
	}
	if r.CSS != nil {
		return *r.CSS, nil
	}
	return r.Legacy, nil
}
