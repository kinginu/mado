package hub

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/kinginu/mado/internal/proto"
)

// M40: the Files tab's hub side (DESIGN §40.2); the worker side is internal/worker/fsfiles_test.go.

// filesHub is a concierge hub whose worker offers caps, with one code session.
func filesHub(t *testing.T, caps ...string) (*conciergeHub, string) {
	x := newConciergeHub(t)
	x.fw.c.SetReadLimit(16 << 20) // the worker's (daemon.go)
	sid := proto.NewID()
	if err := x.store.CreateSession(Session{ID: sid, MachineID: x.mID, OwnerSub: "local", CWD: "/proj/a",
		ProfileName: "r", MainModel: "oc-a", Title: "code", State: proto.StateIdle}); err != nil {
		t.Fatal(err)
	}
	x.fw.send(&proto.Hello{Machine: "box", Capabilities: append([]string{proto.CapFS, proto.CapFSRead}, caps...), Projects: []string{"/proj"}, Roots: []string{"/proj"}})
	time.Sleep(100 * time.Millisecond)
	return x, sid
}

// call runs one request in the background while answer replies to the frames the worker gets.
func (x *conciergeHub) call(t *testing.T, c *http.Client, csrf, method, path string, body []byte, answer func(proto.Frame) *proto.FSResult) fileResp {
	t.Helper()
	ch := make(chan fileResp, 1)
	go func() {
		req, _ := http.NewRequest(method, x.srv.URL+path, bytes.NewReader(body))
		req.Header.Set("Origin", x.srv.URL)
		req.Header.Set("X-CSRF-Token", csrf)
		resp, err := c.Do(req)
		if err != nil {
			ch <- fileResp{}
			return
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		ch <- fileResp{resp.StatusCode, resp.Header, b}
	}()
	for {
		select {
		case r := <-ch:
			return r
		case f := <-x.fw.ch:
			if answer == nil {
				continue
			}
			if res := answer(f); res != nil {
				switch m := f.(type) {
				case *proto.FSWrite:
					res.RequestID = m.RequestID
				case *proto.FSList:
					res.RequestID = m.RequestID
				case *proto.FSRead:
					res.RequestID = m.RequestID
				}
				x.fw.send(res)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("%s %s: no answer", method, path)
		}
	}
}

func fileAudit(x *conciergeHub) []string {
	rows, _ := x.store.AuditFor("local", 50)
	var got []string
	for _, a := range rows {
		if strings.HasPrefix(a.Action, "file_") {
			got = append(got, a.Action+" "+a.Detail)
		}
	}
	return got
}

func TestFilesTabAccess(t *testing.T) {
	x, sid := filesHub(t) // fs_read only: an old worker
	if r := x.call(t, x.c, x.csrf, "GET", "/api/sessions/"+sid+"/files/list?path=.", nil, nil); r.status != 503 || !strings.Contains(string(r.body), "too old") {
		t.Fatalf("old worker list: %d %s", r.status, r.body)
	}
	if r := x.call(t, x.c, x.csrf, "POST", "/api/sessions/"+sid+"/files/upload?dir=.&name=a", []byte("a"), nil); r.status != 503 {
		t.Fatalf("old worker upload: %d %s", r.status, r.body)
	}
	x.fw.send(&proto.Hello{Machine: "box", Capabilities: []string{proto.CapFS, proto.CapFSRead, proto.CapFSList, proto.CapFSWrite}, Roots: []string{"/proj"}})
	time.Sleep(100 * time.Millisecond)
	never := func(f proto.Frame) *proto.FSResult { t.Errorf("a frame reached the worker: %T", f); return nil }

	// Another user's session: 404, and no frame.
	other := x.loginAs(t, "someone", false)
	var me struct{ CSRF string }
	resp, _ := other.Get(x.srv.URL + "/api/me")
	json.NewDecoder(resp.Body).Decode(&me)
	resp.Body.Close()
	if r := x.call(t, other, me.CSRF, "GET", "/api/sessions/"+sid+"/files/list?path=.", nil, never); r.status != 404 {
		t.Errorf("other user list: %d", r.status)
	}
	if r := x.call(t, other, me.CSRF, "POST", "/api/sessions/"+sid+"/files/upload?dir=.&name=a", []byte("a"), never); r.status != 404 {
		t.Errorf("other user upload: %d %s", r.status, r.body)
	}
	// A chat session: refused.
	chat := x.newChat(t, "", "")
	if r := x.call(t, x.c, x.csrf, "POST", "/api/sessions/"+chat+"/files/upload?inbox=1&name=a", []byte("a"), never); r.status != 400 {
		t.Errorf("chat upload: %d %s", r.status, r.body)
	}
	// Over the cap: refused before anything is relayed.
	big := make([]byte, proto.FSUploadMax+1)
	if r := x.call(t, x.c, x.csrf, "POST", "/api/sessions/"+sid+"/files/upload?dir=.&name=a", big, never); r.status != 413 {
		t.Errorf("too large: %d %s", r.status, r.body)
	}
	if got := fileAudit(x); len(got) != 0 {
		t.Errorf("audit rows for refusals: %q", got)
	}
}

func TestFilesTabUploadListDownload(t *testing.T) {
	x, sid := filesHub(t, proto.CapFSList, proto.CapFSWrite, proto.CapFSRange)
	base := "/api/sessions/" + sid

	// The listing is relayed with the session's cwd.
	r := x.call(t, x.c, x.csrf, "GET", base+"/files/list?path=.", nil, func(f proto.Frame) *proto.FSResult {
		m := f.(*proto.FSList)
		if m.CWD != "/proj/a" || m.Path != "." || m.SessionID != sid {
			t.Errorf("list frame %+v", m)
		}
		b, _ := json.Marshal(proto.FSListing{Path: "/proj/a", Entries: []proto.FSEntry{{Name: "a.txt", Kind: "file", Size: 1}}})
		return &proto.FSResult{OK: true, Data: b}
	})
	var l struct {
		Path      string
		Entries   []proto.FSEntry
		UploadMax int64 `json:"upload_max"`
		Writable  bool
	}
	json.Unmarshal(r.body, &l)
	if r.status != 200 || l.Path != "/proj/a" || len(l.Entries) != 1 || l.UploadMax != proto.FSUploadMax || !l.Writable {
		t.Fatalf("list: %d %s", r.status, r.body)
	}

	// An upload in pieces, the target named in the first.
	data := bytes.Repeat([]byte("abcdefgh"), proto.FSChunk/3)
	var got []byte
	r = x.call(t, x.c, x.csrf, "POST", base+"/files/upload?dir="+url.QueryEscape("/proj/a/sub")+"&name=x.bin", data, func(f proto.Frame) *proto.FSResult {
		m := f.(*proto.FSWrite)
		if (m.Off == 0) != (m.Name == "x.bin" && m.Dir == "/proj/a/sub" && m.CWD == "/proj/a") || m.Off != int64(len(got)) {
			t.Errorf("piece %d: %+v", m.Off, m)
		}
		got = append(got, m.Data...)
		b, _ := json.Marshal(proto.FSFile{Path: "/proj/a/sub/x.bin", Size: int64(len(got))})
		return &proto.FSResult{OK: true, Data: b}
	})
	if r.status != 201 || !bytes.Equal(got, data) || !strings.Contains(string(r.body), `"path":"/proj/a/sub/x.bin"`) {
		t.Fatalf("upload: %d %s, %d of %d bytes", r.status, r.body, len(got), len(data))
	}
	// The inbox: the reply names the path relative to the cwd.
	r = x.call(t, x.c, x.csrf, "POST", base+"/files/upload?inbox=1&name=d.png", []byte("png"), func(f proto.Frame) *proto.FSResult {
		if m := f.(*proto.FSWrite); !m.Inbox || m.Dir != "" {
			t.Errorf("inbox frame %+v", m)
		}
		b, _ := json.Marshal(proto.FSFile{Path: "/proj/a/.mado/inbox/d.png", Size: 3})
		return &proto.FSResult{OK: true, Data: b}
	})
	if r.status != 201 || !strings.Contains(string(r.body), `"rel":".mado/inbox/d.png"`) {
		t.Fatalf("inbox upload: %d %s", r.status, r.body)
	}
	// An existing name: 409 and no audit row.
	r = x.call(t, x.c, x.csrf, "POST", base+"/files/upload?dir=.&name=a.txt", []byte("x"), func(proto.Frame) *proto.FSResult {
		return &proto.FSResult{Code: proto.FSCodeExists, Error: "exists"}
	})
	if r.status != 409 {
		t.Fatalf("exists: %d %s", r.status, r.body)
	}

	// A download in pieces.
	file := bytes.Repeat([]byte("0123456789"), proto.FSChunk/4)
	r = x.call(t, x.c, x.csrf, "GET", base+"/file/download?path=big.bin", nil, func(f proto.Frame) *proto.FSResult {
		m := f.(*proto.FSRead)
		if !m.Download || m.Chunk != proto.FSChunk {
			t.Errorf("read frame %+v", m)
		}
		end := min(m.Offset+m.Chunk, int64(len(file)))
		b, _ := json.Marshal(proto.FSFile{Path: "/proj/a/big.bin", Size: int64(len(file)), Modified: "t", Bytes: file[m.Offset:end]})
		return &proto.FSResult{OK: true, Data: b}
	})
	if r.status != 200 || !bytes.Equal(r.body, file) || r.header.Get("Content-Length") != fmt.Sprint(len(file)) {
		t.Fatalf("download: %d, %d of %d bytes", r.status, len(r.body), len(file))
	}

	sum := func(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }
	want := []string{"file_download " + sid + " /proj/a/big.bin",
		fmt.Sprintf("file_upload %s /proj/a/.mado/inbox/d.png 3 sha256:%s", sid, sum([]byte("png"))),
		fmt.Sprintf("file_upload %s /proj/a/sub/x.bin %d sha256:%s", sid, len(data), sum(data))}
	if a := fileAudit(x); strings.Join(a, "|") != strings.Join(want, "|") {
		t.Errorf("audit\n got %q\nwant %q", a, want)
	}
}
