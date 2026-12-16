package hub

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
)

// M26b: the records UI's hub side (DESIGN §29.9).

// A light chat and the concierge date today in the user's zone, in a <context> block of
// the first message, never in the system prompt (DESIGN §39.8).
func TestChatPromptDateInUserZone(t *testing.T) {
	x := newConciergeHub(t)
	if st := x.do(t, "PATCH", "/api/me", map[string]any{"timezone": "Pacific/Kiritimati"}, nil); st != 200 {
		t.Fatalf("set timezone %d", st)
	}
	loc, _ := time.LoadLocation("Pacific/Kiritimati") // UTC+14: a different date from UTC for 14 hours a day
	want := "<context>\nToday's date is " + time.Now().In(loc).Format("2006-01-02 (Monday)") + " in the user's time zone, Pacific/Kiritimati"
	for i, sid := range []string{x.newChat(t, "glm-5.3", ""), x.newConcierge(t)} {
		x.script(chatStream("m1", "Hello."))
		if st := x.do(t, "POST", "/api/sessions/"+sid+"/send", map[string]any{"text": "hi"}, nil); st != 202 {
			t.Fatalf("send %d", st)
		}
		x.h.runner.Wait(sid)
		x.waitRequests(t, i+1)
		req := x.llm.req(i)
		if sys, _ := req["system"].(string); strings.Contains(sys, "Today's date") {
			t.Errorf("system prompt carries the date: %q", sys)
		}
		msgs, _ := req["messages"].([]any)
		content, _ := msgs[0].(map[string]any)["content"].([]any)
		if first, _ := content[0].(map[string]any)["text"].(string); !strings.HasPrefix(first, want) {
			t.Errorf("session %d: first block %q, want %q", i, first, want)
		}
	}
}

// uploadFor posts a file with the given form fields (session_id, purpose).
func (x *chatHub) uploadFor(t *testing.T, fields map[string]string, name string, data []byte) (int, map[string]any) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for k, v := range fields {
		mw.WriteField(k, v)
	}
	fw, _ := mw.CreateFormFile("file", name)
	fw.Write(data)
	mw.Close()
	req, _ := http.NewRequest("POST", x.srv.URL+"/api/files", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Origin", x.srv.URL)
	req.Header.Set("X-CSRF-Token", x.csrf)
	resp, err := x.c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

// A record photo needs no chat session, and housekeeping keeps it while a record,
// also a deleted one, names it.
func TestRecordPhotoUploadKept(t *testing.T) {
	x := newChatHub(t)
	png := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x06\x00\x00\x00\x1f\x15\xc4\x89")
	if st, _ := x.uploadFor(t, map[string]string{}, "a.png", png); st != 404 {
		t.Errorf("upload without a session or purpose: %d", st)
	}
	st, kept := x.uploadFor(t, map[string]string{"purpose": "record"}, "lunch.png", png)
	if st != 201 {
		t.Fatalf("record upload: %d %v", st, kept)
	}
	_, loose := x.uploadFor(t, map[string]string{"purpose": "record"}, "other.png", png)
	keptID, looseID := kept["id"].(string), loose["id"].(string)
	var rec apiRec
	if st := x.do(t, "POST", "/api/records", map[string]any{"type": "meal", "data": map[string]any{"meal": "lunch",
		"photo_file_ids": []string{keptID}}}, &rec); st != 201 {
		t.Fatalf("add meal %d", st)
	}
	if st := x.do(t, "DELETE", "/api/records/"+strconv.FormatInt(rec.ID, 10), nil, nil); st != 200 {
		t.Fatalf("delete %d", st)
	}
	x.h.housekeep(time.Now().Add(25 * time.Hour))
	if _, err := x.store.File(keptID); err != nil {
		t.Error("the photo of a (deleted) record was collected")
	}
	if _, err := x.store.File(looseID); err == nil {
		t.Error("a record upload no record names survived a day")
	}
	if st := x.getJSON(t, "/files/"+keptID, nil); st != 200 {
		t.Errorf("photo: %d", st)
	}
}

// The records pages are SPA routes; the manifest and the worker are public, carry the
// UI version and point at files that exist.
func TestRecordsPagesAndWebApp(t *testing.T) {
	x := newM2(t)
	anon := browser()
	for _, p := range []string{"/day", "/day/2026-11-22", "/records", "/records/weight", "/records/id/1"} {
		resp, err := x.c.Get(x.th.srv.URL + p)
		if err != nil {
			t.Fatal(err)
		}
		b := readAll(resp)
		if resp.StatusCode != 200 || resp.Header.Get("X-Mado-Shell") != uiVersion || !strings.Contains(b, `rel="manifest"`) ||
			!strings.Contains(b, `/ui/`+uiVersion+`/icons/apple-touch-icon.png`) || strings.Contains(b, "{{") {
			t.Errorf("%s: %s %v", p, resp.Status, resp.Header)
		}
		if resp, _ := anon.Get(x.th.srv.URL + p); resp.StatusCode != http.StatusSeeOther {
			t.Errorf("anonymous %s: %s", p, resp.Status)
		}
	}
	resp, err := anon.Get(x.th.srv.URL + "/manifest.webmanifest")
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		Display  string
		StartURL string `json:"start_url"`
		Icons    []struct{ Src string }
	}
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "application/manifest+json" {
		t.Fatalf("manifest: %s %v", resp.Status, resp.Header)
	}
	if err := json.NewDecoder(resp.Body).Decode(&m); err != nil || m.StartURL != "/" || m.Display != "standalone" || len(m.Icons) < 3 {
		t.Fatalf("manifest %+v %v", m, err)
	}
	resp.Body.Close()
	for _, ic := range m.Icons {
		if r, _ := anon.Get(x.th.srv.URL + ic.Src); r.StatusCode != 200 {
			t.Errorf("icon %s: %s", ic.Src, r.Status)
		}
	}
	resp, _ = anon.Get(x.th.srv.URL + "/sw.js")
	sw := readAll(resp)
	if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/javascript") || strings.Contains(sw, "{{") ||
		!strings.Contains(sw, `"`+uiVersion+`"`) || !strings.Contains(sw, `"app.js"`) || strings.Contains(sw, `"sw.js"`) ||
		!strings.Contains(resp.Header.Get("Content-Security-Policy"), "script-src 'self'") {
		t.Errorf("sw.js: %s %v", resp.Status, resp.Header)
	}
	for _, p := range []string{"sw.js", "manifest.webmanifest"} {
		if r, _ := anon.Get(x.th.srv.URL + "/ui/" + uiVersion + "/" + p); r.StatusCode != 404 {
			t.Errorf("/ui/…/%s: %s", p, r.Status)
		}
	}
}
