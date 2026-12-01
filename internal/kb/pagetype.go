package kb

import (
	"embed"
	"fmt"
	"html"
	"io/fs"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/BurntSushi/toml"
)

// Page types (docs/page-vocabulary.md, DESIGN §33.1): one embedded TOML file per type
// in pagetypes/, plus pagetypes/roles.toml with the vocabulary's roles. Adding a type
// is adding a file.

//go:embed pagetypes/*.toml
var pageTypeFS embed.FS

// RolePart is the role of a sub-topic section; its heading is the author's.
const RolePart = "part"

// SkeletonEntry is one role of a type's skeleton, in order.
type SkeletonEntry struct {
	Role     string   `json:"role" toml:"role"`
	Heading  string   `json:"heading" toml:"-"`
	Required bool     `json:"required" toml:"required"`
	Repeat   bool     `json:"repeat" toml:"repeat"`
	Lead     bool     `json:"lead,omitempty" toml:"lead"`           // must precede every top-level part
	Nest     []string `json:"nest,omitempty" toml:"nest"`           // roles allowed in nested sections
	Cites    bool     `json:"cites,omitempty" toml:"cites"`         // typed references (cite) allowed in its list
	MinParts int      `json:"min_parts,omitempty" toml:"min_parts"` // fewer nested parts is a warning
	Hint     string   `json:"hint,omitempty" toml:"hint"`
}

// PageType is a declarative page type.
type PageType struct {
	Name        string            `json:"name" toml:"name"`
	Title       string            `json:"title" toml:"title"`
	Description string            `json:"description,omitempty" toml:"description"`
	Properties  []string          `json:"properties" toml:"properties"`
	AddRoles    map[string]string `json:"-" toml:"roles"`
	Skeleton    []SkeletonEntry   `json:"skeleton" toml:"skeleton"`
	// Roles maps every role the type uses (skeleton and nested) to its heading ("" for part).
	Roles map[string]string `json:"roles" toml:"-"`
}

var typeNameRe = regexp.MustCompile(`^[a-z][a-z0-9-]{0,39}$`)
var roleNameRe = regexp.MustCompile(`^[a-z][a-z0-9-]{0,39}$`)

type pageTypeSet struct {
	types    map[string]*PageType
	order    []string
	headings map[string]string // every role with a fixed heading, across all types
}

var pageTypes = mustLoadPageTypes(pageTypeFS)

func mustLoadPageTypes(fsys fs.FS) *pageTypeSet {
	set, err := loadPageTypes(fsys)
	if err != nil {
		panic("kb: page types: " + err.Error())
	}
	return set
}

func decodeStrict(b []byte, v any) error {
	md, err := toml.Decode(string(b), v)
	if err != nil {
		return err
	}
	if und := md.Undecoded(); len(und) > 0 {
		return fmt.Errorf("unknown keys %v", und)
	}
	return nil
}

func loadPageTypes(fsys fs.FS) (*pageTypeSet, error) {
	set := &pageTypeSet{types: map[string]*PageType{}, headings: map[string]string{}}
	var base struct {
		Roles map[string]string `toml:"roles"`
	}
	b, err := fs.ReadFile(fsys, "pagetypes/roles.toml")
	if err != nil {
		return nil, err
	}
	if err := decodeStrict(b, &base); err != nil {
		return nil, fmt.Errorf("roles.toml: %w", err)
	}
	addRole := func(file, role, heading string) error {
		if !roleNameRe.MatchString(role) || role == RolePart {
			return fmt.Errorf("%s: bad role name %q", file, role)
		}
		if w := headingWarning(heading); w != "" || heading == "" {
			return fmt.Errorf("%s: heading %q of %s: %s", file, heading, role, w)
		}
		if old, ok := set.headings[role]; ok && old != heading {
			return fmt.Errorf("%s: role %s already has the heading %q", file, role, old)
		}
		set.headings[role] = heading
		return nil
	}
	for r, h := range base.Roles {
		if err := addRole("roles.toml", r, h); err != nil {
			return nil, err
		}
	}
	names, err := fs.Glob(fsys, "pagetypes/*.toml")
	if err != nil {
		return nil, err
	}
	sort.Strings(names)
	var parsed []*PageType
	for _, n := range names {
		if n == "pagetypes/roles.toml" {
			continue
		}
		b, err := fs.ReadFile(fsys, n)
		if err != nil {
			return nil, err
		}
		var t PageType
		if err := decodeStrict(b, &t); err != nil {
			return nil, fmt.Errorf("%s: %w", n, err)
		}
		if "pagetypes/"+t.Name+".toml" != n || !typeNameRe.MatchString(t.Name) {
			return nil, fmt.Errorf("%s defines the type %q", n, t.Name)
		}
		if t.Title == "" || len(t.Skeleton) == 0 {
			return nil, fmt.Errorf("%s: title and skeleton are required", n)
		}
		for r, h := range t.AddRoles {
			if err := addRole(n, r, h); err != nil {
				return nil, err
			}
		}
		parsed = append(parsed, &t)
	}
	for _, t := range parsed {
		t.Roles = map[string]string{RolePart: ""}
		seen := map[string]bool{}
		for i := range t.Skeleton {
			e := &t.Skeleton[i]
			h, ok := set.headings[e.Role]
			if !ok {
				return nil, fmt.Errorf("%s: role %q has no heading in any type file", t.Name, e.Role)
			}
			if seen[e.Role] {
				return nil, fmt.Errorf("%s: role %s is listed twice", t.Name, e.Role)
			}
			seen[e.Role] = true
			e.Heading = h
			t.Roles[e.Role] = h
			for _, nr := range e.Nest {
				if nr == RolePart {
					continue
				}
				nh, ok := set.headings[nr]
				if !ok {
					return nil, fmt.Errorf("%s: nested role %q is unknown", t.Name, nr)
				}
				t.Roles[nr] = nh
			}
		}
		for _, p := range t.Properties {
			if strings.TrimSpace(p) != p || p == "" {
				return nil, fmt.Errorf("%s: property %q", t.Name, p)
			}
		}
		set.types[t.Name] = t
		set.order = append(set.order, t.Name)
	}
	return set, nil
}

// PageTypes lists the page types in name order. The values are shared; do not modify them.
func PageTypes() []*PageType {
	out := make([]*PageType, 0, len(pageTypes.order))
	for _, n := range pageTypes.order {
		out = append(out, pageTypes.types[n])
	}
	return out
}

// LookupPageType returns a page type by name.
func LookupPageType(name string) (*PageType, bool) {
	t, ok := pageTypes.types[name]
	return t, ok
}

// RoleHeading is the fixed heading of a role ("" for part or an unknown role).
func RoleHeading(role string) string { return pageTypes.headings[role] }

func (t *PageType) entry(role string) (int, *SkeletonEntry) {
	for i := range t.Skeleton {
		if t.Skeleton[i].Role == role {
			return i, &t.Skeleton[i]
		}
	}
	return -1, nil
}

// nestAllowed lists the roles a section of this role may nest; a top-level part nests parts and examples.
func (t *PageType) nestAllowed(role string) []string {
	if role == RolePart {
		return []string{RolePart, "example"}
	}
	if _, e := t.entry(role); e != nil {
		return e.Nest
	}
	return nil
}

// SkeletonHTML is a new page of this type: the header with the title and the required
// sections with their fixed headings and empty bodies. The checker accepts it (empty
// sections are warnings).
func (t *PageType) SkeletonHTML(title, item string) string {
	var b strings.Builder
	b.WriteString(`<article data-type="` + t.Name + `"`)
	if item != "" {
		b.WriteString(` data-item="` + html.EscapeString(item) + `"`)
	}
	b.WriteString(">\n<header>\n  <h1>" + escapeText(title) + "</h1>\n</header>\n")
	for _, e := range t.Skeleton {
		if !e.Required {
			continue
		}
		fmt.Fprintf(&b, "\n<section id=\"%s\" data-role=\"%s\">\n  <h2>%s</h2>\n</section>\n", e.Role, e.Role, e.Heading)
	}
	b.WriteString("</article>\n")
	return b.String()
}

func (t *PageType) roleNames() []string {
	var out []string
	for _, e := range t.Skeleton {
		out = append(out, e.Role)
	}
	return out
}

func (t *PageType) hasRole(role string) bool {
	_, ok := t.Roles[role]
	return ok || slices.Contains(t.roleNames(), role)
}
