package inbox

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kinginu/mado/internal/toolname"
)

func TestNormHash(t *testing.T) {
	if got := NormText("Deal: Tokyo→Paris ¥39,800!!", "Book now https://t.co/abc  www.example.com/x\n\n#Travel"); got != "deal tokyo paris 39 800 book now travel" {
		t.Fatalf("norm %q", got)
	}
	a := NormHash("", "Tokyo → Paris ¥39,800  https://t.co/AAA")
	b := NormHash("", "tokyo paris ¥39,800 https://t.co/BBB")
	if a == "" || a != b || len(a) != 32 {
		t.Fatalf("same text, other link: %q %q", a, b)
	}
	if a == NormHash("", "Tokyo → Paris ¥49,800") {
		t.Fatal("another price hashes the same")
	}
	if NormHash("", "https://t.co/only !!!") != "" || NormHash("", "") != "" {
		t.Fatal("an empty post has a hash")
	}
}

func alertAccount(t *testing.T, s *Store, name string) *Account {
	t.Helper()
	a := &Account{Name: name, Kind: "fake", OwnerSub: "u1", Enabled: true, IntervalS: 60, Alert: "deals#interests"}
	if err := Validate(a, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateAccount(a); err != nil {
		t.Fatal(err)
	}
	return a
}

func TestInsertBatchIDsAndDupChains(t *testing.T) {
	s := testStore(t)
	al := alertAccount(t, s, "deals")
	plain := addAccount(t, s, "plain", "u1", "fake")
	now := time.Now().UTC().Truncate(time.Second)
	ids, err := s.InsertBatchIDs(al.ID, []Item{item("1", "", "Fare A ¥10,000", now), item("2", "", "fare a ¥10,000 https://x.example/2", now)}, nil, 0)
	if err != nil || len(ids) != 2 {
		t.Fatalf("ids %v %v", ids, err)
	}
	// Re-inserting reports nothing new; the hash is stored for every account.
	if again, _ := s.InsertBatchIDs(al.ID, []Item{item("1", "", "Fare A ¥10,000", now)}, nil, 0); len(again) != 0 {
		t.Fatalf("again %v", again)
	}
	pids, _ := s.InsertBatchIDs(plain.ID, []Item{item("p", "", "Fare A ¥10,000", now)}, nil, 0)
	p, _ := s.Item("u1", pids[0])
	if p.Verdict != "" || p.NormHash == "" {
		t.Fatalf("plain item %+v", p)
	}
	pend, _ := s.PendingAlerts(al.ID, 10)
	if len(pend) != 2 || pend[0].ID != ids[0] || pend[0].NormHash != pend[1].NormHash {
		t.Fatalf("pending %+v", pend)
	}
	orig, ok := s.HashOriginal(al.ID, pend[1].NormHash, ids[1], now.Add(-time.Hour))
	if !ok || orig != ids[0] {
		t.Fatalf("original %d %v", orig, ok)
	}
	if _, ok := s.HashOriginal(al.ID, pend[1].NormHash, ids[1], now.Add(time.Hour)); ok {
		t.Fatal("an original before the window counts")
	}
	if root, err := s.MarkDup(ids[1], ids[0], "same"); err != nil || root != ids[0] {
		t.Fatalf("mark %d %v", root, err)
	}
	// A repeat of the repeat counts on the first copy.
	ids3, _ := s.InsertBatchIDs(al.ID, []Item{item("3", "", "Fare A ¥10,000", now)}, nil, 0)
	if root, err := s.MarkDup(ids3[0], ids[1], "same"); err != nil || root != ids[0] {
		t.Fatalf("chain %d %v", root, err)
	}
	first, _ := s.Item("u1", ids[0])
	second, _ := s.Item("u1", ids[1])
	third, _ := s.Item("u1", ids3[0])
	if first.DupCount != 2 || second.DupOf != ids[0] || third.DupOf != ids[0] || second.State != StateRead || second.Verdict != VerdictDup {
		t.Fatalf("after: %+v / %+v / %+v", first, second, third)
	}
	if _, err := s.MarkDup(ids[0], ids[1], "loop"); err == nil {
		t.Fatal("an item repeated itself")
	}
	s.SetVerdict(ids[0], VerdictMatch, "fits")
	if rec, _ := s.RecentMatches(al.ID, now.Add(-time.Hour), 5); len(rec) != 1 || rec[0].ID != ids[0] || rec[0].VerdictReason != "fits" {
		t.Fatalf("recent %+v", rec)
	}
	if ms, _ := s.Items(ItemQuery{Owner: "u1", State: "all", Verdict: VerdictMatch}); len(ms) != 1 {
		t.Fatalf("verdict filter %d", len(ms))
	}
	if err := Validate(&Account{Name: "x", Kind: "fake", Alert: "no-section"}, nil); err == nil {
		t.Fatal("alert without a section accepted")
	}
}

func TestDigestWindowRolesAndExpiry(t *testing.T) {
	s := testStore(t)
	now := time.Now().UTC().Truncate(time.Second)
	a := addAccount(t, s, "feed", "u1", "fake")
	off := addAccount(t, s, "stored", "u1", "fake")
	off.NoDigest = true
	s.UpdateAccount(off)
	s.InsertBatch(a.ID, []Item{item("old", "old one", "x", now.Add(-80*time.Hour)), item("mid", "mid one", "x", now.Add(-2*time.Hour)),
		item("new", "new one", "x", now.Add(-time.Hour)), item("rep", "mid one", "x", now.Add(-30*time.Minute))}, nil, 0)
	s.InsertBatch(off.ID, []Item{item("o1", "kept out", "x", now)}, nil, 0)
	reps, _ := s.Items(ItemQuery{Owner: "u1", State: "all", Q: "mid one"})
	var mid, rep int64
	for _, r := range reps {
		if r.ExtID == "mid" {
			mid = r.ID
		} else {
			rep = r.ID
		}
	}
	s.MarkDup(rep, mid, "same")
	s.DB.Exec(`UPDATE inbox_items SET state='new' WHERE id=?`, rep) // a repeat stays out even when new
	ex := &fakeExec{name: "chat", text: "digest"}
	d := &Digester{Store: s, Executor: ex, Cfg: DigestConfig{Window: 72 * time.Hour}}
	msg, items, err := d.Input("u1", nil)
	if err != nil || len(items) != 2 || items[0].ExtID != "new" || items[1].ExtID != "mid" {
		t.Fatalf("input %+v %v", items, err)
	}
	if !strings.Contains(msg, "(feed) ×2 mid one") || strings.Contains(msg, "kept out") || strings.Contains(msg, "old one") {
		t.Fatalf("message\n%s", msg)
	}
	if owners, _ := s.OwnersWithNew(); len(owners) != 1 {
		t.Fatalf("owners %v", owners)
	}
	// A failed run expires nothing.
	d.Executor = &fakeExec{name: "chat", err: errors.New("boom")}
	dg, _ := d.Start("u1", nil, "api")
	if got := waitDigest(t, d, "u1", dg.ID); got.State != DigestFailed || got.Expired != 0 {
		t.Fatalf("failed %+v", got)
	}
	if old, _ := s.Items(ItemQuery{Owner: "u1", State: StateNew, Q: "old one"}); len(old) != 1 {
		t.Fatal("expired on a failed run")
	}
	d.Executor = ex
	dg, _ = d.Start("u1", nil, "api")
	got := waitDigest(t, d, "u1", dg.ID)
	if got.State != DigestDone || got.Expired != 1 || got.ItemCount != 2 || got.Since != items[1].TS || got.Until != items[0].TS {
		t.Fatalf("done %+v", got)
	}
	exp, _ := s.Items(ItemQuery{Owner: "u1", State: StateExpired})
	if len(exp) != 1 || exp[0].ExtID != "old" {
		t.Fatalf("expired %+v", exp)
	}
	// The store-only account's item stays new; the repeat too (not digested, not expired).
	if fresh, _ := s.Items(ItemQuery{Owner: "u1", State: StateNew}); len(fresh) != 2 {
		t.Fatalf("new after %d", len(fresh))
	}
	// Retention deletes expired items like read ones.
	if n, err := s.Retention(now); err != nil || n != 3 {
		t.Fatalf("retention %d %v", n, err)
	}
}

func TestProposeDedupWithinRun(t *testing.T) {
	s := testStore(t)
	dt := &DigestTools{Store: s, Owner: "u1", DigestID: 1}
	call := func(ids string) error {
		_, err := dt.Run(context.Background(), toolname.ProposeTask, json.RawMessage(`{"title":"Do it","item_ids":`+ids+`}`))
		return err
	}
	if err := call(`[3,1,2]`); err != nil {
		t.Fatal(err)
	}
	if err := call(`[1,2,3,3]`); err == nil || !strings.Contains(err.Error(), "already proposed") {
		t.Fatalf("same set again: %v", err)
	}
	if err := call(`[1,2]`); err != nil {
		t.Fatalf("another set: %v", err)
	}
	if ts, _ := s.Tasks("u1", "", 10); len(ts) != 2 {
		t.Fatalf("tasks %d", len(ts))
	}
}

func TestPollJitterBounds(t *testing.T) {
	a := &Account{IntervalS: 600, BackoffS: 30}
	for _, c := range []struct {
		r    func(time.Duration) time.Duration
		want time.Duration
	}{
		{func(time.Duration) time.Duration { return 0 }, 540*time.Second + 30*time.Second},
		{func(n time.Duration) time.Duration { return n - 1 }, 660*time.Second + 30*time.Second},
		{func(n time.Duration) time.Duration { return n / 2 }, 600*time.Second + 30*time.Second},
	} {
		if got := (&Scheduler{Rand: c.r}).nextWait(a); got != c.want {
			t.Errorf("wait %v, want %v", got, c.want)
		}
	}
	// Never below MinInterval, and the default stays within ±10 %.
	if got := (&Scheduler{Rand: func(time.Duration) time.Duration { return 0 }}).nextWait(&Account{IntervalS: MinInterval}); got != MinInterval*time.Second {
		t.Errorf("floor %v", got)
	}
	sch := &Scheduler{}
	for i := 0; i < 200; i++ {
		if w := sch.nextWait(&Account{IntervalS: 600}); w < 540*time.Second || w > 660*time.Second {
			t.Fatalf("default jitter %v", w)
		}
	}
}

// A database made before the alert columns is migrated in place and keeps its rows.
func TestMigrateOldInboxSchema(t *testing.T) {
	db, err := sql.Open("sqlite", "file:"+filepath.Join(t.TempDir(), "old.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(Schema); err != nil { // the tables as they were, without the migrated columns
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO inbox_accounts(id,name,kind,owner_sub,config) VALUES('a','n','fake','u','{}');
		INSERT INTO inbox_items(account_id,ext_id,ts,raw) VALUES('a','1','2026-01-01T00:00:00Z','{}')`); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(db); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(db); err != nil {
		t.Fatal(err)
	}
	s := &Store{DB: db}
	a, err := s.Account("a")
	if err != nil || a.NoDigest || a.Alert != "" {
		t.Fatalf("account %+v %v", a, err)
	}
	var verdict string
	var dups int
	if err := db.QueryRow(`SELECT verdict, dup_count FROM inbox_items`).Scan(&verdict, &dups); err != nil || verdict != "" || dups != 0 {
		t.Fatalf("item %q %d %v", verdict, dups, err)
	}
}
