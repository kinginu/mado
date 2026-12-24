package hub

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	brw "github.com/kinginu/mado/internal/browser"
	"github.com/kinginu/mado/internal/proto"
)

// The cdp-view track on the hub (DESIGN §36.20): the live socket's protocol, the
// screencast's lifetime, the input relay with the control check, and download
// attachment.

type liveRig struct {
	x       *m31
	sub     string
	sid     string
	bsid    string
	liveURL string
}

func newLiveRig(t *testing.T) *liveRig {
	t.Helper()
	x := newM31(t, allCaps)
	sub, _ := x.me(t)
	x.browserWorker(t, sub)
	var out map[string]any
	if st := x.do(t, "POST", "/api/sessions", map[string]any{"kind": "chat", "backend": "light", "browser": map[string]any{"on": true}}, &out); st != 201 {
		t.Fatal(st, out)
	}
	r := &liveRig{x: x, sub: sub, sid: out["id"].(string), bsid: proto.NewID()}
	if _, err := x.h.br.store.CreateSession(brw.Session{ID: r.bsid, OwnerSub: sub, SessionID: r.sid, MachineID: x.mID,
		State: proto.BrowserRunning, Control: proto.ControlAgent}); err != nil {
		t.Fatal(err)
	}
	r.liveURL = "ws" + strings.TrimPrefix(x.srv.URL, "http") + "/api/browser/sessions/" + r.bsid + "/live"
	return r
}

func (r *liveRig) dial(t *testing.T, c *http.Client) (*websocket.Conn, int) {
	t.Helper()
	hd := http.Header{}
	hd.Set("Origin", r.x.srv.URL)
	conn, resp, err := websocket.Dial(context.Background(), r.liveURL, &websocket.DialOptions{HTTPClient: c, HTTPHeader: hd})
	if err != nil {
		if resp != nil {
			return nil, resp.StatusCode
		}
		t.Fatal(err)
	}
	conn.SetReadLimit(8 << 20)
	t.Cleanup(func() { conn.CloseNow() })
	return conn, 101
}

// text reads text messages until one of type typ.
func liveText(t *testing.T, c *websocket.Conn, typ string) map[string]any {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for {
		mt, b, err := c.Read(ctx)
		if err != nil {
			t.Fatalf("waiting for %s: %v", typ, err)
		}
		if mt != websocket.MessageText {
			continue
		}
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		if m["t"] == typ {
			return m
		}
	}
}

func liveSend(t *testing.T, c *websocket.Conn, v any) {
	t.Helper()
	b, _ := json.Marshal(v)
	if err := c.Write(context.Background(), websocket.MessageText, b); err != nil {
		t.Fatal(err)
	}
}

func nextCast(t *testing.T, x *m31) *proto.BrowserCast {
	t.Helper()
	return x.fw.next(proto.TBrowserCast).(*proto.BrowserCast)
}

func TestLiveCastLifetimeAndSize(t *testing.T) {
	r := newLiveRig(t)
	x := r.x
	a, _ := r.dial(t, x.c)
	if m := liveText(t, a, "state"); m["session"].(map[string]any)["id"] != r.bsid {
		t.Fatal(m)
	}
	if m := liveText(t, a, "hello"); m["max_events"].(float64) != proto.MaxInputEvents {
		t.Fatal(m)
	}
	c1 := nextCast(t, x)
	if !c1.On || c1.User != r.sub || c1.BrowserSessionID != r.bsid || c1.MaxWidth != 1280 || c1.MaxHeight != 800 || c1.Quality != 60 || c1.Seq == 0 {
		t.Fatalf("%+v", c1)
	}
	// A phone viewer asks for its own size; the largest viewer wins, capped at 1280.
	liveSend(t, a, map[string]any{"t": "hello", "w": 390, "h": 700, "dpr": 2})
	c2 := nextCast(t, x)
	if c2.MaxWidth != 780 || c2.MaxHeight != 800 || c2.Seq <= c1.Seq {
		t.Fatalf("%+v", c2)
	}
	b, _ := r.dial(t, x.c)
	liveText(t, b, "hello")
	if c3 := nextCast(t, x); !c3.On || c3.MaxWidth != 1280 {
		t.Fatalf("second viewer: %+v", c3)
	}
	// Ping is answered.
	liveSend(t, b, map[string]any{"t": "ping", "ts": 42})
	if m := liveText(t, b, "pong"); m["ts"].(float64) != 42 {
		t.Fatal(m)
	}
	a.Close(websocket.StatusNormalClosure, "")
	b.Close(websocket.StatusNormalClosure, "")
	for {
		c := nextCast(t, x)
		if !c.On {
			break
		}
	}
	// Another user cannot watch or send input: the browser session is not theirs.
	other := x.loginAs(t, "intruder", false)
	if _, st := r.dial(t, other); st != 404 {
		t.Fatalf("other user: %d", st)
	}
}

func TestLiveInputRelayAndControl(t *testing.T) {
	r := newLiveRig(t)
	x := r.x
	a, _ := r.dial(t, x.c)
	liveText(t, a, "hello")
	nextCast(t, x)
	click := map[string]any{"t": "input", "events": []map[string]any{{"k": "pointer", "type": "down", "x": 10, "y": 20, "button": "left"}}}
	liveSend(t, a, click)
	if m := liveText(t, a, "input_refused"); m["reason"] != proto.ControlAgent {
		t.Fatal(m)
	}
	x.fw.quiet(200 * time.Millisecond)
	if err := x.h.br.store.SetControl(r.sub, r.bsid, proto.ControlHuman); err != nil {
		t.Fatal(err)
	}
	liveSend(t, a, click)
	in1 := x.fw.next(proto.TBrowserInput).(*proto.BrowserInput)
	if in1.User != r.sub || len(in1.Events) != 1 || in1.Events[0].Kind != proto.InPointer || in1.Events[0].X != 10 || in1.Seq == 0 {
		t.Fatalf("%+v", in1)
	}
	liveSend(t, a, map[string]any{"t": "input", "events": []map[string]any{{"k": "text", "text": "日本語の入力"}}})
	in2 := x.fw.next(proto.TBrowserInput).(*proto.BrowserInput)
	if in2.Seq != in1.Seq+1 || in2.Events[0].Text != "日本語の入力" {
		t.Fatalf("%+v", in2)
	}
	liveSend(t, a, map[string]any{"t": "dialog", "accept": true, "text": "yes"})
	if in := x.fw.next(proto.TBrowserInput).(*proto.BrowserInput); in.Events[0].Kind != proto.InDialog || in.Events[0].Type != "accept" {
		t.Fatalf("%+v", in)
	}
	liveSend(t, a, map[string]any{"t": "tab", "id": "T2"})
	if in := x.fw.next(proto.TBrowserInput).(*proto.BrowserInput); in.Events[0].Kind != proto.InTab || in.Events[0].Text != "T2" {
		t.Fatalf("%+v", in)
	}
	// Malformed batches are refused at the hub.
	time.Sleep(liveRefuseGap)
	liveSend(t, a, map[string]any{"t": "input", "events": []map[string]any{{"k": "exec", "text": "rm"}}})
	if m := liveText(t, a, "input_refused"); m["reason"] != "bad_request" {
		t.Fatal(m)
	}
	// Paused while a credential is filled.
	_ = x.h.br.store.SetBusy(r.sub, r.bsid, "credential")
	time.Sleep(liveRefuseGap)
	liveSend(t, a, click)
	if m := liveText(t, a, "input_refused"); m["reason"] != proto.ControlPaused {
		t.Fatal(m)
	}
}

func TestLiveFramesReachViewer(t *testing.T) {
	r := newLiveRig(t)
	x := r.x
	a, _ := r.dial(t, x.c)
	liveText(t, a, "hello")
	nextCast(t, x)
	msg, _ := proto.EncodeMedia(proto.MediaFrame, proto.MediaHeader{BrowserSessionID: r.bsid, Seq: 1, Width: 2, Height: 2,
		DeviceWidth: 1280, DeviceHeight: 800, DPR: 1, URL: "https://a.example/?q=1"}, []byte("JPEG"))
	if err := x.fw.c.Write(context.Background(), websocket.MessageBinary, msg); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for {
		mt, b, err := a.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if mt == websocket.MessageBinary {
			_, h, p, err := proto.DecodeMedia(b)
			if err != nil || h.URL != "https://a.example/?q=1" || string(p) != "JPEG" {
				t.Fatal(h, err)
			}
			return
		}
	}
}

func TestBrowserDownloadAttach(t *testing.T) {
	r := newLiveRig(t)
	x := r.x
	s, err := x.h.store.Session(r.sid)
	if err != nil {
		t.Fatal(err)
	}
	bs, _ := x.h.br.store.Session(r.sub, r.bsid)
	x.h.cfg.Chat.MaxFileMB, x.h.cfg.Chat.UserQuotaMB = 10, 100
	body := []byte(strings.Repeat("line of the report\n", 100000)) // 1.9 MiB: two chunks
	sum := sha256.Sum256(body)
	worker := func(name string, data []byte, exe bool) {
		q := x.fw.next(proto.TBrowserQuery).(*proto.BrowserQuery)
		if q.Kind != proto.QueryDownload || q.BrowserSessionID != r.bsid || q.User != r.sub {
			t.Errorf("%+v", q)
		}
		for seq := int64(0); ; seq++ {
			n := min(len(data), proto.BlobChunk)
			last := n == len(data)
			m, _ := proto.EncodeMedia(proto.MediaBlob, proto.MediaHeader{RequestID: q.RequestID, Seq: seq, Last: last}, data[:n])
			_ = x.fw.c.Write(context.Background(), websocket.MessageBinary, m)
			data = data[n:]
			if last {
				break
			}
		}
		d, _ := json.Marshal(map[string]any{"download": brw.Download{ID: "g-1", Name: name, State: brw.DownloadDone,
			Host: "x.example", Executable: exe}})
		x.fw.send(&proto.BrowserResult{RequestID: q.RequestID, OK: true, Code: proto.BrowserOK, Data: d})
	}
	go worker("../report.txt", body, false)
	f, att, err := x.h.browserFetchDownload(context.Background(), s, bs, "g-1")
	if err != nil {
		t.Fatal(err)
	}
	if f.Name != "report.txt" || f.Mime != "text/plain; charset=utf-8" || f.Size != int64(len(body)) || f.Origin != "browser" ||
		f.SessionID != r.sid || att.Executable || hex.EncodeToString(sum[:]) == "" {
		t.Fatalf("%+v", f)
	}
	rows, _ := x.h.br.store.Downloads(r.sub, r.sid)
	if len(rows) != 1 || rows[0].State != "attached" || rows[0].FileID != f.ID {
		t.Fatalf("%+v", rows)
	}
	// An executable, by header or by the worker's flag, and an unreadable type are refused.
	go worker("setup.txt", []byte("MZ\x90\x00binary"), false)
	if _, att, err := x.h.browserFetchDownload(context.Background(), s, bs, "g-1"); err == nil || !att.Executable {
		t.Fatal("executable attached", err)
	}
	go worker("tool.exe", []byte("plain"), true)
	if _, _, err := x.h.browserFetchDownload(context.Background(), s, bs, "g-1"); err == nil || !strings.Contains(err.Error(), "executable") {
		t.Fatal(err)
	}
	go worker("archive.zip", []byte("PK\x03\x04zip"), false)
	if _, _, err := x.h.browserFetchDownload(context.Background(), s, bs, "g-1"); err == nil {
		t.Fatal("zip attached")
	}
	// Over the chat's file limit.
	x.h.cfg.Chat.MaxFileMB = 1
	go worker("big.txt", body, false)
	if _, _, err := x.h.browserFetchDownload(context.Background(), s, bs, "g-1"); err == nil {
		t.Fatal("over the limit")
	}
}

// A program or an archive is refused at once: the attach would refuse it after approval.
func TestBrowserDownloadExecutableNoCard(t *testing.T) {
	r := newLiveRig(t)
	x := r.x
	s, _ := x.h.store.Session(r.sid)
	bs, _ := x.h.br.store.Session(r.sub, r.bsid)
	for _, name := range []string{"setup.exe", "bundle.zip"} {
		id := proto.NewID()
		if err := x.h.br.store.PutDownload(brw.DownloadRow{ID: id, OwnerSub: r.sub, BrowserSessionID: r.bsid, SessionID: r.sid,
			Name: name, Host: "x.example", State: brw.DownloadDone}); err != nil {
			t.Fatal(err)
		}
		args, _ := json.Marshal(map[string]string{"id": id})
		res, err := x.h.browserDownloadAttach(context.Background(), s, bs, toolBrowserFiles, "download", args, id)
		if err == nil || res.Approval != nil || !strings.Contains(err.Error(), "quarantine") {
			t.Fatalf("%s: %+v %v", name, res, err)
		}
	}
}

// A download is attached only from its own chat's browser session, and only the
// machine asked can answer with its bytes.
func TestBrowserDownloadScopedToChatAndMachine(t *testing.T) {
	r := newLiveRig(t)
	x := r.x
	s, _ := x.h.store.Session(r.sid)
	bs, _ := x.h.br.store.Session(r.sub, r.bsid)
	var out map[string]any
	if st := x.do(t, "POST", "/api/sessions", map[string]any{"kind": "chat", "backend": "light", "browser": map[string]any{"on": true}}, &out); st != 201 {
		t.Fatal(st, out)
	}
	other := out["id"].(string)
	id := proto.NewID()
	if err := x.h.br.store.PutDownload(brw.DownloadRow{ID: id, OwnerSub: r.sub, BrowserSessionID: proto.NewID(), SessionID: other,
		Name: "report.pdf", Host: "x.example", State: brw.DownloadDone}); err != nil {
		t.Fatal(err)
	}
	args, _ := json.Marshal(map[string]string{"id": id})
	if _, err := x.h.browserDownloadAttach(context.Background(), s, bs, toolBrowserFiles, "download", args, id); err == nil ||
		!strings.Contains(err.Error(), "no such download") {
		t.Fatalf("another chat's download: %v", err)
	}
	if st := x.do(t, "POST", "/api/browser/downloads/"+id+"/attach", map[string]any{"session_id": r.sid}, nil); st != 404 {
		t.Fatalf("attached another chat's download into this one: %d", st)
	}
	ch, done := x.h.browserBlobs("req-1", x.mID)
	defer done()
	m, _ := proto.EncodeMedia(proto.MediaBlob, proto.MediaHeader{RequestID: "req-1", Seq: 0, Last: true}, []byte("forged"))
	x.h.onWorkerMedia(&workerConn{machineID: "another-machine"}, m)
	select {
	case b := <-ch:
		t.Fatalf("a chunk from another machine: %q", b)
	case <-time.After(100 * time.Millisecond):
	}
	x.h.onWorkerMedia(&workerConn{machineID: x.mID}, m)
	select {
	case <-ch:
	case <-time.After(time.Second):
		t.Fatal("the machine asked was not heard")
	}
}

func TestLiveMachineOfflineAndBack(t *testing.T) {
	r := newLiveRig(t)
	x := r.x
	a, _ := r.dial(t, x.c)
	liveText(t, a, "hello")
	nextCast(t, x)
	x.fw.c.Close(websocket.StatusNormalClosure, "")
	if m := liveText(t, a, "machine"); m["online"] != false {
		t.Fatal(m)
	}
	// A viewer that joins while the machine is away hears it at once.
	b, _ := r.dial(t, x.c)
	liveText(t, b, "hello")
	if m := liveText(t, b, "machine"); m["online"] != false {
		t.Fatal(m)
	}
	fw := dialWorker(t, x.srv.URL, x.tok)
	fw.send(&proto.Hello{Machine: "box", Projects: []string{"/proj/a"}, Capabilities: append(slices.Clone(allCaps), proto.CapBrowser)})
	for _, c := range []*websocket.Conn{a, b} {
		if m := liveText(t, c, "machine"); m["online"] != true {
			t.Fatal(m)
		}
	}
}
