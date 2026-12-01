package kb

import (
	"context"
	"errors"
	"slices"
	"strings"
)

// Access decisions for models (DESIGN §33.9, §33.19): scope first, then the effective
// label, then the provider rules. Decide is pure; Check gathers its inputs from the
// store. Enforced in the hub's tool layer, never by prompt.

// Verdicts of an access decision.
const (
	Allow = "allow"
	Ask   = "ask"
	Deny  = "deny"
)

// Reason codes of a decision, stable for tests and the settings view.
const (
	ReasonAllowed        = "allowed"
	ReasonScopeNone      = "scope-none"
	ReasonScopeUnrecord  = "scope-unrecorded"
	ReasonOutOfScope     = "out-of-scope"
	ReasonLabelAsk       = "label-ask"
	ReasonLabelNever     = "label-never"
	ReasonProviderAsk    = "provider-ask"
	ReasonProviderNever  = "provider-never"
	ReasonUnknownSubject = "unknown-subject"
)

// Subject kinds.
const (
	SubjectPage       = "page"        // PageID (SectionID optional: sections share the page's decision)
	SubjectRecordType = "record_type" // RecordType
	SubjectMap        = "map"         // MapID (the map as a whole: its root's branch label)
	SubjectBranch     = "branch"      // MapID and ItemID
)

// AnyProvider in a provider rule applies to every provider.
const AnyProvider = "*"

// ReaderScope is the session's scope (the hub's session_opts, DESIGN §35.6). Paths are
// page path prefixes; a leading "/" is ignored.
type ReaderScope struct {
	Mode        string   `json:"mode"`
	Maps        []string `json:"maps,omitempty"`
	RecordTypes []string `json:"record_types,omitempty"`
	Paths       []string `json:"paths,omitempty"`
}

// Reader is the model asking: the user it works for, its session, its model and the
// provider serving it (DESIGN §33.19 lists the provider ids), and the session's scope.
type Reader struct {
	UserID    string
	SessionID string
	Provider  string
	Model     string
	Scope     ReaderScope
}

// Subject is what a model wants to read.
type Subject struct {
	Kind       string
	PageID     string
	SectionID  string
	RecordType string
	MapID      string
	ItemID     string
}

// Decision is allow, ask (the read becomes an approval request) or deny, with a reason
// code, a short reason for people and the label that decided it.
type Decision struct {
	Verdict string `json:"verdict"`
	Code    string `json:"code"`
	Reason  string `json:"reason"`
	Label   string `json:"label"`
}

// Access decides reads by models.
type Access interface {
	Check(ctx context.Context, r Reader, s Subject) (Decision, error)
}

// Facts are everything Decide needs about a subject, gathered by Check.
type Facts struct {
	Kind       string
	PageID     string
	Path       string   // a page's path
	RecordType string   // a record type
	Maps       []string // the maps the subject is on (a page: every map an item it describes is placed on)
	Label      string   // the effective label before provider rules
	LabelFrom  string   // where it came from ("page label", "branch X on map M", "type default")
}

// Decide is the decision table (DESIGN §33.19): scope, then the label, then the
// provider rules, which only tighten. Label rules match the label after the subject
// rules (record type, map, page).
func Decide(sc ReaderScope, provider string, rules []ProviderRule, f Facts) Decision {
	switch sc.Mode {
	case ScopeNone:
		return Decision{Verdict: Deny, Code: ReasonScopeNone, Reason: "the session's scope is none"}
	case ScopeUnrecorded:
		return Decision{Verdict: Deny, Code: ReasonScopeUnrecord, Reason: "the session is unrecorded"}
	case ScopeRestricted:
		if !inScope(sc, f) {
			return Decision{Verdict: Deny, Code: ReasonOutOfScope, Reason: "outside the session's restricted scope"}
		}
	}
	label := f.Label
	if label == "" {
		label = LabelNormal
	}
	from := ""
	byRule := false
	tighten := func(kind, subject string) {
		for _, r := range rules {
			// an unknown provider ("") is the most restricted reader: every rule applies to it
			if (r.Provider != provider && r.Provider != AnyProvider && provider != "") || r.SubjectKind != kind || r.Subject != subject {
				continue
			}
			if Stricter(label, r.Effect) != label {
				label, byRule, from = r.Effect, true, "provider rule "+r.Provider+" / "+kind+" "+subject
			}
		}
	}
	switch f.Kind {
	case SubjectRecordType:
		tighten("record_type", f.RecordType)
	case SubjectPage:
		tighten("page", f.PageID)
	}
	for _, m := range f.Maps {
		tighten("map", m)
	}
	for range 2 { // a label rule can lead to another (ask → never)
		tighten("label", label)
	}
	switch label {
	case LabelNever:
		if byRule {
			return Decision{Verdict: Deny, Code: ReasonProviderNever, Reason: from, Label: label}
		}
		return Decision{Verdict: Deny, Code: ReasonLabelNever, Reason: f.LabelFrom, Label: label}
	case LabelAsk:
		if byRule {
			return Decision{Verdict: Ask, Code: ReasonProviderAsk, Reason: from, Label: label}
		}
		return Decision{Verdict: Ask, Code: ReasonLabelAsk, Reason: f.LabelFrom, Label: label}
	}
	return Decision{Verdict: Allow, Code: ReasonAllowed, Reason: "", Label: LabelNormal}
}

// inScope applies a restricted scope: pages by path prefix or by a map one of their
// items is placed on, record types by name, maps and branches by map.
func inScope(sc ReaderScope, f Facts) bool {
	switch f.Kind {
	case SubjectRecordType:
		return slices.Contains(sc.RecordTypes, f.RecordType)
	case SubjectPage:
		if PathInScope(sc.Paths, f.Path) {
			return true
		}
	}
	for _, m := range f.Maps {
		if slices.Contains(sc.Maps, m) {
			return true
		}
	}
	return false
}

// PathInScope reports whether a page path is under one of the prefixes (whole
// segments; a leading "/" of a prefix is ignored).
func PathInScope(prefixes []string, path string) bool {
	for _, p := range prefixes {
		p = strings.Trim(p, "/")
		if p == "" {
			continue
		}
		if path == p || strings.HasPrefix(path, p+"/") {
			return true
		}
	}
	return false
}

type storeAccess struct{ s *Store }

// NewAccess returns the Access the hub uses.
var NewAccess = func(s *Store) Access { return storeAccess{s} }

// Check gathers the facts of a subject and decides. An unknown subject is denied as
// not found, so absence and denial read the same to a model.
func (a storeAccess) Check(ctx context.Context, r Reader, s Subject) (Decision, error) {
	f, err := a.s.AccessFacts(ctx, r.UserID, s)
	if err != nil {
		var e Error
		if errors.Is(err, ErrNotFound) || errors.As(err, &e) {
			return Decision{Verdict: Deny, Code: ReasonUnknownSubject, Reason: "not found"}, nil
		}
		return Decision{Verdict: Deny, Code: ReasonUnknownSubject}, err
	}
	rules, err := a.s.ProviderRules(ctx, r.UserID, "")
	if err != nil {
		return Decision{Verdict: Deny}, err
	}
	return Decide(r.Scope, r.Provider, rules, f), nil
}

// AccessFacts gathers what Decide needs about a subject.
func (s *Store) AccessFacts(ctx context.Context, user string, sub Subject) (Facts, error) {
	f := Facts{Kind: sub.Kind}
	switch sub.Kind {
	case SubjectPage:
		p, err := s.Page(ctx, user, sub.PageID)
		if err != nil {
			return f, err
		}
		f.PageID, f.Path = p.ID, p.Path
		f.Label, f.LabelFrom, err = s.EffectivePageLabel(ctx, user, p.ID)
		if err != nil {
			return f, err
		}
		links, err := s.PageItemLinks(ctx, user, p.ID)
		if err != nil {
			return f, err
		}
		for _, l := range links {
			ps, err := s.ItemPlacements(ctx, user, l.ItemID)
			if err != nil {
				return f, err
			}
			for _, pl := range ps {
				if !slices.Contains(f.Maps, pl.MapID) {
					f.Maps = append(f.Maps, pl.MapID)
				}
			}
		}
		slices.Sort(f.Maps)
	case SubjectRecordType:
		if sub.RecordType == "" {
			return f, notFoundf("no record type")
		}
		f.RecordType = sub.RecordType
		l, err := s.TypeLabel(ctx, user, sub.RecordType)
		if err != nil {
			return f, err
		}
		f.Label, f.LabelFrom = l, "record type "+sub.RecordType
	case SubjectMap, SubjectBranch:
		m, err := s.Map(ctx, user, sub.MapID)
		if err != nil {
			return f, err
		}
		f.Maps = []string{m.ID}
		item := sub.ItemID
		if sub.Kind == SubjectMap {
			item = m.RootItem
		}
		f.Label = LabelNormal
		if item != "" {
			l, from, err := s.EffectiveBranchLabel(ctx, user, m.ID, item)
			if err != nil {
				return f, err
			}
			f.Label = l
			if from != "" {
				f.LabelFrom = "branch " + from + " on map " + m.ID
			}
		}
	default:
		return f, notFoundf("unknown subject kind %q", sub.Kind)
	}
	return f, nil
}
