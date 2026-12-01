package kb_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/kinginu/mado/internal/kb"
	"github.com/kinginu/mado/internal/kb/kbtest"
)

// The decision table of DESIGN §33.19, exhaustively over scope modes, labels and
// provider rules, then the store's inputs (inheritance, strictest wins) end to end.

func TestDecideScope(t *testing.T) {
	page := kb.Facts{Kind: kb.SubjectPage, PageID: "tlb", Path: "講義/CS6290/仮想記憶/TLB", Maps: []string{"ca", "os"}, Label: kb.LabelNormal}
	rec := kb.Facts{Kind: kb.SubjectRecordType, RecordType: "weight", Label: kb.LabelNormal}
	mp := kb.Facts{Kind: kb.SubjectMap, Maps: []string{"os"}, Label: kb.LabelNormal}
	br := kb.Facts{Kind: kb.SubjectBranch, Maps: []string{"ca"}, Label: kb.LabelNormal}
	cases := []struct {
		name string
		sc   kb.ReaderScope
		f    kb.Facts
		want string
		code string
	}{
		{"normal page", kb.ReaderScope{Mode: "normal"}, page, kb.Allow, kb.ReasonAllowed},
		{"empty mode is normal", kb.ReaderScope{}, page, kb.Allow, kb.ReasonAllowed},
		{"none page", kb.ReaderScope{Mode: "none"}, page, kb.Deny, kb.ReasonScopeNone},
		{"none record", kb.ReaderScope{Mode: "none"}, rec, kb.Deny, kb.ReasonScopeNone},
		{"unrecorded map", kb.ReaderScope{Mode: "unrecorded"}, mp, kb.Deny, kb.ReasonScopeUnrecord},
		{"restricted by map", kb.ReaderScope{Mode: "restricted", Maps: []string{"os"}}, page, kb.Allow, kb.ReasonAllowed},
		{"restricted other map", kb.ReaderScope{Mode: "restricted", Maps: []string{"x"}}, page, kb.Deny, kb.ReasonOutOfScope},
		{"restricted by path", kb.ReaderScope{Mode: "restricted", Paths: []string{"/講義/CS6290"}}, page, kb.Allow, kb.ReasonAllowed},
		{"restricted path is per segment", kb.ReaderScope{Mode: "restricted", Paths: []string{"/講義/CS62"}}, page, kb.Deny, kb.ReasonOutOfScope},
		{"restricted nothing listed", kb.ReaderScope{Mode: "restricted"}, page, kb.Deny, kb.ReasonOutOfScope},
		{"restricted record type", kb.ReaderScope{Mode: "restricted", RecordTypes: []string{"weight"}}, rec, kb.Allow, kb.ReasonAllowed},
		{"restricted other type", kb.ReaderScope{Mode: "restricted", RecordTypes: []string{"meal"}, Maps: []string{"ca"}}, rec, kb.Deny, kb.ReasonOutOfScope},
		{"restricted map ok", kb.ReaderScope{Mode: "restricted", Maps: []string{"os"}}, mp, kb.Allow, kb.ReasonAllowed},
		{"restricted path does not open a map", kb.ReaderScope{Mode: "restricted", Paths: []string{"/講義"}}, br, kb.Deny, kb.ReasonOutOfScope},
	}
	for _, c := range cases {
		d := kb.Decide(c.sc, "anthropic", nil, c.f)
		if d.Verdict != c.want || d.Code != c.code {
			t.Errorf("%s: %+v, want %s %s", c.name, d, c.want, c.code)
		}
	}
}

// Every label × every provider rule effect × whether the rule matches the provider:
// rules only tighten, and the strictest wins.
func TestDecideLabelsAndProviderRules(t *testing.T) {
	verdict := map[string]string{kb.LabelNormal: kb.Allow, kb.LabelAsk: kb.Ask, kb.LabelNever: kb.Deny}
	for _, label := range kb.Labels() {
		for _, kind := range []string{"record_type", "page", "map", "label"} {
			for _, effect := range kb.Labels() {
				for _, prov := range []string{"vllm", "anthropic", kb.AnyProvider} {
					f := kb.Facts{Kind: kb.SubjectPage, PageID: "p", Maps: []string{"m"}, Label: label, LabelFrom: "page label"}
					subject := map[string]string{"record_type": "weight", "page": "p", "map": "m", "label": label}[kind]
					if kind == "record_type" {
						f = kb.Facts{Kind: kb.SubjectRecordType, RecordType: "weight", Label: label, LabelFrom: "record type weight"}
					}
					rules := []kb.ProviderRule{{Provider: prov, SubjectKind: kind, Subject: subject, Effect: effect}}
					d := kb.Decide(kb.ReaderScope{Mode: "normal"}, "vllm", rules, f)
					applies := prov == "vllm" || prov == kb.AnyProvider
					want := label
					if applies {
						want = kb.Stricter(label, effect)
					}
					name := fmt.Sprintf("label %s, rule %s/%s→%s", label, prov, kind, effect)
					if d.Verdict != verdict[want] || (want != kb.LabelNormal && d.Label != want) {
						t.Errorf("%s: %+v, want %s", name, d, want)
					}
					byRule := applies && want != label
					switch {
					case want == kb.LabelNever && byRule && d.Code != kb.ReasonProviderNever,
						want == kb.LabelNever && !byRule && d.Code != kb.ReasonLabelNever,
						want == kb.LabelAsk && byRule && d.Code != kb.ReasonProviderAsk,
						want == kb.LabelAsk && !byRule && d.Code != kb.ReasonLabelAsk:
						t.Errorf("%s: code %s", name, d.Code)
					}
				}
			}
		}
	}
	// An unknown provider (a session the hub cannot place) is the most restricted reader:
	// a rule for any provider applies; without rules nothing changes.
	unknown := kb.Facts{Kind: kb.SubjectPage, PageID: "p", Label: kb.LabelNormal}
	for _, c := range []struct {
		rules []kb.ProviderRule
		want  string
	}{
		{nil, kb.Allow},
		{[]kb.ProviderRule{{Provider: "*", SubjectKind: "label", Subject: "normal", Effect: "never"}}, kb.Deny},
		{[]kb.ProviderRule{{Provider: "vllm", SubjectKind: "page", Subject: "p", Effect: "ask"}}, kb.Ask},
		{[]kb.ProviderRule{{Provider: "vllm", SubjectKind: "page", Subject: "p", Effect: "ask"},
			{Provider: "chat:x", SubjectKind: "label", Subject: "ask", Effect: "never"}}, kb.Deny},
		{[]kb.ProviderRule{{Provider: "vllm", SubjectKind: "page", Subject: "other", Effect: "never"}}, kb.Allow},
	} {
		if d := kb.Decide(kb.ReaderScope{}, "", c.rules, unknown); d.Verdict != c.want {
			t.Errorf("unknown provider, rules %+v: %+v, want %s", c.rules, d, c.want)
		}
	}
	// A record type rule tightens to ask, then the label rule ask → never applies.
	chain := []kb.ProviderRule{{Provider: "vllm", SubjectKind: "record_type", Subject: "weight", Effect: "ask"},
		{Provider: "vllm", SubjectKind: "label", Subject: "ask", Effect: "never"}}
	if d := kb.Decide(kb.ReaderScope{}, "vllm", chain, kb.Facts{Kind: kb.SubjectRecordType, RecordType: "weight", Label: "normal"}); d.Verdict != kb.Deny || d.Code != kb.ReasonProviderNever {
		t.Errorf("chain %+v", d)
	}
	// The same subject: allowed for one provider, denied for another.
	rules := []kb.ProviderRule{{Provider: "router:glm/oc-a", SubjectKind: "label", Subject: "ask", Effect: "never"}}
	f := kb.Facts{Kind: kb.SubjectRecordType, RecordType: "stay", Label: kb.LabelAsk}
	if a, b := kb.Decide(kb.ReaderScope{}, "anthropic", rules, f), kb.Decide(kb.ReaderScope{}, "router:glm/oc-a", rules, f); a.Verdict != kb.Ask || b.Verdict != kb.Deny {
		t.Errorf("per provider %+v %+v", a, b)
	}
	// Scope beats everything: an out-of-scope subject is denied before labels.
	if d := kb.Decide(kb.ReaderScope{Mode: "restricted"}, "vllm", nil, kb.Facts{Kind: kb.SubjectPage, Label: kb.LabelNever}); d.Code != kb.ReasonOutOfScope {
		t.Errorf("scope first %+v", d)
	}
}

func TestAccessCheckInheritance(t *testing.T) {
	ctx := context.Background()
	st := kbtest.WithFixtures(t)
	u := kbtest.User
	a := kb.NewAccess(st)
	r := kb.Reader{UserID: u, SessionID: "s", Provider: "anthropic", Scope: kb.ReaderScope{Mode: "normal"}}
	check := func(s kb.Subject) kb.Decision {
		t.Helper()
		d, err := a.Check(ctx, r, s)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	tlb := kb.Subject{Kind: kb.SubjectPage, PageID: "tlb"}
	if d := check(tlb); d.Verdict != kb.Allow {
		t.Fatalf("tlb %+v", d)
	}
	// A branch label high on map os reaches the TLB page through vm-tlb's placement.
	if err := st.SetBranchLabel(ctx, u, "os", "os-paging", kb.LabelAsk); err != nil {
		t.Fatal(err)
	}
	if d := check(tlb); d.Verdict != kb.Ask || d.Code != kb.ReasonLabelAsk {
		t.Errorf("inherited ask %+v", d)
	}
	if d := check(kb.Subject{Kind: kb.SubjectBranch, MapID: "os", ItemID: "vm-tlb-miss"}); d.Verdict != kb.Ask {
		t.Errorf("branch below %+v", d)
	}
	if d := check(kb.Subject{Kind: kb.SubjectBranch, MapID: "os", ItemID: "os-as"}); d.Verdict != kb.Allow {
		t.Errorf("sibling branch %+v", d)
	}
	// A looser label below cannot loosen; a stricter page label wins over the branch.
	if err := st.SetBranchLabel(ctx, u, "os", "vm-tlb", kb.LabelNormal); err != nil {
		t.Fatal(err)
	}
	if d := check(tlb); d.Verdict != kb.Ask {
		t.Errorf("loosened %+v", d)
	}
	if err := st.SetPageLabel(ctx, u, "tlb", kb.LabelNever); err != nil {
		t.Fatal(err)
	}
	if d := check(tlb); d.Verdict != kb.Deny || d.Code != kb.ReasonLabelNever {
		t.Errorf("page never %+v", d)
	}
	// Record types: the defaults, a stored label, and an unknown subject reads as absent.
	if d := check(kb.Subject{Kind: kb.SubjectRecordType, RecordType: "weight"}); d.Verdict != kb.Ask {
		t.Errorf("weight default %+v", d)
	}
	if d := check(kb.Subject{Kind: kb.SubjectRecordType, RecordType: "mood"}); d.Verdict != kb.Allow {
		t.Errorf("mood default %+v", d)
	}
	if err := st.SetTypeLabel(ctx, u, "weight", kb.LabelNever); err != nil {
		t.Fatal(err)
	}
	if d := check(kb.Subject{Kind: kb.SubjectRecordType, RecordType: "weight"}); d.Verdict != kb.Deny {
		t.Errorf("weight never %+v", d)
	}
	if d := check(kb.Subject{Kind: kb.SubjectPage, PageID: "nope"}); d.Verdict != kb.Deny || d.Code != kb.ReasonUnknownSubject {
		t.Errorf("unknown %+v", d)
	}
	// A provider rule on the map closes a page placed there for that provider only.
	if err := st.SetProviderRule(ctx, u, kb.ProviderRule{Provider: "chat:glm", SubjectKind: "map", Subject: "ca", Effect: kb.LabelNever}); err != nil {
		t.Fatal(err)
	}
	am := kb.Subject{Kind: kb.SubjectPage, PageID: "address-fields"}
	if d := check(am); d.Verdict != kb.Allow {
		t.Errorf("anthropic %+v", d)
	}
	r.Provider = "chat:glm"
	if d := check(am); d.Verdict != kb.Deny || d.Code != kb.ReasonProviderNever {
		t.Errorf("chat:glm %+v", d)
	}
}
