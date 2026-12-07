package kb

import (
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/html"
)

// The basis of statements (DESIGN §39.7): a label per section (settled, observed,
// hypothesis) with the facts of an observation as section attributes. What the system
// knows itself (who wrote a section when, re-verifications, corrections, review flags)
// is server data, not page text.

// Basis labels.
const (
	BasisSettled    = "settled"
	BasisObserved   = "observed"
	BasisHypothesis = "hypothesis"
)

// BasisLabels are the labels in their order.
var BasisLabels = []string{BasisSettled, BasisObserved, BasisHypothesis}

func validBasis(v string) bool {
	for _, b := range BasisLabels {
		if v == b {
			return true
		}
	}
	return false
}

var (
	basisDateRe   = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
	basisCommitRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/+:@-]{0,63}$`)
	basisTokenRe  = regexp.MustCompile(`^[^\s"'<>]{1,200}$`)
)

func checkBasis(v string) string {
	if !validBasis(v) {
		return "settled, observed or hypothesis"
	}
	return ""
}

func checkBasisDate(v string) string {
	if !basisDateRe.MatchString(v) {
		return "a date YYYY-MM-DD"
	}
	return ""
}

func checkBasisCommit(v string) string {
	if !basisCommitRe.MatchString(v) {
		return "a commit or a version (letters, digits, . _ / + : @ -, at most 64)"
	}
	return ""
}

func checkBasisEnv(v string) string {
	if strings.TrimSpace(v) == "" || utf8.RuneCountInString(v) > 80 || strings.ContainsAny(v, "\n\r") {
		return "an environment in one line of at most 80 characters"
	}
	return ""
}

func checkBasisDepends(v string) string {
	fs := strings.Fields(v)
	if len(fs) == 0 || len(fs) > 20 {
		return "1 to 20 space-separated paths, components or versions"
	}
	for _, f := range fs {
		if !basisTokenRe.MatchString(f) {
			return "space-separated paths, components or versions without quotes or angle brackets"
		}
	}
	return ""
}

// SectionBasis is a section's own basis attributes ("" when absent).
type SectionBasis struct {
	Basis    string   `json:"basis,omitempty"`
	Observed string   `json:"observed,omitempty"`
	Commit   string   `json:"commit,omitempty"`
	Env      string   `json:"env,omitempty"`
	Depends  []string `json:"depends,omitempty"`
}

// PageBasis is a page's basis attributes: the article's default and every section's own.
type PageBasis struct {
	Default  string
	Sections map[string]SectionBasis
	// Parent maps a nested section to its parent, which it inherits a label from.
	Parent map[string]string
	Order  []string
}

// ParseBasis reads the basis attributes of a page's HTML.
func ParseBasis(src string) (*PageBasis, error) {
	_, art, err := parseLenient(src)
	if err != nil {
		return nil, err
	}
	pb := &PageBasis{Default: attr(art, "data-basis"), Sections: map[string]SectionBasis{}, Parent: map[string]string{}}
	var walk func(n *html.Node, parent string)
	walk = func(n *html.Node, parent string) {
		for _, x := range elems(n) {
			if !isEl(x, "section") {
				continue
			}
			id := attr(x, "id")
			pb.Order = append(pb.Order, id)
			pb.Sections[id] = SectionBasis{Basis: attr(x, "data-basis"), Observed: attr(x, "data-observed"), Commit: attr(x, "data-commit"),
				Env: attr(x, "data-env"), Depends: strings.Fields(attr(x, "data-depends"))}
			if parent != "" {
				pb.Parent[id] = parent
			}
			walk(x, id)
		}
	}
	walk(art, "")
	return pb, nil
}

// Label is a section's effective label: its own, its parent's, the page's, then the
// folder's default ("" = none).
func (pb *PageBasis) Label(section, folderDefault string) string {
	for id := section; id != ""; id = pb.Parent[id] {
		if b := pb.Sections[id].Basis; b != "" {
			return b
		}
	}
	if pb.Default != "" {
		return pb.Default
	}
	return folderDefault
}

// BasisFacts are what the reader view shows about one section.
type BasisFacts struct {
	Label     string
	Observed  string // the attribute, else the date the section was last written
	Commit    string
	Env       string
	Depends   []string
	Verified  string   // the latest re-verification date
	Corrected string   // the latest correction's date
	Was       string   // what that correction replaced
	Changed   []string // the review flags: what changed under a cited section
}

// Tag is the compact reader-view tag: [observed 2026-11-20 9f3c2e1 P300; re-verified
// 2026-11-28; depends a.h] [corrected 2026-11-20: was "…"] [basis changed: …].
func (f BasisFacts) Tag() string {
	var parts []string
	switch f.Label {
	case BasisSettled, BasisHypothesis:
		parts = append(parts, "["+f.Label+"]")
	case BasisObserved:
		head := strings.TrimSpace(strings.Join([]string{"observed", f.Observed, f.Commit, f.Env}, " "))
		head = strings.Join(strings.Fields(head), " ")
		if f.Verified != "" {
			head += "; re-verified " + f.Verified
		}
		if len(f.Depends) > 0 {
			head += "; depends " + strings.Join(f.Depends, " ")
		}
		parts = append(parts, "["+head+"]")
	}
	if f.Corrected != "" {
		parts = append(parts, fmt.Sprintf("[corrected %s: was %q]", f.Corrected, clipRunes(f.Was, 120)))
	}
	for _, c := range f.Changed {
		parts = append(parts, "[basis changed: "+c+"]")
	}
	return strings.Join(parts, " ")
}

func clipRunes(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n-1]) + "…"
}

// basisSchema holds the server side of the basis: folder defaults, re-verifications,
// corrections and the review flags they raise on citing sections.
func init() {
	AddSchema(`CREATE TABLE IF NOT EXISTS kb_folder_basis(user_id TEXT NOT NULL, path TEXT NOT NULL, basis TEXT NOT NULL,
  updated_at INTEGER NOT NULL, PRIMARY KEY(user_id, path))`,
		`CREATE TABLE IF NOT EXISTS kb_verifications(user_id TEXT NOT NULL, page_id TEXT NOT NULL, section_id TEXT NOT NULL,
  session_id TEXT NOT NULL DEFAULT '', actor_kind TEXT NOT NULL, evidence TEXT NOT NULL DEFAULT '', at INTEGER NOT NULL)`,
		`CREATE INDEX IF NOT EXISTS kb_verifications_section ON kb_verifications(user_id, page_id, section_id, at)`,
		`CREATE TABLE IF NOT EXISTS kb_corrections(id INTEGER PRIMARY KEY AUTOINCREMENT, user_id TEXT NOT NULL, page_id TEXT NOT NULL,
  section_id TEXT NOT NULL, was TEXT NOT NULL, now TEXT NOT NULL, evidence TEXT NOT NULL DEFAULT '', session_id TEXT NOT NULL DEFAULT '',
  actor_kind TEXT NOT NULL, version INTEGER NOT NULL DEFAULT 0, at INTEGER NOT NULL)`,
		`CREATE INDEX IF NOT EXISTS kb_corrections_section ON kb_corrections(user_id, page_id, section_id, at)`,
		`CREATE TABLE IF NOT EXISTS kb_basis_flags(user_id TEXT NOT NULL, page_id TEXT NOT NULL, section_id TEXT NOT NULL,
  correction_id INTEGER NOT NULL, state TEXT NOT NULL DEFAULT 'open', created_at INTEGER NOT NULL, decided_at INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY(user_id, page_id, section_id, correction_id))`,
		`CREATE INDEX IF NOT EXISTS kb_basis_flags_open ON kb_basis_flags(user_id, state)`)
}

// BasisPageTables are the basis tables keyed by a page (deleted and archived with it).
var BasisPageTables = []string{"kb_verifications", "kb_corrections", "kb_basis_flags"}
