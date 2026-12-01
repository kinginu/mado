package kbimport

import (
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

// Page statuses in the report.
const (
	StatusCreated    = "created"
	StatusUpdated    = "updated"
	StatusUnchanged  = "unchanged"
	StatusConflicted = "conflicted" // updated except for sections edited since the last import
	StatusSkipped    = "skipped"    // the checker still refused it after the fallbacks, or it was deleted
	StatusFailed     = "failed"
	StatusPlanned    = "planned" // dry run
)

// Report is the outcome of one import, as JSON and as text (Text).
type Report struct {
	Kind       string `json:"kind"` // vault | latex
	Source     string `json:"source"`
	DryRun     bool   `json:"dry_run"`
	StartedAt  int64  `json:"started_at"`
	EndedAt    int64  `json:"ended_at"`
	DurationMS int64  `json:"duration_ms"`

	Pages          []PageReport     `json:"pages"`
	Counts         map[string]int   `json:"counts"` // per status
	Sections       int              `json:"sections"`
	WarningsByCode map[string]int   `json:"warnings_by_code"`
	Approx         []Approx         `json:"approximations"`
	ApproxByKind   map[string]int   `json:"approximations_by_kind"`
	Unresolved     []Unresolved     `json:"unresolved_links"`
	Figures        []FigureReport   `json:"figures,omitempty"`
	Items          []ItemReport     `json:"items,omitempty"`
	Maps           []MapReport      `json:"maps,omitempty"`
	Tags           map[string]int   `json:"tags,omitempty"`
	Errors         []string         `json:"errors,omitempty"`
	Extra          map[string]int64 `json:"extra,omitempty"`

	mu sync.Mutex
}

// PageReport is one page.
type PageReport struct {
	Key       string    `json:"key"`
	File      string    `json:"file"`
	ID        string    `json:"id"`
	Path      string    `json:"path"`
	Type      string    `json:"type"`
	Label     string    `json:"label,omitempty"`
	Status    string    `json:"status"`
	Sections  int       `json:"sections"`
	Bytes     int       `json:"bytes"`
	Version   int64     `json:"version,omitempty"`
	Rewrite   bool      `json:"needs_rewrite,omitempty"`     // 概要/要点 were generated
	NeedDesc  []string  `json:"needs_description,omitempty"` // figures whose description was generated
	Warnings  []Warning `json:"warnings,omitempty"`
	Conflicts []string  `json:"conflicts,omitempty"` // sections kept as edited
	Fallbacks int       `json:"fallbacks,omitempty"` // blocks shrunk to code after a checker error
	Error     string    `json:"error,omitempty"`
}

// Warning is a checker warning of a stored page.
type Warning struct {
	Code    string `json:"code"`
	Line    int    `json:"line"`
	Section string `json:"section,omitempty"`
	Message string `json:"message"`
}

// Approx is a construct that was approximated or dropped.
type Approx struct {
	File   string `json:"file"`
	Line   int    `json:"line"`
	Kind   string `json:"kind"`
	Detail string `json:"detail,omitempty"`
}

// Unresolved is a link whose target is not in the import set.
type Unresolved struct {
	File   string `json:"file"`
	Line   int    `json:"line"`
	Target string `json:"target"`
}

// FigureReport is one figure.
type FigureReport struct {
	File   string `json:"file"`
	Figure string `json:"figure"`
	Page   string `json:"page"`
	Mode   string `json:"mode"` // inline | attachment | missing
	Bytes  int    `json:"bytes,omitempty"`
	Reason string `json:"reason,omitempty"`
}

// ItemReport is one item the import created or reused.
type ItemReport struct {
	ID     string `json:"id"`
	Ja     string `json:"ja"`
	En     string `json:"en,omitempty"`
	Status string `json:"status"` // created | reused | planned
}

// MapReport is a generated draft map: created, updated (Added nodes from a larger
// plan), unchanged, conflicted (frozen or edited since the import: left alone), failed
// or planned.
type MapReport struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Status   string `json:"status"`
	Nodes    int    `json:"nodes"`
	Added    int    `json:"added,omitempty"`
	Conflict string `json:"conflict,omitempty"`
	Error    string `json:"error,omitempty"`
}

// NewReport starts a report; Finish closes it.
func NewReport(kind string, dry bool) *Report {
	r := newReport(kind, "", dry)
	r.StartedAt = time.Now().UnixMilli()
	return r
}

// Finish records the end and the duration.
func (r *Report) Finish(started time.Time) {
	r.EndedAt = time.Now().UnixMilli()
	r.StartedAt = started.UnixMilli()
	r.DurationMS = r.EndedAt - r.StartedAt
}

func newReport(kind, source string, dry bool) *Report {
	return &Report{Kind: kind, Source: source, DryRun: dry, Counts: map[string]int{}, WarningsByCode: map[string]int{},
		ApproxByKind: map[string]int{}, Tags: map[string]int{}, Extra: map[string]int64{}}
}

// Note records an approximation.
func (r *Report) Note(file string, line int, kind, detail string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.Approx = append(r.Approx, Approx{File: file, Line: line, Kind: kind, Detail: detail})
	r.ApproxByKind[kind]++
}

func (r *Report) unresolved(file string, line int, target string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.Unresolved = append(r.Unresolved, Unresolved{File: file, Line: line, Target: target})
}

func (r *Report) errorf(format string, a ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.Errors = append(r.Errors, fmt.Sprintf(format, a...))
}

func (r *Report) addPage(pr PageReport) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.Pages = append(r.Pages, pr)
	r.Counts[pr.Status]++
	if pr.Status != StatusSkipped && pr.Status != StatusFailed {
		r.Sections += pr.Sections
	}
	for _, w := range pr.Warnings {
		r.WarningsByCode[w.Code]++
	}
}

// Text is the readable form of the report.
func (r *Report) Text() string {
	var b strings.Builder
	mode := ""
	if r.DryRun {
		mode = " (dry run: nothing stored)"
	}
	fmt.Fprintf(&b, "import %s %s%s in %.1f s\n", r.Kind, r.Source, mode, float64(r.DurationMS)/1000)
	fmt.Fprintf(&b, "pages: %s; sections: %d\n", kv(r.Counts), r.Sections)
	if len(r.WarningsByCode) > 0 {
		fmt.Fprintf(&b, "checker warnings by code: %s\n", kv(r.WarningsByCode))
	}
	if len(r.ApproxByKind) > 0 {
		fmt.Fprintf(&b, "approximated or dropped: %s\n", kv(r.ApproxByKind))
	}
	if len(r.Figures) > 0 {
		m := map[string]int{}
		for _, f := range r.Figures {
			m[f.Mode]++
		}
		fmt.Fprintf(&b, "figures: %s\n", kv(m))
	}
	if len(r.Items) > 0 {
		m := map[string]int{}
		for _, it := range r.Items {
			m[it.Status]++
		}
		fmt.Fprintf(&b, "items: %s\n", kv(m))
	}
	for _, m := range r.Maps {
		switch {
		case m.Status == StatusConflicted:
			fmt.Fprintf(&b, "map %s (%s): %d nodes, conflicted: %s\n", m.ID, m.Title, m.Nodes, m.Conflict)
		case m.Added > 0:
			fmt.Fprintf(&b, "map %s (%s): %d nodes, draft, updated: %d nodes added\n", m.ID, m.Title, m.Nodes, m.Added)
		case m.Error != "":
			fmt.Fprintf(&b, "map %s: %s: %s\n", m.ID, m.Status, m.Error)
		default:
			fmt.Fprintf(&b, "map %s (%s): %d nodes, draft, %s\n", m.ID, m.Title, m.Nodes, m.Status)
		}
		if m.Added > 0 && m.Error != "" {
			fmt.Fprintf(&b, "map %s: stopped: %s\n", m.ID, m.Error)
		}
	}
	if len(r.Tags) > 0 {
		fmt.Fprintf(&b, "tags: %s\n", kv(r.Tags))
	}
	for _, p := range r.Pages {
		if p.Status == StatusUnchanged {
			continue
		}
		fmt.Fprintf(&b, "  %-10s %s  %s", p.Status, p.ID, p.Path)
		if p.Rewrite {
			b.WriteString("  [概要/要点 generated]")
		}
		if len(p.NeedDesc) > 0 {
			fmt.Fprintf(&b, "  [図の説明 generated: %s]", strings.Join(p.NeedDesc, ", "))
		}
		if len(p.Conflicts) > 0 {
			fmt.Fprintf(&b, "  kept edited: %s", strings.Join(p.Conflicts, ", "))
		}
		if p.Fallbacks > 0 {
			fmt.Fprintf(&b, "  fallbacks: %d", p.Fallbacks)
		}
		if p.Error != "" {
			b.WriteString("  error: " + p.Error)
		}
		b.WriteString("\n")
	}
	if len(r.Unresolved) > 0 {
		b.WriteString("unresolved links:\n")
		for _, u := range r.Unresolved {
			fmt.Fprintf(&b, "  %s:%d %s\n", u.File, u.Line, u.Target)
		}
	}
	for _, f := range r.Figures {
		if f.Mode != "inline" {
			fmt.Fprintf(&b, "  figure %s (%s): %s %s\n", f.Figure, f.File, f.Mode, f.Reason)
		}
	}
	if len(r.Approx) > 0 {
		b.WriteString("approximations:\n")
		for _, a := range r.Approx {
			fmt.Fprintf(&b, "  %s:%d %s %s\n", a.File, a.Line, a.Kind, a.Detail)
		}
	}
	for _, e := range r.Errors {
		b.WriteString("error: " + e + "\n")
	}
	return b.String()
}

func kv[V int | int64](m map[string]V) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = fmt.Sprintf("%s %d", k, m[k])
	}
	return strings.Join(parts, ", ")
}
