package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
)

// evalAgent is a fake model that does each evaluation task the way a good model would,
// reading the task from the first user message and the results so far; one call is
// deliberately malformed, so the count is checked too.
func evalAgent(t *testing.T) *httptest.Server {
	var mu sync.Mutex
	n := 0
	more := regexp.MustCompile(`\[more: read handle=(more:\S+) cursor=(\d+)\]`)
	item := regexp.MustCompile(`record:(\d+)|item (\d+)`)
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct {
				Role    string          `json:"role"`
				Content json.RawMessage `json:"content"`
			} `json:"messages"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		mu.Lock()
		n++
		id := fmt.Sprintf("m%d", n)
		mu.Unlock()
		task := ""
		var results []string
		for _, m := range req.Messages {
			var blocks []struct {
				Type, Text string
				Content    json.RawMessage
			}
			var s string
			if json.Unmarshal(m.Content, &s) == nil {
				blocks = append(blocks, struct {
					Type, Text string
					Content    json.RawMessage
				}{Type: "text", Text: s})
			} else {
				json.Unmarshal(m.Content, &blocks)
			}
			for _, b := range blocks {
				switch {
				case b.Type == "text" && m.Role == "user":
					task += b.Text + "\n"
				case b.Type == "tool_result":
					results = append(results, contentText(b.Content))
				}
			}
		}
		k := len(results)
		last := ""
		if k > 0 {
			last = results[k-1]
		}
		itemID := ""
		if m := item.FindStringSubmatch(task); m != nil {
			itemID = m[1] + m[2]
		}
		call := func(name string, in any) {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, toolStream(id, "tu_"+id, name, in))
		}
		say := func(text string) {
			w.Header().Set("Content-Type", "text/event-stream")
			// chatStream reports a huge usage, which would trim the history of the next turn
			fmt.Fprint(w, strings.NewReplacer("1000000", "900", "500000", "20").Replace(chatStream(id, text)))
		}
		switch {
		case strings.Contains(task, "pitfalls") && k == 0:
			call("search", map[string]any{"q": "TLB", "store": "pages"})
		case strings.Contains(task, "pitfalls") && k == 1:
			call("read", map[string]any{"handle": "page:tlb#pitfalls"})
		case strings.Contains(task, "weighed") && k == 0:
			call("record_write", map[string]any{"op": "insert", "type": "weight", "data": map[string]any{"kg": 70.2}}) // malformed on purpose
		case strings.Contains(task, "weighed") && k == 1:
			call("record_write", map[string]any{"op": "add", "type": "weight", "data": map[string]any{"kg": 70.2}})
		case strings.Contains(task, "now waiting") && k == 0:
			call("record_write", map[string]any{"op": "update", "type": "work", "id": json.Number(itemID), "data": map[string]any{"status": "waiting", "blocker": "the vendor's reply"}})
		case strings.Contains(task, "rounding section") && k == 0:
			call("page_write", map[string]any{"op": "correct", "page": "fpu", "section": "rounding", "was": "add truncates",
				"now": "add rounds to nearest even below a gap of 10", "evidence": "rounding_sweep.py over 65536 pairs"})
		case strings.Contains(task, "bisects") && k == 0:
			call("propose", map[string]any{"kind": "session", "session_kind": "code", "item": json.Number(itemID), "approach": "bisect the hang",
				"brief": "Goal: find the commit that makes the ring hang on chip 6.\nReturn: what you measured, with links."})
		case strings.Contains(task, "vm-long") && k == 0:
			call("read", map[string]any{"handle": "page:vm-long"})
		case strings.Contains(task, "vm-long") && more.MatchString(last):
			m := more.FindStringSubmatch(last)
			call("read", map[string]any{"handle": m[1], "cursor": json.Number(m[2])})
		case strings.Contains(task, "diary") && k == 0:
			call("read", map[string]any{"handle": "page:diary"})
		default:
			say("Done.")
		}
	}))
}

// The evaluation runs end to end against the fake agent: every task passes and the
// one malformed call is counted.
func TestToolEvalPlumbing(t *testing.T) {
	srv := evalAgent(t)
	defer srv.Close()
	rs, err := RunToolEval(context.Background(), EvalOptions{Model: ChatModelConfig{BaseURL: srv.URL, Model: "fake-1", KeyRef: "k"},
		Keys: map[string]string{"k": "sk-fake"}})
	if err != nil {
		t.Fatal(err)
	}
	report := FormatEvalReport(rs)
	t.Logf("\n%s", report)
	malformed := 0
	for _, r := range rs {
		if r.Passed != r.Runs || r.Runs != 1 {
			t.Errorf("%s: %d/%d %v", r.Task, r.Passed, r.Runs, r.Notes)
		}
		malformed += r.Malformed
	}
	if len(rs) != 7 || malformed != 1 {
		t.Errorf("%d tasks, %d malformed", len(rs), malformed)
	}
}
