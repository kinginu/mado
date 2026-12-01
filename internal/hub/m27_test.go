package hub

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

// M27a: the location history (DESIGN §30).

type locDevice struct {
	Device struct {
		ID, Name, Kind string
		LastError      string `json:"last_error"`
		ErrorCount     int    `json:"error_count"`
		LastSeenAt     int64  `json:"last_seen_at"`
		RevokedAt      int64  `json:"revoked_at"`
		Points         int
	}
	Token         string
	OwnTracksURL  string `json:"owntracks_url"`
	OverlandURL   string `json:"overland_url"`
	OwnTracksLink string `json:"owntracks_config_link"`
	OverlandLink  string `json:"overland_setup_link"`
}

func (x *chatHub) newDevice(t *testing.T, name, kind string) locDevice {
	t.Helper()
	var d locDevice
	if st := x.do(t, "POST", "/api/loc/devices", map[string]any{"name": name, "kind": kind}, &d); st != 201 {
		t.Fatalf("create device %d", st)
	}
	return d
}

// post sends a phone request; auth is "basic", "bearer", "query" or "".
func (x *chatHub) post(t *testing.T, path, auth, tok, body string) (int, string, string) {
	t.Helper()
	u := x.srv.URL + path
	if auth == "query" {
		u += "?token=" + url.QueryEscape(tok)
	}
	req, _ := http.NewRequest("POST", u, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Limit-U", "user")
	req.Header.Set("X-Limit-D", "device")
	switch auth {
	case "basic":
		req.SetBasicAuth("whoever", tok)
	case "bearer":
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), resp.Header.Get("Content-Type")
}

func (x *chatHub) device(t *testing.T, id string) map[string]any {
	t.Helper()
	var r struct{ Devices []map[string]any }
	x.getJSON(t, "/api/loc/devices", &r)
	for _, d := range r.Devices {
		if d["id"] == id {
			return d
		}
	}
	t.Fatalf("no device %s", id)
	return nil
}

const (
	otLoc1  = `{"_type":"location","acc":5,"alt":41,"batt":78,"bs":1,"cog":270,"conn":"m","created_at":1763790012,"lat":35.681236,"lon":139.767125,"m":1,"tid":"AL","tst":1763790010,"vac":3,"vel":32,"topic":"owntracks/alice/iphone","motionactivities":["automotive"],"inregions":[],"inrids":[]}`
	otLoc2  = `{"_type":"location","lat":35.6586,"lon":139.7454,"tst":1763793600,"t":"p","acc":65,"batt":77,"bs":1,"m":1,"tid":"AL","topic":"owntracks/alice/iphone"}`
	otTrans = `{"_type":"transition","wtst":1700000000,"lat":35.6895,"lon":139.6917,"tst":1763794000,"acc":20,"tid":"AL","event":"enter","desc":"Home","t":"c","rid":"a1b2c3","topic":"owntracks/alice/iphone/event"}`
	olBatch = `{"locations":[{"type":"Feature","geometry":{"type":"Point","coordinates":[139.7671248,35.6812362]},"properties":{"timestamp":"2026-11-22T00:13:30Z","altitude":40,"speed":11.2,"course":181,"horizontal_accuracy":5,"vertical_accuracy":3,"speed_accuracy":0.5,"course_accuracy":10,"motion":["driving"],"battery_state":"unplugged","battery_level":0.78,"wifi":"","wifi_bssid":"","device_id":"iphone"}}],"trip":{"distance":5210,"mode":"train","start":"2026-11-22T00:01:02Z","start_location":{},"current_location":{}}}`
)

func TestLocOwnTracksEndpoint(t *testing.T) {
	x := newChatHub(t)
	d := x.newDevice(t, "Alice's iPhone", "owntracks")
	if !strings.HasPrefix(d.Token, "mloc_") || d.OwnTracksURL != x.srv.URL+"/api/loc/owntracks" ||
		!strings.HasPrefix(d.OwnTracksLink, "owntracks:///config?inline=") || !strings.HasPrefix(d.OverlandLink, "overland://setup?") {
		t.Fatalf("device %+v", d)
	}
	cases := []struct {
		name, auth, tok, body string
		status                int
		resp                  string
	}{
		{"basic", "basic", d.Token, otLoc1, 200, "[]"},
		{"bearer", "bearer", d.Token, otLoc2, 200, "[]"},
		{"query", "query", d.Token, otTrans, 200, "[]"},
		{"empty body", "basic", d.Token, "", 200, "[]"},
		{"unknown type", "basic", d.Token, `{"_type":"card","name":"A"}`, 200, "[]"},
		{"no token", "", "", otLoc1, 401, ""},
		{"wrong token", "basic", d.Token + "x", otLoc1, 401, ""},
		{"wrong id", "bearer", "mloc_0000000000000000_abc", otLoc1, 401, ""},
	}
	for _, c := range cases {
		st, body, ct := x.post(t, "/api/loc/owntracks", c.auth, c.tok, c.body)
		if st != c.status || (c.resp != "" && (body != c.resp || ct != "application/json")) {
			t.Errorf("%s: %d %q %s", c.name, st, body, ct)
		}
	}
	dv := x.device(t, d.Device.ID)
	if dv["points"].(float64) != 2 || dv["last_error"] != "" || dv["last_seen_at"].(float64) == 0 {
		t.Errorf("device after good requests %v", dv)
	}
	// A malformed message is acknowledged (a 4xx would make the app drop it anyway) and noted.
	if st, body, _ := x.post(t, "/api/loc/owntracks", "basic", d.Token, `{"_type":"location","lat":"x"}`); st != 200 || body != "[]" {
		t.Errorf("malformed %d %s", st, body)
	}
	if dv := x.device(t, d.Device.ID); !strings.Contains(dv["last_error"].(string), "a message was ignored") || dv["error_count"].(float64) != 1 {
		t.Errorf("malformed not noted %v", dv)
	}
	// Encrypted payloads: 503, so the app keeps them, and a hint for the user.
	if st, _, _ := x.post(t, "/api/loc/owntracks", "basic", d.Token, `{"_type":"encrypted","data":"AAAA"}`); st != 503 {
		t.Errorf("encrypted %d", st)
	}
	if dv := x.device(t, d.Device.ID); !strings.Contains(dv["last_error"].(string), "encryption") {
		t.Errorf("encryption not noted %v", dv)
	}
	// A waypoint becomes a place once.
	wp := `{"_type":"waypoint","desc":"Office","lat":35.68,"lon":139.76,"rad":120,"tst":1763790000,"rid":"r1"}`
	x.post(t, "/api/loc/owntracks", "basic", d.Token, wp)
	x.post(t, "/api/loc/owntracks", "basic", d.Token, wp)
	var pl struct{ Places []map[string]any }
	x.getJSON(t, "/api/loc/places", &pl)
	if len(pl.Places) != 1 || pl.Places[0]["name"] != "Office" || pl.Places[0]["radius_m"].(float64) != 120 {
		t.Errorf("places %v", pl.Places)
	}
	// Re-sent points are not stored twice; a thinned one is not stored at all.
	x.post(t, "/api/loc/owntracks", "basic", d.Token, otLoc1)
	x.post(t, "/api/loc/owntracks", "basic", d.Token, strings.Replace(otLoc1, `"tst":1763790010`, `"tst":1763790015`, 1))
	if dv := x.device(t, d.Device.ID); dv["points"].(float64) != 2 {
		t.Errorf("dedupe/thinning: %v", dv["points"])
	}
	// Revoked: 401.
	if st := x.do(t, "POST", "/api/loc/devices/"+d.Device.ID+"/revoke", nil, nil); st != 200 {
		t.Fatalf("revoke %d", st)
	}
	if st, _, _ := x.post(t, "/api/loc/owntracks", "basic", d.Token, otLoc2); st != 401 {
		t.Errorf("revoked device %d", st)
	}
	// Feature off: 503 for phones, 404 for the browser.
	l := x.h.loc
	x.h.loc = nil
	st, _, _ := x.post(t, "/api/loc/owntracks", "basic", d.Token, otLoc2)
	st2 := x.getJSON(t, "/api/loc/status", nil)
	x.h.loc = l
	if st != 503 || st2 != 404 {
		t.Errorf("disabled: %d %d", st, st2)
	}
}

func TestLocOverlandEndpoint(t *testing.T) {
	x := newChatHub(t)
	d := x.newDevice(t, "iphone", "overland")
	for _, c := range []struct {
		name, auth, tok, body string
		status                int
		resp                  string
	}{
		{"batch", "bearer", d.Token, olBatch, 200, `{"result":"ok"}`},
		{"empty batch", "bearer", d.Token, `{"locations":[]}`, 200, `{"result":"ok"}`},
		{"query token", "query", d.Token, `{"locations":[]}`, 200, `{"result":"ok"}`},
		{"basic", "basic", d.Token, `{"locations":[]}`, 200, `{"result":"ok"}`},
		{"not a batch", "bearer", d.Token, `[1]`, 400, ""},
		{"no token", "", "", olBatch, 401, ""},
	} {
		st, body, _ := x.post(t, "/api/loc/overland", c.auth, c.tok, c.body)
		if st != c.status || (c.resp != "" && body != c.resp) {
			t.Errorf("%s: %d %q", c.name, st, body)
		}
	}
	if dv := x.device(t, d.Device.ID); dv["points"].(float64) != 1 {
		t.Errorf("points %v", dv)
	}
}

// overlandDay is a morning as one Overland batch: home, a walk, the gym.
func overlandDay(day time.Time) string {
	home, gym := [2]float64{35.6812, 139.7671}, [2]float64{35.6920, 139.7671}
	var fs []string
	add := func(t time.Time, lat, lon float64) {
		fs = append(fs, fmt.Sprintf(`{"type":"Feature","geometry":{"type":"Point","coordinates":[%.7f,%.7f]},"properties":{"timestamp":"%s","horizontal_accuracy":8,"speed":-1}}`,
			lon, lat, t.UTC().Format(time.RFC3339)))
	}
	for i := 0; i <= 60; i++ {
		add(day.Add(8*time.Hour+time.Duration(i)*time.Minute), home[0]+float64(i%3)*0.00005, home[1])
	}
	for i := 1; i < 30; i++ {
		f := float64(i) / 30
		add(day.Add(9*time.Hour+time.Duration(i)*30*time.Second), home[0]+f*(gym[0]-home[0]), home[1])
	}
	for i := 0; i <= 60; i++ {
		add(day.Add(9*time.Hour+15*time.Minute+time.Duration(i)*time.Minute), gym[0]+float64(i%3)*0.00005, gym[1])
	}
	return `{"locations":[` + strings.Join(fs, ",") + `]}`
}

type locDay struct {
	Date, Timezone string
	Path           [][3]float64
	Points         int
	Stays, Trips   []apiRec
	Bbox           *bbox
	Places         []map[string]any
	Prev, Next     string
}

func TestLocDayDetectionAndUserEdits(t *testing.T) {
	x := newChatHub(t)
	x.do(t, "PATCH", "/api/me", map[string]any{"timezone": "Asia/Tokyo"}, nil)
	d := x.newDevice(t, "iphone", "overland")
	day := time.Date(2026, 11, 22, 0, 0, 0, 0, time.FixedZone("JST", 9*3600))
	if st, body, _ := x.post(t, "/api/loc/overland", "bearer", d.Token, overlandDay(day)); st != 200 {
		t.Fatalf("batch %d %s", st, body)
	}
	x.h.flushDetection()
	var dd locDay
	if st := x.getJSON(t, "/api/loc/days/2026-11-22", &dd); st != 200 {
		t.Fatalf("day %d", st)
	}
	if dd.Timezone != "Asia/Tokyo" || len(dd.Stays) != 2 || len(dd.Trips) != 1 || dd.Trips[0].Type != "trip" || dd.Bbox == nil ||
		len(dd.Path) < 2 || len(dd.Path) > 2000 || dd.Points != 151 {
		t.Fatalf("day %+v", dd)
	}
	if dd.Bbox.MinLat > 35.6813 || dd.Bbox.MaxLat < 35.6919 {
		t.Errorf("bbox %+v", dd.Bbox)
	}
	if dd.Stays[0].Date != "2026-11-22" || dd.Stays[0].SourceKind != "job" || dd.Stays[0].EditorKind != "job" ||
		!strings.HasPrefix(dd.Stays[0].Time, "2026-11-22T08:00:00+09:00") {
		t.Errorf("stay %+v", dd.Stays[0])
	}
	var trip map[string]any
	json.Unmarshal(dd.Trips[0].Data, &trip)
	if trip["mode"] != "walking" {
		t.Errorf("trip %v", trip)
	}
	// The stays are records: the per-day records page lists them.
	var rd struct{ Records []apiRec }
	x.getJSON(t, "/api/days/2026-11-22", &rd)
	if len(rd.Records) != 3 {
		t.Errorf("records day %d", len(rd.Records))
	}
	// Naming the home stay creates a place that relabels the stay and the walk.
	var sd map[string]any
	json.Unmarshal(dd.Stays[0].Data, &sd)
	var pr struct {
		Place      map[string]any
		Relabelled int
	}
	if st := x.do(t, "POST", "/api/loc/places", map[string]any{"name": "Home", "lat": sd["lat"], "lon": sd["lon"], "kind": "home"}, &pr); st != 201 || pr.Relabelled != 2 {
		t.Errorf("place %d %+v", st, pr)
	}
	x.getJSON(t, "/api/loc/days/2026-11-22", &dd)
	if !strings.HasPrefix(dd.Stays[0].Summary, "Home · ") || len(dd.Places) != 1 || !strings.Contains(string(dd.Trips[0].Data), `"from_place":"Home"`) {
		t.Errorf("relabelled day: %s %v %s", dd.Stays[0].Summary, dd.Places, dd.Trips[0].Data)
	}
	// The user renames the gym stay; a rebuild leaves it, and the rest is unchanged.
	gymID := dd.Stays[1].ID
	if st := x.do(t, "PATCH", fmt.Sprintf("/api/records/%d", gymID), map[string]any{"data": map[string]any{"place": "Gold's Gym"}}, nil); st != 200 {
		t.Fatalf("patch %d", st)
	}
	var rb struct{ Stats map[string]int }
	if st := x.do(t, "POST", "/api/loc/rebuild", map[string]any{"from": "2026-11-22", "to": "2026-11-22"}, &rb); st != 200 {
		t.Fatalf("rebuild %d", st)
	}
	if rb.Stats["created"]+rb.Stats["updated"]+rb.Stats["deleted"] != 0 || rb.Stats["unchanged"] != 2 {
		t.Errorf("rebuild stats %v", rb.Stats)
	}
	var g apiRec
	x.getJSON(t, fmt.Sprintf("/api/records/%d", gymID), &g)
	if !strings.Contains(string(g.Data), "Gold's Gym") || g.EditorKind != "user" {
		t.Errorf("user edit lost: %s %s", g.Data, g.EditorKind)
	}
	// Bob sees nothing of it.
	bob := x.loginAs(t, "bob", false)
	var me struct{ CSRF string }
	apiDo(t, bob, x.srv.URL, "", "GET", "/api/me", nil, &me)
	var bd locDay
	apiDo(t, bob, x.srv.URL, me.CSRF, "GET", "/api/loc/days/2026-11-22", nil, &bd)
	if len(bd.Stays)+len(bd.Trips)+len(bd.Path)+len(bd.Places) != 0 || bd.Points != 0 {
		t.Errorf("bob's day %+v", bd)
	}
	var bdev struct{ Devices []any }
	apiDo(t, bob, x.srv.URL, me.CSRF, "GET", "/api/loc/devices", nil, &bdev)
	if len(bdev.Devices) != 0 {
		t.Error("bob sees alice's devices")
	}
	pid := int(pr.Place["id"].(float64))
	if st := apiDo(t, bob, x.srv.URL, me.CSRF, "PATCH", fmt.Sprintf("/api/loc/places/%d", pid), map[string]any{"name": "x"}, nil); st != 404 {
		t.Errorf("bob patches alice's place: %d", st)
	}
	if st := apiDo(t, bob, x.srv.URL, me.CSRF, "DELETE", "/api/loc/devices/"+d.Device.ID, nil, nil); st != 404 {
		t.Errorf("bob deletes alice's device: %d", st)
	}
	apiDo(t, bob, x.srv.URL, me.CSRF, "DELETE", "/api/loc/data?all=1", nil, nil)
	var st struct{ Points int }
	x.getJSON(t, "/api/loc/status", &st)
	if st.Points != 151 {
		t.Errorf("bob's delete reached alice: %d", st.Points)
	}
	// Deleting the day removes points and records for good.
	var del struct{ Points, Records int }
	if s := x.do(t, "DELETE", "/api/loc/data?from=2026-11-22", nil, &del); s != 200 || del.Points != 151 || del.Records != 3 {
		t.Errorf("delete %d %+v", s, del)
	}
	if s := x.getJSON(t, fmt.Sprintf("/api/records/%d", gymID), nil); s != 404 {
		t.Errorf("deleted record still there: %d", s)
	}
}

func (x *chatHub) uploadImport(t *testing.T, files map[string]string) (int, []map[string]any) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for name, body := range files {
		fw, _ := mw.CreateFormFile("file", name)
		fw.Write([]byte(body))
	}
	mw.Close()
	req, _ := http.NewRequest("POST", x.srv.URL+"/api/loc/imports", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Origin", x.srv.URL)
	req.Header.Set("X-CSRF-Token", x.csrf)
	resp, err := x.c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out struct{ Imports []map[string]any }
	json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out.Imports
}

func (x *chatHub) waitImports(t *testing.T) []map[string]any {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		var r struct{ Imports []map[string]any }
		x.getJSON(t, "/api/loc/imports", &r)
		busy := false
		for _, m := range r.Imports {
			busy = busy || m["state"] == "queued" || m["state"] == "running"
		}
		if !busy {
			return r.Imports
		}
	}
	t.Fatal("the imports did not finish")
	return nil
}

const iosExport = `[{"endTime":"2023-12-27T13:39:37+01:00","startTime":"2023-12-27T13:32:18+01:00","activity":{"end":"geo:55.6054870,24.7648727","topCandidate":{"type":"in passenger vehicle","probability":"0.000000"},"distanceMeters":"1881.000000","start":"geo:55.5963490,24.7405147"}},
 {"endTime":"2023-12-28T05:43:23+01:00","startTime":"2023-12-27T13:39:37+01:00","visit":{"hierarchyLevel":"0","topCandidate":{"probability":"0.950077","semanticType":"Home","placeID":"ChIJ46eCM-OjU0YRApSt64ssrck","placeLocation":"geo:55.6058430,24.7647107"},"probability":"0.950000"}},
 {"endTime":"2025-07-29T15:00:00.000Z","startTime":"2025-07-29T13:00:00.000Z","timelinePath":[{"point":"geo:29.725358,-95.482259","durationMinutesOffsetFromStartTime":"1"}]}]`

func TestLocGoogleImport(t *testing.T) {
	x := newChatHub(t)
	st, ims := x.uploadImport(t, map[string]string{"location-history.json": iosExport})
	if st != 202 || len(ims) != 1 || ims[0]["state"] != "queued" || ims[0]["size"].(float64) != float64(len(iosExport)) {
		t.Fatalf("upload %d %v", st, ims)
	}
	got := x.waitImports(t)
	m := got[0]
	if m["state"] != "done" || m["format"] != "google_ios" || m["visits"].(float64) != 1 || m["activities"].(float64) != 1 ||
		m["points"].(float64) != 1 || m["bytes_done"] != m["size"] {
		t.Fatalf("import %v", m)
	}
	var d locDay
	x.getJSON(t, "/api/loc/days/2023-12-27", &d)
	if len(d.Stays) != 1 || len(d.Trips) != 1 || d.Stays[0].SourceKind != "import" || !strings.HasPrefix(d.Stays[0].Summary, "Home · ") {
		t.Errorf("imported day %+v", d)
	}
	if d.Next != "2023-12-28" && d.Next != "2025-07-29" {
		t.Errorf("next %q", d.Next)
	}
	// The same file again is recognized; a renamed copy with a changed byte adds nothing.
	_, ims = x.uploadImport(t, map[string]string{"again.json": iosExport})
	if len(ims) != 1 || ims[0]["state"] != "duplicate" {
		t.Errorf("re-upload %v", ims)
	}
	x.uploadImport(t, map[string]string{"copy.json": iosExport + "\n"})
	got = x.waitImports(t)
	if got[0]["state"] != "done" || got[0]["points"].(float64) != 0 {
		t.Errorf("copy %v", got[0])
	}
	var rs struct{ Records []apiRec }
	x.getJSON(t, "/api/records?type=stay,trip", &rs)
	if len(rs.Records) != 2 {
		t.Errorf("records after re-import: %d", len(rs.Records))
	}
	// A file that is not an export fails with a reason.
	x.uploadImport(t, map[string]string{"notes.json": `{"hello":"world"}`})
	got = x.waitImports(t)
	if got[0]["state"] != "failed" || !strings.Contains(got[0]["error"].(string), "not a Google Timeline export") {
		t.Errorf("bad file %v", got[0])
	}
	var status struct {
		Points, Stays, Trips int
		FirstTS              int64 `json:"first_ts"`
	}
	x.getJSON(t, "/api/loc/status", &status)
	if status.Points != 1 || status.Stays != 1 || status.Trips != 1 || math.Abs(float64(status.FirstTS-time.Date(2025, 7, 29, 13, 1, 0, 0, time.UTC).UnixMilli())) > 0 {
		t.Errorf("status %+v", status)
	}
	// Everything goes.
	if st := x.do(t, "DELETE", "/api/loc/data?all=1", nil, nil); st != 200 {
		t.Fatal(st)
	}
	x.getJSON(t, "/api/loc/status", &status)
	var pl struct{ Places []any }
	x.getJSON(t, "/api/loc/places", &pl)
	if status.Points+status.Stays+status.Trips+len(pl.Places) != 0 {
		t.Errorf("after delete all %+v %v", status, pl)
	}
}
