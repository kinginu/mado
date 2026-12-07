package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/kinginu/mado/internal/prompts"
	"github.com/kinginu/mado/internal/records"
	"github.com/kinginu/mado/internal/toolname"
)

// M26a: records (DESIGN §29).

func (x *chatHub) script(bodies ...string) {
	x.llm.mu.Lock()
	x.llm.script = append(x.llm.script, bodies...)
	x.llm.mu.Unlock()
}

func (x *chatHub) waitRequests(t *testing.T, n int) {
	t.Helper()
	waitFor(t, func() bool { return x.llm.count() >= n })
}

type apiRec struct {
	ID              int64
	Type            string
	TS              int64
	Time            string
	TZ              string
	Date            string
	Data            json.RawMessage
	Summary         string
	SourceKind      string `json:"source_kind"`
	SourceSessionID string `json:"source_session_id"`
	DeletedAt       int64  `json:"deleted_at"`
	Rev             int
	EditorKind      string `json:"editor_kind"`
}

func TestRecordsChatToolRoundTrip(t *testing.T) {
	x := newChatHub(t)
	if st := x.do(t, "PATCH", "/api/me", map[string]any{"timezone": "Asia/Tokyo"}, nil); st != 200 {
		t.Fatalf("set timezone %d", st)
	}
	x.script(
		toolStream("m1", "t1", toolname.RecordAdd, map[string]any{"type": "weight", "data": map[string]any{"kg": "72.4"}}),
		toolStream("m2", "t2", toolname.RecordAdd, map[string]any{"type": "weight", "data": map[string]any{"kg": 72.4}, "ts": "2026-11-22 07:30"}),
		toolStream("m3", "t3", toolname.RecordQuery, map[string]any{"type": "weight", "from": "2026-11-22", "to": "2026-11-22"}),
		chatStream("m4", "Recorded 72.4 kg."))
	if err := x.h.kb.store.SetTypeLabel(context.Background(), "local", "weight", "normal"); err != nil { // default ask
		t.Fatal(err)
	}
	sid := x.newChat(t, "glm-5.3", "")
	if st := x.do(t, "POST", "/api/sessions/"+sid+"/send", map[string]any{"text": "I weighed 72.4 kg this morning"}, nil); st != 202 {
		t.Fatalf("send %d", st)
	}
	x.h.runner.Wait(sid)
	x.waitRequests(t, 4)
	var names []string
	for _, tl := range x.llm.req(0)["tools"].([]any) {
		names = append(names, tl.(map[string]any)["name"].(string))
	}
	if !slices.Contains(names, toolname.RecordWrite) || !slices.Contains(names, toolname.RecordQuery) {
		t.Errorf("tools offered %v", names)
	}
	if u := lastUserText(x.llm.req(1)); !strings.Contains(u, `weight.kg: expected a number, got the string \"72.4\"`) {
		t.Errorf("the validation error did not reach the model: %s", u)
	}
	if u := lastUserText(x.llm.req(2)); !strings.Contains(u, `\"summary\":\"72.4 kg\"`) || !strings.Contains(u, `\"time\":\"2026-11-22T07:30:00+09:00\"`) {
		t.Errorf("record_add result %s", u)
	}
	if u := lastUserText(x.llm.req(3)); !strings.Contains(u, `records 1\ntype weight`) || !strings.Contains(u, `\n1|2026-11-22|07:30|72.4|`) {
		t.Errorf("record_query result %s", u)
	}
	var rec apiRec
	if st := x.getJSON(t, "/api/records/1", &rec); st != 200 {
		t.Fatalf("get %d", st)
	}
	if rec.SourceKind != "chat" || rec.SourceSessionID != sid || rec.EditorKind != "assistant" || rec.TZ != "Asia/Tokyo" || rec.Date != "2026-11-22" {
		t.Errorf("provenance %+v", rec)
	}
}

func TestRecordTypeProposalFlow(t *testing.T) {
	x := newChatHub(t)
	def := map[string]any{"name": "bp", "title": "Blood pressure", "fields": []any{
		map[string]any{"key": "systolic", "type": "integer", "required": true},
		map[string]any{"key": "diastolic", "type": "integer", "required": true}},
		"summary": "{systolic}/{diastolic} mmHg"}
	x.script(
		toolStream("m1", "t1", toolname.ProposeRecordType, map[string]any{"definition": def}),
		chatStream("m2", "I proposed a type."),
		// The turn on the approval note records the value.
		toolStream("m3", "t3", toolname.RecordAdd, map[string]any{"type": "bp", "data": map[string]any{"systolic": 121, "diastolic": 79}}),
		chatStream("m4", "Recorded."))
	sid := x.newChat(t, "glm-5.3", "")
	x.do(t, "POST", "/api/sessions/"+sid+"/send", map[string]any{"text": "track my blood pressure: 121/79"}, nil)
	x.h.runner.Wait(sid)
	x.waitRequests(t, 2)
	if u := lastUserText(x.llm.req(1)); !strings.Contains(u, "proposal_id: ") || !strings.Contains(u, "not active yet") {
		t.Errorf("propose result %s", u)
	}
	var r struct {
		Blocks []map[string]any `json:"blocks"`
	}
	x.getJSON(t, "/api/sessions/"+sid+"/blocks?before=0", &r)
	var card map[string]any
	for _, b := range r.Blocks {
		if b["kind"] == "record_type" {
			card = b
		}
	}
	if card == nil || card["text"] != "proposed record type: Blood pressure (bp)" {
		t.Fatalf("no record type card: %v", r.Blocks)
	}
	prop, _ := card["proposal"].(map[string]any)
	if prop == nil || prop["state"] != "proposed" || prop["id"] != card["proposal_id"] {
		t.Fatalf("card proposal %v", card)
	}
	pid := card["proposal_id"].(string)
	var list struct{ Proposals []records.Proposal }
	if x.getJSON(t, "/api/record-types/proposals", &list); len(list.Proposals) != 1 || list.Proposals[0].ID != pid {
		t.Fatalf("pending proposals %+v", list)
	}
	if st := x.getJSON(t, "/api/record-types/bp", nil); st != 404 {
		t.Errorf("the type is active before approval: %d", st)
	}
	// Another user can neither see nor decide it.
	bob := x.loginAs(t, "bob", false)
	var me struct{ CSRF string }
	apiDo(t, bob, x.srv.URL, "", "GET", "/api/me", nil, &me)
	if st := apiDo(t, bob, x.srv.URL, me.CSRF, "POST", "/api/record-types/proposals/"+pid, map[string]any{"decision": "approve"}, nil); st != 404 {
		t.Errorf("bob decided alice's proposal: %d", st)
	}
	if st := x.do(t, "POST", "/api/record-types/proposals/"+pid, map[string]any{"decision": "maybe"}, nil); st != 400 {
		t.Errorf("bad decision %d", st)
	}
	var p records.Proposal
	if st := x.do(t, "POST", "/api/record-types/proposals/"+pid, map[string]any{"decision": "approve"}, &p); st != 200 || p.State != "approved" {
		t.Fatalf("approve %d %+v", st, p)
	}
	if st := x.do(t, "POST", "/api/record-types/proposals/"+pid, map[string]any{"decision": "reject"}, nil); st != 409 {
		t.Errorf("decided twice: %d", st)
	}
	x.waitRequests(t, 4)
	x.h.runner.Wait(sid)
	if u := lastUserText(x.llm.req(2)); !strings.Contains(u, fmt.Sprintf(prompts.RecordTypeApproved, "bp", "Blood pressure")) {
		t.Errorf("approval note %s", u)
	}
	var types struct {
		Types []struct {
			Name    string
			Builtin bool
			Count   int
		}
	}
	x.getJSON(t, "/api/record-types", &types)
	found := false
	for _, ty := range types.Types {
		if ty.Name == "bp" && !ty.Builtin && ty.Count == 1 {
			found = true
		}
	}
	if !found {
		t.Errorf("types after approval %+v", types)
	}
	var recs struct{ Records []apiRec }
	x.getJSON(t, "/api/records?type=bp", &recs)
	if len(recs.Records) != 1 || recs.Records[0].Summary != "121/79 mmHg" {
		t.Errorf("recorded after approval %+v", recs)
	}
	audit, _ := x.store.AuditFor("local", 50)
	if !strings.Contains(auditActions(audit), "record_type_approve") {
		t.Errorf("audit %v", auditActions(audit))
	}
	// A rejection stores its note without a turn.
	x.script(toolStream("m5", "t5", toolname.ProposeRecordType, map[string]any{"definition": map[string]any{"name": "mood", "title": "Mood",
		"fields": []any{map[string]any{"key": "score", "type": "integer"}}}}), chatStream("m6", "Proposed."))
	x.do(t, "POST", "/api/sessions/"+sid+"/send", map[string]any{"text": "and my mood"}, nil)
	x.h.runner.Wait(sid)
	x.waitRequests(t, 6)
	x.getJSON(t, "/api/record-types/proposals", &list)
	if len(list.Proposals) != 1 {
		t.Fatalf("pending %+v", list)
	}
	if st := x.do(t, "POST", "/api/record-types/proposals/"+list.Proposals[0].ID, map[string]any{"decision": "reject"}, &p); st != 200 || p.State != "rejected" {
		t.Fatalf("reject %d %+v", st, p)
	}
	evs, _ := chatHost{x.h}.Events(sid)
	if last := string(evs[len(evs)-1].Raw); !strings.Contains(last, `"mado_note":"record_type"`) || !strings.Contains(last, fmt.Sprintf(prompts.RecordTypeRejected, "mood")) {
		t.Errorf("rejection note %s", last)
	}
	if x.llm.count() != 6 {
		t.Errorf("a rejection ran a turn: %d requests", x.llm.count())
	}
}

func auditActions(rows []AuditRow) string {
	var a []string
	for _, r := range rows {
		a = append(a, r.Action)
	}
	return strings.Join(a, ",")
}

func TestRecordsAPI(t *testing.T) {
	x := newChatHub(t)
	var me struct {
		Records         bool
		Timezone        string
		TimezoneDefault string `json:"timezone_default"`
	}
	x.getJSON(t, "/api/me", &me)
	if !me.Records || me.Timezone != "UTC" || me.TimezoneDefault != "UTC" {
		t.Errorf("/api/me %+v", me)
	}
	if st := x.do(t, "PATCH", "/api/me", map[string]any{"timezone": "Mars/Base"}, nil); st != 400 {
		t.Errorf("bad zone %d", st)
	}
	x.do(t, "PATCH", "/api/me", map[string]any{"timezone": "Asia/Tokyo"}, &me)
	if me.Timezone != "Asia/Tokyo" {
		t.Errorf("zone %+v", me)
	}

	// Types.
	bp := map[string]any{"name": "bp", "title": "BP", "fields": []any{map[string]any{"key": "sys", "type": "integer", "required": true}}}
	var ty map[string]any
	if st := x.do(t, "POST", "/api/record-types", bp, &ty); st != 201 || ty["builtin"] != false || ty["summary"] != "[{sys}]" {
		t.Fatalf("create type %d %v", st, ty)
	}
	if st := x.do(t, "POST", "/api/record-types", bp, nil); st != 400 {
		t.Errorf("created twice: %d", st)
	}
	if st := x.do(t, "POST", "/api/record-types", map[string]any{"name": "meal", "title": "M", "fields": []any{map[string]any{"key": "a", "type": "text"}}}, nil); st != 400 {
		t.Errorf("shadowed a built-in: %d", st)
	}
	var e struct{ Error string }
	if st := x.do(t, "POST", "/api/record-types", map[string]any{"name": "x1", "title": "X", "fields": []any{map[string]any{"key": "a", "type": "float"}}}, &e); st != 400 || !strings.Contains(e.Error, `type "float"`) {
		t.Errorf("invalid type %d %q", st, e.Error)
	}
	bp["title"] = "Blood pressure"
	if st := x.do(t, "PUT", "/api/record-types/bp", bp, &ty); st != 200 || ty["title"] != "Blood pressure" {
		t.Errorf("put %d %v", st, ty)
	}
	if st := x.do(t, "PUT", "/api/record-types/other", bp, nil); st != 400 {
		t.Errorf("rename %d", st)
	}
	if st := x.getJSON(t, "/api/record-types/weight", &ty); st != 200 || ty["builtin"] != true {
		t.Errorf("get builtin %d %v", st, ty)
	}
	if st := x.do(t, "DELETE", "/api/record-types/weight", nil, nil); st != 400 {
		t.Errorf("delete builtin %d", st)
	}

	// Records.
	var rec apiRec
	if st := x.do(t, "POST", "/api/records", map[string]any{"type": "weight", "data": map[string]any{"kg": 72.4}, "ts": "2026-11-20 07:00"}, &rec); st != 201 {
		t.Fatalf("create %d", st)
	}
	if rec.Date != "2026-11-20" || rec.TZ != "Asia/Tokyo" || rec.EditorKind != "user" || rec.SourceKind != "ui" || rec.Summary != "72.4 kg" || rec.Rev != 1 {
		t.Errorf("created %+v", rec)
	}
	if st := x.do(t, "POST", "/api/records", map[string]any{"type": "weight", "data": map[string]any{"kg": 999}}, &e); st != 400 || !strings.Contains(e.Error, "above the maximum 500") {
		t.Errorf("invalid record %d %q", st, e.Error)
	}
	if st := x.do(t, "POST", "/api/records", map[string]any{"type": "bp", "data": map[string]any{"sys": 120}, "date": "2026-11-22", "source_kind": "import"}, &rec); st != 201 || rec.EditorKind != "import" {
		t.Errorf("import %d %+v", st, rec)
	}
	if st := x.do(t, "POST", "/api/records", map[string]any{"type": "bp", "data": map[string]any{"sys": 1}, "source_kind": "chat"}, nil); st != 400 {
		t.Errorf("source_kind chat from the API: %d", st)
	}
	if st := x.do(t, "DELETE", "/api/record-types/bp", nil, nil); st != 409 {
		t.Errorf("delete type with records %d", st)
	}
	x.do(t, "POST", "/api/records", map[string]any{"type": "weight", "data": map[string]any{"kg": 71.6}, "ts": "2026-11-24T22:30:00Z"}, &rec)
	if rec.Date != "2026-11-25" {
		t.Errorf("RFC 3339 in Tokyo: %s", rec.Date)
	}
	var upd apiRec
	if st := x.do(t, "PATCH", "/api/records/1", map[string]any{"data": map[string]any{"kg": 73.1}, "date": "2026-11-21"}, &upd); st != 200 ||
		upd.Rev != 2 || upd.Date != "2026-11-21" || !strings.HasPrefix(upd.Time, "2026-11-21T07:00:00") || upd.Summary != "73.1 kg" {
		t.Errorf("patch %d %+v", st, upd)
	}
	if st := x.do(t, "PATCH", "/api/records/1", map[string]any{"data": map[string]any{"kg": "x"}}, nil); st != 400 {
		t.Errorf("bad patch %d", st)
	}
	var day struct {
		Date       string
		Records    []apiRec
		Prev, Next string
	}
	if st := x.getJSON(t, "/api/days/2026-11-22", &day); st != 200 || len(day.Records) != 1 || day.Prev != "2026-11-21" || day.Next != "2026-11-25" {
		t.Errorf("day %d %+v", st, day)
	}
	if st := x.getJSON(t, "/api/days/2026-11-31", nil); st != 400 {
		t.Errorf("bad day %d", st)
	}
	var agg records.AggResult
	if st := x.getJSON(t, "/api/records/aggregate?type=weight&fn=avg&field=kg&group=week", &agg); st != 200 || len(agg.Groups) != 2 ||
		agg.Groups[0].Period != "2026-11-16" || agg.Groups[0].Value != 73.1 || agg.Groups[1].Value != 71.6 {
		t.Errorf("aggregate %d %+v", st, agg)
	}
	if st := x.getJSON(t, "/api/records/aggregate?type=weight&fn=median&field=kg", nil); st != 400 {
		t.Errorf("bad aggregate %d", st)
	}
	var list struct {
		Records []apiRec
		More    bool
	}
	x.getJSON(t, "/api/records?type=weight&limit=1", &list)
	if len(list.Records) != 1 || !list.More || list.Records[0].Date != "2026-11-25" {
		t.Errorf("list newest first %+v", list)
	}
	x.getJSON(t, "/api/records?type=weight,bp&order=asc&from=2026-11-21&to=2026-11-22", &list)
	if len(list.Records) != 2 || list.Records[0].Type != "weight" || list.Records[1].Type != "bp" {
		t.Errorf("list asc %+v", list)
	}
	if st := x.do(t, "DELETE", "/api/records/1", nil, &upd); st != 200 || upd.DeletedAt == 0 {
		t.Errorf("delete %d %+v", st, upd)
	}
	x.getJSON(t, "/api/records?type=weight", &list)
	if len(list.Records) != 1 {
		t.Errorf("a deleted record is listed: %+v", list)
	}
	x.getJSON(t, "/api/records?type=weight&deleted=1", &list)
	if len(list.Records) != 2 {
		t.Errorf("deleted=1 %+v", list)
	}
	if st := x.do(t, "POST", "/api/records/1/restore", nil, &upd); st != 200 || upd.DeletedAt != 0 {
		t.Errorf("restore %d %+v", st, upd)
	}
	var revs struct {
		Revisions []struct {
			Rev        int
			Op         string
			Data       json.RawMessage
			Time       string
			EditorKind string `json:"editor_kind"`
		}
	}
	x.getJSON(t, "/api/records/1/revisions", &revs)
	if len(revs.Revisions) != 4 || revs.Revisions[0].Op != "create" || string(revs.Revisions[0].Data) != `{"kg":72.4}` ||
		revs.Revisions[1].Op != "update" || revs.Revisions[3].Op != "restore" || revs.Revisions[0].Time != "2026-11-20T07:00:00+09:00" {
		t.Errorf("revisions %+v", revs)
	}

	// Isolation: bob sees and changes none of it.
	bob := x.loginAs(t, "bob", false)
	var bme struct{ CSRF, Timezone string }
	apiDo(t, bob, x.srv.URL, "", "GET", "/api/me", nil, &bme)
	if bme.Timezone != "UTC" {
		t.Errorf("bob's zone %q", bme.Timezone)
	}
	for _, c := range []struct{ method, path string }{
		{"GET", "/api/records/1"}, {"PATCH", "/api/records/1"}, {"DELETE", "/api/records/1"}, {"POST", "/api/records/1/restore"},
		{"GET", "/api/records/1/revisions"}, {"GET", "/api/record-types/bp"}, {"PUT", "/api/record-types/bp"}, {"DELETE", "/api/record-types/bp"},
	} {
		var body any
		if c.method == "PATCH" {
			body = map[string]any{"data": map[string]any{"kg": 1}}
		}
		if c.method == "PUT" {
			body = bp
		}
		if st := apiDo(t, bob, x.srv.URL, bme.CSRF, c.method, c.path, body, nil); st != http.StatusNotFound {
			t.Errorf("bob %s %s: %d", c.method, c.path, st)
		}
	}
	var bl struct{ Records []apiRec }
	apiDo(t, bob, x.srv.URL, "", "GET", "/api/records", nil, &bl)
	var bd struct {
		Records    []apiRec
		Prev, Next string
	}
	apiDo(t, bob, x.srv.URL, "", "GET", "/api/days/2026-11-22", nil, &bd)
	if len(bl.Records) != 0 || len(bd.Records) != 0 || bd.Prev != "" || bd.Next != "" {
		t.Errorf("bob sees alice's records: %+v %+v", bl, bd)
	}
	if st := apiDo(t, bob, x.srv.URL, bme.CSRF, "POST", "/api/records", map[string]any{"type": "bp", "data": map[string]any{"sys": 1}}, nil); st != 404 {
		t.Errorf("bob wrote with alice's type: %d", st)
	}
	// Writes need the CSRF token.
	if st := apiDo(t, x.c, x.srv.URL, "", "POST", "/api/records", map[string]any{"type": "weight", "data": map[string]any{"kg": 70}}, nil); st != 403 {
		t.Errorf("no csrf %d", st)
	}
}

func TestRecordsDisabled(t *testing.T) {
	off := false
	x := newInboxHub(t, func(c *Config) { c.Records.Enabled = &off })
	for _, p := range []string{"/api/records", "/api/record-types", "/api/days/2026-11-22", "/api/records/aggregate?type=weight&fn=count"} {
		if st := x.getJSON(t, p, nil); st != 404 {
			t.Errorf("%s: %d", p, st)
		}
	}
	// The definitions stay the same bytes; a record call says the store is off.
	sid := x.newChat(t, "glm-5.3", "")
	s, _ := x.store.Session(sid)
	ts := &hubTools{h: x.h, c: x.h.sessionToolCtx(s)}
	if _, err := ts.Run(context.Background(), toolname.RecordWrite, json.RawMessage(`{"op":"add","type":"weight","data":{"kg":1}}`)); err == nil ||
		!strings.Contains(err.Error(), "not available") {
		t.Errorf("record_write while records are off: %v", err)
	}
}

func TestRecordsConfig(t *testing.T) {
	for body, want := range map[string]string{
		"[records]\ntimezone = \"Asia/Tokyo\"\n":   "",
		"[records]\ntimezone = \"Nowhere/City\"\n": "[records] timezone",
		"[records]\nenabled = false\n":             "",
		"[records]\ncolour = 1\n":                  "unknown keys",
	} {
		p := t.TempDir() + "/hub.toml"
		os.WriteFile(p, []byte("base_url = \"https://mado.example\"\n"+body), 0o600)
		c, err := LoadConfig(p)
		switch {
		case want == "" && err != nil:
			t.Errorf("%q: %v", body, err)
		case want != "" && (err == nil || !strings.Contains(err.Error(), want)):
			t.Errorf("%q: %v, want %q", body, err, want)
		case want == "" && strings.Contains(body, "Tokyo") && c.Records.Timezone != "Asia/Tokyo":
			t.Errorf("timezone %q", c.Records.Timezone)
		case want == "" && strings.Contains(body, "false") && *c.Records.Enabled:
			t.Error("enabled = false ignored")
		}
	}
}
