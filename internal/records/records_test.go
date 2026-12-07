package records

import (
	"database/sql"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

func newStore(t *testing.T) *Store {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(t.TempDir(), "r.db")+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1) // as the hub does: a query inside a transaction would deadlock
	t.Cleanup(func() { db.Close() })
	if err := Migrate(db); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(db); err != nil { // idempotent
		t.Fatal(err)
	}
	return &Store{DB: db}
}

func mustType(t *testing.T, js string) *Type {
	t.Helper()
	ty, err := ParseType([]byte(js))
	if err != nil {
		t.Fatal(err)
	}
	if err := ty.Validate(); err != nil {
		t.Fatal(err)
	}
	return ty
}

const bpType = `{"name":"bp","title":"Blood pressure","fields":[
  {"key":"systolic","type":"integer","unit":"mmHg","required":true,"min":40,"max":300},
  {"key":"diastolic","type":"integer","unit":"mmHg","required":true,"min":20,"max":200},
  {"key":"arm","type":"enum","values":["left","right"]},
  {"key":"note","type":"text"}],
 "views":{"chart":{"fields":["systolic","diastolic"]}},
 "summary":"{systolic}/{diastolic} mmHg[ ({arm})][ · {note}]"}`

func TestBuiltinsLoad(t *testing.T) {
	want := []string{"attempt", "chat_digest", "meal", "person", "stay", "trip", "weight", "work", "workout"}
	var got []string
	for _, b := range Builtins() {
		got = append(got, b.Name)
		if !b.Builtin || len(b.Views.Columns) == 0 {
			t.Errorf("%s: builtin %v columns %v", b.Name, b.Builtin, b.Views.Columns)
		}
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("builtins %v", got)
	}
	if Builtin("meal").Views.Chart.Agg != "sum" || Builtin("weight").field("kg").Label != "Weight" {
		t.Error("builtin fields not decoded")
	}
}

func TestDefinitionValidation(t *testing.T) {
	ty := mustType(t, bpType)
	if ty.Fields[3].Label != "note" || ty.Views.Chart.Agg != "avg" || len(ty.Views.Columns) != 4 {
		t.Errorf("defaults not filled: %+v", ty)
	}
	if d := mustType(t, `{"name":"mood","title":"Mood","fields":[{"key":"score","type":"integer","unit":"pt"},{"key":"why","type":"text"}]}`); d.Summary != `[{score} pt][ · {why}]` {
		t.Errorf("default summary %q", d.Summary)
	}
	bad := map[string]string{
		`{"name":"X","title":"t","fields":[{"key":"a","type":"text"}]}`:                                                                                                                       "name",
		`{"name":"proposals","title":"t","fields":[{"key":"a","type":"text"}]}`:                                                                                                               "reserved",
		`{"name":"ok","title":"","fields":[{"key":"a","type":"text"}]}`:                                                                                                                       "title",
		`{"name":"ok","title":"t","fields":[]}`:                                                                                                                                               "at least one field",
		`{"name":"ok","title":"t","fields":[{"key":"a","type":"float"}]}`:                                                                                                                     `type "float"`,
		`{"name":"ok","title":"t","fields":[{"key":"a","type":"text"},{"key":"a","type":"text"}]}`:                                                                                            "twice",
		`{"name":"ok","title":"t","fields":[{"key":"a","type":"enum"}]}`:                                                                                                                      "enum needs",
		`{"name":"ok","title":"t","fields":[{"key":"a","type":"text","min":1}]}`:                                                                                                              "min and max",
		`{"name":"ok","title":"t","fields":[{"key":"a","type":"number","min":5,"max":1}]}`:                                                                                                    "greater",
		`{"name":"ok","title":"t","fields":[{"key":"a","type":"text","unit":"kg"}]}`:                                                                                                          "unit",
		`{"name":"ok","title":"t","fields":[{"key":"a","type":"list"}]}`:                                                                                                                      "needs of",
		`{"name":"ok","title":"t","fields":[{"key":"a","type":"list","of":"object"}]}`:                                                                                                        "scalar",
		`{"name":"ok","title":"t","fields":[{"key":"a","type":"object"}]}`:                                                                                                                    "needs fields",
		`{"name":"ok","title":"t","fields":[{"key":"a","type":"text","values":["x"]}]}`:                                                                                                       "values are for enums",
		`{"name":"ok","title":"t","fields":[{"key":"a","type":"text"}],"views":{"columns":["b"]}}`:                                                                                            "columns",
		`{"name":"ok","title":"t","fields":[{"key":"a","type":"text"}],"views":{"chart":{"fields":["a"]}}}`:                                                                                   "chart",
		`{"name":"ok","title":"t","fields":[{"key":"a","type":"text"}],"summary":"{b}"}`:                                                                                                      "does not name",
		`{"name":"ok","title":"t","fields":[{"key":"a","type":"text"}],"summary":"[{a}"}`:                                                                                                     "[ without ]",
		`{"name":"ok","title":"t","fields":[{"key":"l","type":"list","fields":[{"key":"x","type":"text"}]}],"summary":"{l}"}`:                                                                 "list of objects",
		`{"name":"ok","title":"t","fields":[{"key":"o","type":"object","fields":[{"key":"p","type":"object","fields":[{"key":"q","type":"object","fields":[{"key":"r","type":"text"}]}]}]}]}`: "levels",
	}
	for js, want := range bad {
		ty, err := ParseType([]byte(js))
		if err == nil {
			err = ty.Validate()
		}
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want %q", js, err, want)
		}
	}
	if _, err := ParseType([]byte(`{"name":"ok","title":"t","fields":[],"colour":"red"}`)); err == nil || !strings.Contains(err.Error(), "colour") {
		t.Errorf("unknown key: %v", err)
	}
	if ty, err := ParseType([]byte(`"{\"name\":\"ok\",\"title\":\"t\",\"fields\":[{\"key\":\"a\",\"type\":\"text\"}]}"`)); err != nil || ty.Name != "ok" {
		t.Errorf("definition as a JSON string: %v", err)
	}
}

func TestDataValidation(t *testing.T) {
	meal := Builtin("meal")
	ok, err := meal.ValidateData(json.RawMessage(`{"meal":"lunch","items":[{"name":"ramen","kcal":650,"protein_g":25.5},{"name":"gyoza","amount":"6 pieces"}],"kcal":900,"note":null}`))
	if err != nil {
		t.Fatal(err)
	}
	if string(ok) != `{"items":[{"kcal":650,"name":"ramen","protein_g":25.5},{"amount":"6 pieces","name":"gyoza"}],"kcal":900,"meal":"lunch"}` {
		t.Errorf("normalized %s", ok)
	}
	if s := meal.RenderSummary(ok); s != "lunch: ramen, gyoza · 900 kcal" {
		t.Errorf("summary %q", s)
	}
	wo := Builtin("workout")
	d, err := wo.ValidateData(json.RawMessage(`{"kind":"gym","duration":"1h15m","exercises":[{"name":"squat","sets":[{"reps":5,"weight_kg":100},{"reps":5,"weight_kg":100,"duration_s":"0:01:30"}]},{"name":"plank","sets":[{"duration_s":60}]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(d), `"duration":4500`) || !strings.Contains(string(d), `"duration_s":90`) {
		t.Errorf("durations not normalized: %s", d)
	}
	if s := wo.RenderSummary(d); s != "gym · 1h15m: squat, plank" {
		t.Errorf("summary %q", s)
	}
	bad := []struct {
		ty         *Type
		data, want string
	}{
		{meal, `{"meal":"brunch"}`, "meal.meal: expected one of breakfast, lunch, dinner, snack"},
		{meal, `{"items":[]}`, "meal.meal: required"},
		{meal, `{"meal":"lunch","kcals":3}`, `meal: unknown field "kcals"; the fields are: meal, items, kcal, photo_file_ids, note`},
		{meal, `{"meal":"lunch","items":[{"name":"a"},{"name":"b","kcal":"120"}]}`, `meal.items[1].kcal: expected a number, got the string "120"`},
		{meal, `{"meal":"lunch","items":[{"kcal":1}]}`, "meal.items[0].name: required"},
		{meal, `{"meal":"lunch","items":[{"name":"a","x":1}]}`, `meal.items[0]: unknown field "x"`},
		{meal, `{"meal":"lunch","items":"ramen"}`, "meal.items: expected a list"},
		{meal, `{"meal":"lunch","items":["ramen"]}`, "meal.items[0]: expected an object with name, amount, kcal, protein_g"},
		{meal, `{"meal":"lunch","kcal":-1}`, "meal.kcal: -1 is below the minimum 0"},
		{meal, `{"meal":"lunch","photo_file_ids":[1]}`, "meal.photo_file_ids[0]: expected a string"},
		{wo, `{"kind":"gym","exercises":[{"name":"x","sets":[{"reps":2.5}]}]}`, "workout.exercises[0].sets[0].reps: expected a whole number"},
		{wo, `{"kind":"gym","duration":"soon"}`, "workout.duration: expected a duration"},
		{wo, `{"kind":"gym","duration":90000}`, "above the maximum 86400 seconds"},
		{Builtin("weight"), `[1]`, "data must be a JSON object"},
		{Builtin("weight"), `{"kg":true}`, "weight.kg: expected a number, got a boolean"},
	}
	for _, c := range bad {
		_, err := c.ty.ValidateData(json.RawMessage(c.data))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want %q", c.data, err, c.want)
		}
	}
	obj := mustType(t, `{"name":"trip","title":"Trip","fields":[{"key":"place","type":"object","required":true,"fields":[
		{"key":"city","type":"text","required":true},{"key":"arrive","type":"date"},{"key":"at","type":"time"}]},
		{"key":"tags","type":"list","of":"enum","values":["work","fun"]},{"key":"booked","type":"bool"}],
		"summary":"{place.city}[ {place.arrive}][ {place.at}][ ({tags})][ booked: {booked}][ #{#tags}]"}`)
	d, err = obj.ValidateData(json.RawMessage(`{"place":{"city":"Osaka","arrive":"2026-12-01","at":"9:05"},"tags":["work"],"booked":true}`))
	if err != nil {
		t.Fatal(err)
	}
	if s := obj.RenderSummary(d); s != "Osaka 2026-12-01 09:05 (work) booked: yes #1" {
		t.Errorf("object summary %q", s)
	}
	for data, want := range map[string]string{
		`{"place":{"city":"x","arrive":"2026-02-30"}}`: "trip.place.arrive: expected a date",
		`{"place":{"city":"x","at":"25:00"}}`:          "trip.place.at: expected a time",
		`{"place":{"city":"x"},"tags":["holiday"]}`:    "trip.tags[0]: expected one of work, fun",
		`{"place":"Osaka"}`:                            "trip.place: expected an object",
	} {
		if _, err := obj.ValidateData(json.RawMessage(data)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want %q", data, err, want)
		}
	}
}

func TestChangeOfTypeWithRecords(t *testing.T) {
	s := newStore(t)
	ty := mustType(t, bpType)
	if err := s.PutUserType("u1", ty, true); err != nil {
		t.Fatal(err)
	}
	if err := s.PutUserType("u1", mustType(t, bpType), true); err == nil {
		t.Error("created twice")
	}
	if err := s.PutUserType("u1", mustType(t, `{"name":"weight","title":"W","fields":[{"key":"a","type":"text"}]}`), true); err == nil || !strings.Contains(err.Error(), "built-in") {
		t.Errorf("shadowing a built-in: %v", err)
	}
	// Without records anything may change.
	free := mustType(t, `{"name":"bp","title":"BP","fields":[{"key":"sys","type":"number"}]}`)
	if err := s.PutUserType("u1", free, false); err != nil {
		t.Fatal(err)
	}
	if err := s.PutUserType("u1", mustType(t, bpType), false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Add("u1", "UTC", NewRecord{Type: "bp", Data: json.RawMessage(`{"systolic":120,"diastolic":80}`), SourceKind: SourceUI}, Editor{Kind: EditorUser}); err != nil {
		t.Fatal(err)
	}
	for js, want := range map[string]string{
		`{"name":"bp","title":"BP","fields":[{"key":"systolic","type":"integer"}]}`: "diastolic cannot be removed",
		`{"name":"bp","title":"BP","fields":[{"key":"systolic","type":"number"},{"key":"diastolic","type":"integer"},{"key":"arm","type":"enum","values":["left","right"]},{"key":"note","type":"text"}]}`:                                                   "systolic cannot change its type",
		`{"name":"bp","title":"BP","fields":[{"key":"systolic","type":"integer"},{"key":"diastolic","type":"integer"},{"key":"arm","type":"enum","values":["left"]},{"key":"note","type":"text"}]}`:                                                          `drop the enum value "right"`,
		`{"name":"bp","title":"BP","fields":[{"key":"systolic","type":"integer"},{"key":"diastolic","type":"integer"},{"key":"arm","type":"enum","values":["left","right"]},{"key":"note","type":"text"},{"key":"pulse","type":"integer","required":true}]}`: "pulse cannot be required",
	} {
		if err := s.PutUserType("u1", mustType(t, js), false); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("got %v, want %q", err, want)
		}
	}
	grown := mustType(t, `{"name":"bp","title":"BP","fields":[{"key":"systolic","type":"integer"},{"key":"diastolic","type":"integer"},{"key":"arm","type":"enum","values":["left","right","wrist"]},{"key":"note","type":"text"},{"key":"pulse","type":"integer"}]}`)
	if err := s.PutUserType("u1", grown, false); err != nil {
		t.Errorf("compatible change: %v", err)
	}
	if err := s.DeleteUserType("u1", "bp"); err != ErrInUse {
		t.Errorf("delete with records: %v", err)
	}
	if err := s.DeleteUserType("u1", "meal"); err == nil {
		t.Error("deleted a built-in")
	}
}

func TestIsolationAndRevisions(t *testing.T) {
	s := newStore(t)
	if err := s.PutUserType("alice", mustType(t, bpType), true); err != nil {
		t.Fatal(err)
	}
	ai := Editor{Kind: EditorAssistant, SessionID: "sess-1"}
	r, err := s.Add("alice", "Asia/Tokyo", NewRecord{Type: "weight", Data: json.RawMessage(`{"kg":72.4}`), SourceKind: SourceChat, SourceSessionID: "sess-1"}, ai)
	if err != nil {
		t.Fatal(err)
	}
	if r.Rev != 1 || r.EditorKind != EditorAssistant || r.SourceSessionID != "sess-1" {
		t.Errorf("new record %+v", r)
	}
	// bob sees neither alice's type nor her record.
	if _, err := s.Type("bob", "bp"); err == nil {
		t.Error("bob sees alice's type")
	}
	if _, err := s.Add("bob", "UTC", NewRecord{Type: "bp", Data: json.RawMessage(`{"systolic":1}`), SourceKind: SourceUI}, Editor{Kind: EditorUser}); err == nil {
		t.Error("bob wrote with alice's type")
	}
	if _, err := s.Get("bob", r.ID); err == nil {
		t.Error("bob reads alice's record")
	}
	if _, err := s.Update("bob", r.ID, Patch{Data: json.RawMessage(`{"kg":1}`)}, Editor{Kind: EditorUser}); err == nil {
		t.Error("bob updates alice's record")
	}
	if _, err := s.Delete("bob", r.ID, Editor{Kind: EditorUser}); err == nil {
		t.Error("bob deletes alice's record")
	}
	if _, err := s.Revisions("bob", r.ID); err == nil {
		t.Error("bob reads alice's revisions")
	}
	if recs, _, _ := s.Find("bob", Query{}); len(recs) != 0 {
		t.Error("bob finds alice's records")
	}
	if recs, _, _, _ := s.Day("bob", r.Date); len(recs) != 0 {
		t.Error("bob's day has alice's records")
	}
	if a, err := s.Aggregate("bob", AggQuery{Type: "weight", Fn: "count"}); err != nil || len(a.Groups) != 0 {
		t.Errorf("bob's aggregate %v %v", a, err)
	}
	// The human corrects the value; the revisions keep both.
	u, err := s.Update("alice", r.ID, Patch{Data: json.RawMessage(`{"kg":74.2,"note":"after dinner"}`)}, Editor{Kind: EditorUser})
	if err != nil {
		t.Fatal(err)
	}
	if string(u.Data) != `{"kg":74.2,"note":"after dinner"}` || u.Rev != 2 || u.EditorKind != EditorUser {
		t.Errorf("updated %+v %s", u, u.Data)
	}
	if u, err = s.Update("alice", r.ID, Patch{Data: json.RawMessage(`{"note":null}`)}, Editor{Kind: EditorUser}); err != nil || string(u.Data) != `{"kg":74.2}` {
		t.Errorf("null removes: %s %v", u.Data, err)
	}
	if _, err := s.Update("alice", r.ID, Patch{Data: json.RawMessage(`{"kg":"heavy"}`)}, Editor{Kind: EditorUser}); err == nil {
		t.Error("an invalid update was accepted")
	}
	if _, err := s.Delete("alice", r.ID, ai); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Update("alice", r.ID, Patch{Data: json.RawMessage(`{"kg":70}`)}, Editor{Kind: EditorUser}); err == nil {
		t.Error("updated a deleted record")
	}
	if recs, _, _ := s.Find("alice", Query{}); len(recs) != 0 {
		t.Error("a deleted record is listed")
	}
	if recs, _, _ := s.Find("alice", Query{Deleted: true}); len(recs) != 1 {
		t.Error("deleted=1 does not list it")
	}
	if _, err := s.Restore("alice", r.ID, Editor{Kind: EditorUser}); err != nil {
		t.Fatal(err)
	}
	vs, err := s.Revisions("alice", r.ID)
	if err != nil {
		t.Fatal(err)
	}
	var ops []string
	for _, v := range vs {
		ops = append(ops, v.Op+"/"+v.EditorKind)
	}
	if strings.Join(ops, " ") != "create/assistant update/user update/user delete/assistant restore/user" {
		t.Errorf("revisions %v", ops)
	}
	if string(vs[0].Data) != `{"kg":72.4}` || vs[0].EditorSessionID != "sess-1" {
		t.Errorf("first revision %+v", vs[0])
	}
}

func TestLocalDateZonesAndDST(t *testing.T) {
	s := newStore(t)
	now := time.Date(2026, 11, 21, 20, 30, 0, 0, time.UTC) // 2026-11-22 05:30 in Tokyo
	s.Now = func() time.Time { return now }
	add := func(w When, tz string) *Record {
		t.Helper()
		r, err := s.Add("u", tz, NewRecord{Type: "weight", Data: json.RawMessage(`{"kg":70}`), When: w, SourceKind: SourceUI}, Editor{Kind: EditorUser})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	if r := add(When{}, "Asia/Tokyo"); r.Date != "2026-11-22" || r.TZ != "Asia/Tokyo" {
		t.Errorf("now in Tokyo: %s", r.Date)
	}
	if r := add(When{}, "UTC"); r.Date != "2026-11-21" {
		t.Errorf("now in UTC: %s", r.Date)
	}
	if r := add(When{TZ: "America/Los_Angeles"}, "Asia/Tokyo"); r.Date != "2026-11-21" || r.TZ != "America/Los_Angeles" {
		t.Errorf("tz override: %s %s", r.Date, r.TZ)
	}
	r := add(When{TS: json.RawMessage(`"2026-11-22 23:30"`)}, "Asia/Tokyo")
	if r.Date != "2026-11-22" || r.Time().Format(time.RFC3339) != "2026-11-22T23:30:00+09:00" {
		t.Errorf("local ts: %s %s", r.Date, r.Time())
	}
	if r := add(When{TS: json.RawMessage(`"2026-11-22T23:30:00Z"`)}, "Asia/Tokyo"); r.Date != "2026-11-23" {
		t.Errorf("RFC 3339 ts: %s", r.Date)
	}
	if r := add(When{TS: json.RawMessage(`1763769600000`)}, "UTC"); r.TS != 1763769600000 {
		t.Errorf("ms ts: %d", r.TS)
	}
	if r := add(When{Date: "2026-11-20"}, "Asia/Tokyo"); r.Time().Format("2006-01-02 15:04") != "2026-11-20 12:00" {
		t.Errorf("date only: %s", r.Time())
	}
	if r := add(When{Date: "2026-11-22"}, "Asia/Tokyo"); r.TS != now.UnixMilli() {
		t.Errorf("date today: %s", r.Time())
	}
	// DST: New York springs forward on 2026-03-08 and falls back on 2026-11-01.
	ny := "America/New_York"
	gap := add(When{TS: json.RawMessage(`"2026-03-08 02:30"`)}, ny)
	if gap.Date != "2026-03-08" || gap.Time().Format("15:04 MST") != "03:30 EDT" {
		t.Errorf("DST gap: %s", gap.Time())
	}
	late := add(When{TS: json.RawMessage(`"2026-11-01T04:30:00Z"`)}, ny) // 00:30 EDT
	if late.Date != "2026-11-01" {
		t.Errorf("before fall back: %s", late.Date)
	}
	early := add(When{TS: json.RawMessage(`"2026-11-01T03:30:00Z"`)}, ny) // 23:30 EDT the day before
	if early.Date != "2026-10-31" {
		t.Errorf("late evening: %s", early.Date)
	}
	// An update with date only keeps the local time of day across the DST change.
	moved, err := s.Update("u", late.ID, Patch{When: When{Date: "2026-11-02"}}, Editor{Kind: EditorUser})
	if err != nil {
		t.Fatal(err)
	}
	if moved.Time().Format("2006-01-02 15:04 MST") != "2026-11-02 00:30 EST" {
		t.Errorf("date patch: %s", moved.Time())
	}
	// tz only keeps the instant and recomputes the date.
	tz, err := s.Update("u", moved.ID, Patch{When: When{TZ: "Asia/Tokyo"}}, Editor{Kind: EditorUser})
	if err != nil {
		t.Fatal(err)
	}
	if tz.TS != moved.TS || tz.Date != "2026-11-02" || tz.Time().Format("15:04") != "14:30" {
		t.Errorf("tz patch: %s %s", tz.Date, tz.Time())
	}
	for _, w := range []When{{TZ: "Mars/Olympus"}, {TZ: "Local"}, {Date: "2026-13-01"}, {TS: json.RawMessage(`"yesterday"`)}} {
		if _, err := s.Add("u", "UTC", NewRecord{Type: "weight", Data: json.RawMessage(`{"kg":70}`), When: w, SourceKind: SourceUI}, Editor{Kind: EditorUser}); err == nil {
			t.Errorf("%+v accepted", w)
		}
	}
	recs, prev, next, err := s.Day("u", "2026-11-21")
	if err != nil || len(recs) != 2 || prev != "2026-11-20" || next != "2026-11-22" {
		t.Errorf("day: %d %q %q %v", len(recs), prev, next, err)
	}
	if recs[0].TS > recs[1].TS {
		t.Error("day not ordered by ts")
	}
}

func TestAggregates(t *testing.T) {
	s := newStore(t)
	add := func(ty, ts, data string) {
		t.Helper()
		if _, err := s.Add("u", "Asia/Tokyo", NewRecord{Type: ty, Data: json.RawMessage(data), When: When{TS: json.RawMessage(`"` + ts + `"`)}, SourceKind: SourceUI}, Editor{Kind: EditorUser}); err != nil {
			t.Fatal(err)
		}
	}
	add("weight", "2026-11-16 07:00", `{"kg":72}`) // Monday
	add("weight", "2026-11-16 21:00", `{"kg":73}`)
	add("weight", "2026-11-18 07:00", `{"kg":71.5}`)
	add("weight", "2026-11-23 07:00", `{"kg":70}`) // next Monday
	add("weight", "2026-12-01 07:00", `{"kg":69.9,"body_fat_pct":20}`)
	add("meal", "2026-11-16 12:00", `{"meal":"lunch","items":[{"name":"a","kcal":300},{"name":"b","kcal":200}],"kcal":500}`)
	add("meal", "2026-11-16 19:00", `{"meal":"dinner","items":[{"name":"c","kcal":700}]}`)
	agg := func(a AggQuery) []AggGroup {
		t.Helper()
		r, err := s.Aggregate("u", a)
		if err != nil {
			t.Fatal(err)
		}
		return r.Groups
	}
	g := agg(AggQuery{Type: "weight", Fn: "avg", Field: "kg", Group: "day"})
	if len(g) != 4 || g[0].Period != "2026-11-16" || g[0].Value != 72.5 || g[0].N != 2 {
		t.Errorf("avg per day %+v", g)
	}
	g = agg(AggQuery{Type: "weight", Fn: "last", Field: "kg", Group: "week"})
	if len(g) != 3 || g[0].Period != "2026-11-16" || g[0].To != "2026-11-22" || g[0].Value != 71.5 || g[1].Value != 70 {
		t.Errorf("last per week %+v", g)
	}
	g = agg(AggQuery{Type: "weight", Fn: "min", Field: "kg", Group: "month"})
	if len(g) != 2 || g[0].Period != "2026-11" || g[0].Value != 70 || g[1].Period != "2026-12" || g[1].From != "2026-12-01" || g[1].To != "2026-12-31" {
		t.Errorf("min per month %+v", g)
	}
	g = agg(AggQuery{Type: "weight", Fn: "max", Field: "kg", From: "2026-11-17", To: "2026-11-30"})
	if len(g) != 1 || g[0].Value != 71.5 || g[0].N != 2 {
		t.Errorf("max over a range %+v", g)
	}
	g = agg(AggQuery{Type: "weight", Fn: "count"})
	if len(g) != 1 || g[0].Value != 5 {
		t.Errorf("count %+v", g)
	}
	g = agg(AggQuery{Type: "weight", Fn: "count", Field: "body_fat_pct"})
	if len(g) != 1 || g[0].N != 1 {
		t.Errorf("count of a field %+v", g)
	}
	g = agg(AggQuery{Type: "meal", Fn: "sum", Field: "items.kcal", Group: "day"})
	if len(g) != 1 || g[0].Value != 1200 || g[0].N != 3 {
		t.Errorf("sum over list elements %+v", g)
	}
	g = agg(AggQuery{Type: "meal", Fn: "sum", Field: "kcal", Group: "day"})
	if len(g) != 1 || g[0].Value != 500 {
		t.Errorf("sum of an optional field %+v", g)
	}
	for _, a := range []AggQuery{{Type: "weight", Fn: "median", Field: "kg"}, {Type: "weight", Fn: "sum"}, {Type: "weight", Fn: "sum", Field: "note"},
		{Type: "weight", Fn: "sum", Field: "kg", Group: "year"}, {Type: "nope", Fn: "count"}} {
		if _, err := s.Aggregate("u", a); err == nil {
			t.Errorf("%+v accepted", a)
		}
	}
}

func TestSearch(t *testing.T) {
	s := newStore(t)
	for _, d := range []string{`{"meal":"lunch","items":[{"name":"豚骨ラーメン"}]}`, `{"meal":"dinner","items":[{"name":"salad"}],"note":"ok"}`} {
		if _, err := s.Add("u", "UTC", NewRecord{Type: "meal", Data: json.RawMessage(d), SourceKind: SourceUI}, Editor{Kind: EditorUser}); err != nil {
			t.Fatal(err)
		}
	}
	for q, n := range map[string]int{"ラーメン": 1, "salad": 1, "ok": 1, "lunch": 1, "pizza": 0, "": 2} {
		if recs, _, err := s.Find("u", Query{Q: q}); err != nil || len(recs) != n {
			t.Errorf("q=%q: %d %v", q, len(recs), err)
		}
	}
	if recs, _, _ := s.Find("other", Query{Q: "salad"}); len(recs) != 0 {
		t.Error("search crosses users")
	}
}

func TestProposals(t *testing.T) {
	s := newStore(t)
	p1, _, err := s.Propose("u", "sess", "p1", mustType(t, bpType))
	if err != nil || p1.State != ProposalProposed || p1.Change {
		t.Fatalf("propose: %+v %v", p1, err)
	}
	p2, replaced, err := s.Propose("u", "sess", "p2", mustType(t, bpType))
	if err != nil || len(replaced) != 1 || replaced[0].ID != "p1" || replaced[0].State != ProposalRejected {
		t.Fatalf("replace: %+v %v", replaced, err)
	}
	if _, err := s.DecideProposal("u", "p1", true); err != ErrDecided {
		t.Errorf("deciding a replaced proposal: %v", err)
	}
	if _, err := s.DecideProposal("other", "p2", true); err != ErrNotFound {
		t.Errorf("another user's proposal: %v", err)
	}
	if ps, _ := s.Proposals("u", ProposalProposed); len(ps) != 1 || ps[0].ID != "p2" {
		t.Errorf("pending %+v", ps)
	}
	if _, _, err := s.Propose("u", "sess", "p3", mustType(t, `{"name":"meal","title":"x","fields":[{"key":"a","type":"text"}]}`)); err == nil {
		t.Error("a proposal shadowing a built-in was stored")
	}
	d, err := s.DecideProposal("u", p2.ID, true)
	if err != nil || d.State != ProposalApproved || d.DecidedAt == 0 {
		t.Fatalf("approve: %+v %v", d, err)
	}
	if _, err := s.Type("u", "bp"); err != nil {
		t.Error("the approved type is not active")
	}
	if _, err := s.DecideProposal("u", p2.ID, false); err != ErrDecided {
		t.Errorf("deciding twice: %v", err)
	}
	// A proposal that became invalid meanwhile is rejected with the reason.
	s.Add("u", "UTC", NewRecord{Type: "bp", Data: json.RawMessage(`{"systolic":120,"diastolic":80}`), SourceKind: SourceUI}, Editor{Kind: EditorUser})
	p4, _, err := s.Propose("u", "sess", "p4", mustType(t, `{"name":"bp","title":"BP","fields":[{"key":"systolic","type":"integer"},{"key":"diastolic","type":"integer"},{"key":"arm","type":"enum","values":["left","right"]},{"key":"note","type":"text"},{"key":"pulse","type":"integer"}]}`))
	if err != nil || !p4.Change {
		t.Fatalf("a change proposal: %+v %v", p4, err)
	}
	s.DB.Exec(`UPDATE record_type_proposals SET json=? WHERE id='p4'`, `{"name":"bp","title":"BP","fields":[{"key":"x","type":"text"}],"views":{"columns":["x"]},"summary":"{x}"}`)
	if d, err := s.DecideProposal("u", "p4", true); err == nil || d.State != ProposalRejected || !strings.Contains(d.Error, "cannot be removed") {
		t.Errorf("approving an invalid proposal: %+v %v", d, err)
	}
}
