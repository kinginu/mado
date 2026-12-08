package kb

import "encoding/json"

// Group kinds of a placement's child list (DESIGN §33.5).
const (
	GroupPlain        = "plain"
	GroupAlternatives = "alternatives"
	GroupSequence     = "sequence"
	GroupTradeoff     = "tradeoff"
	GroupParts        = "parts"
)

var groupKinds = []string{GroupPlain, GroupAlternatives, GroupSequence, GroupTradeoff, GroupParts}

// Map arrangements and states.
const (
	ArrangeHybrid = "hybrid"
	ArrangeBlocks = "blocks"

	MapDraft  = "draft"
	MapFrozen = "frozen"

	EditionProposed  = "proposed"
	EditionAdopted   = "adopted"
	EditionDiscarded = "discarded"
)

// Author kinds of page versions and provenance events. An import has no model and no
// provider; like a model's, its sections start unread for the person.
const (
	ActorPerson = "person"
	ActorModel  = "model"
	ActorImport = "import"
)

func checkActor(kind string) error {
	if kind != ActorPerson && kind != ActorModel && kind != ActorImport {
		return errorf("actor kind %q: expected person, model or import", kind)
	}
	return nil
}

// Provenance event kinds (DESIGN §33.8).
const (
	EventCreated   = "created"
	EventEdited    = "edited"
	EventReviewed  = "reviewed"
	EventRead      = "read"
	EventDiscussed = "discussed"
)

var eventKinds = []string{EventCreated, EventEdited, EventReviewed, EventRead, EventDiscussed}

// Session sources in kb_sessions.
const (
	SourceMado       = "mado"
	SourceClaudeCode = "claude-code"
	SourceEditor     = "editor"
	SourceImport     = "import"
)

// Understanding levels and read states (DESIGN §33.7).
const (
	Unrated = "unrated"
	Unknown = "unknown"
	Vague   = "vague"
	Known   = "known"

	StateRead   = "read"
	StateUnread = "unread"
)

var levels = []string{Unrated, Unknown, Vague, Known}

// Access labels, ordered from open to closed, and session scopes (DESIGN §33.9).
const (
	LabelNormal = "normal"
	LabelAsk    = "ask"
	LabelNever  = "never"

	ScopeNormal     = "normal"
	ScopeRestricted = "restricted"
	ScopeNone       = "none"
	ScopeUnrecorded = "unrecorded"
)

var labels = []string{LabelNormal, LabelAsk, LabelNever}
var scopes = []string{ScopeNormal, ScopeRestricted, ScopeNone, ScopeUnrecorded}

// Item is a concept, independent of maps and pages.
type Item struct {
	ID        string          `json:"id"`
	Ja        string          `json:"ja"`
	En        string          `json:"en"`
	GlossJa   string          `json:"gloss_ja,omitempty"`
	GlossEn   string          `json:"gloss_en,omitempty"`
	HomeMap   string          `json:"home_map,omitempty"`
	Meta      json.RawMessage `json:"meta,omitempty"`
	CreatedAt int64           `json:"created_at"`
	UpdatedAt int64           `json:"updated_at"`
}

// Map is one flat sheet. Hues maps region item ids to hue degrees; Layout is the
// maps track's arrangement parameters, opaque to the store.
type Map struct {
	ID          string          `json:"id"`
	TitleJa     string          `json:"title_ja"`
	TitleEn     string          `json:"title_en"`
	RootItem    string          `json:"root_item"`
	Arrangement string          `json:"arrangement"`
	State       string          `json:"state"`
	Edition     int             `json:"edition"`
	Hues        map[string]int  `json:"hues"`
	Layout      json.RawMessage `json:"layout,omitempty"`
	CreatedAt   int64           `json:"created_at"`
	UpdatedAt   int64           `json:"updated_at"`
	FrozenAt    int64           `json:"frozen_at,omitempty"`
}

// Placement is an item on a map. Row, Col and Indent are nil until laid out.
type Placement struct {
	MapID   string `json:"map_id"`
	ItemID  string `json:"item_id"`
	Parent  string `json:"parent"`
	Ord     int    `json:"ord"`
	Group   string `json:"group"`
	AxisJa  string `json:"axis_ja,omitempty"`
	AxisEn  string `json:"axis_en,omitempty"`
	TraitJa string `json:"trait_ja,omitempty"`
	TraitEn string `json:"trait_en,omitempty"`
	Expect  int    `json:"expect,omitempty"`
	Region  string `json:"region"`
	Block   string `json:"block"`
	Depth   int    `json:"depth"`
	Row     *int   `json:"row"`
	Col     *int   `json:"col"`
	Indent  *int   `json:"indent"`
}

// PlacementSpec is what a caller may set on a placement; the store keeps order,
// region, block and depth.
type PlacementSpec struct {
	ItemID  string `json:"item_id"`
	Parent  string `json:"parent"`
	Group   string `json:"group,omitempty"`
	AxisJa  string `json:"axis_ja,omitempty"`
	AxisEn  string `json:"axis_en,omitempty"`
	TraitJa string `json:"trait_ja,omitempty"`
	TraitEn string `json:"trait_en,omitempty"`
	Expect  int    `json:"expect,omitempty"`
}

// Region is a top-level branch's block on the grid (DESIGN §33.6).
type Region struct {
	Region       string          `json:"region"`
	Side         string          `json:"side"`
	Ord          int             `json:"ord"`
	Row          int             `json:"row"`
	Col          int             `json:"col"`
	Rows         int             `json:"rows"`
	Cols         int             `json:"cols"`
	Shape        json.RawMessage `json:"shape"`
	ReservedRows int             `json:"reserved_rows"`
	UsedRows     int             `json:"used_rows"`
	Overflow     bool            `json:"overflow"`
}

// Link is a cross-link between two placements of one map.
type Link struct {
	MapID string `json:"map_id"`
	From  string `json:"from"`
	To    string `json:"to"`
	Ja    string `json:"ja"`
	En    string `json:"en,omitempty"`
}

// Position is one placement's stored grid position.
type Position struct {
	ItemID string `json:"item_id"`
	Row    int    `json:"row"`
	Col    int    `json:"col"`
	Indent int    `json:"indent"`
}

// Layout is a whole map's positions and region blocks.
type Layout struct {
	Positions []Position `json:"positions"`
	Regions   []Region   `json:"regions"`
}

// Metrics compare two layouts of the same map (an edition against the current one).
type Metrics struct {
	Common           int     `json:"common"`
	Moved            int     `json:"moved"`
	MeanDisplacement float64 `json:"mean_displacement"`
	MaxDisplacement  float64 `json:"max_displacement"`
	MaxItem          string  `json:"max_item,omitempty"`
	OrderViolations  int     `json:"order_violations"`
}

// Edition is a stored layout of a map: proposed, adopted or discarded.
type Edition struct {
	MapID       string  `json:"map_id"`
	Edition     int     `json:"edition"`
	Arrangement string  `json:"arrangement"`
	State       string  `json:"state"`
	Snapshot    Layout  `json:"snapshot"`
	Metrics     Metrics `json:"metrics"`
	CreatedAt   int64   `json:"created_at"`
	DecidedAt   int64   `json:"decided_at,omitempty"`
}

// MapTree is a map with all its placements (in parent then sibling order) and links.
type MapTree struct {
	Map        *Map        `json:"map"`
	Placements []Placement `json:"placements"`
	Links      []Link      `json:"links"`
	Regions    []Region    `json:"regions"`
}

// Page is a stored page. HTML is the canonical source.
type Page struct {
	ID        string `json:"id"`
	Path      string `json:"path"`
	Title     string `json:"title"`
	Type      string `json:"type"`
	HTML      string `json:"html,omitempty"`
	Version   int64  `json:"version"`
	Label     string `json:"label"`
	Lead      string `json:"lead,omitempty"`
	Item      string `json:"item,omitempty"`
	CreatedAt int64  `json:"created_at"`
	UpdatedAt int64  `json:"updated_at"`
	// Props are the header properties; only the page lists fill them.
	Props map[string]string `json:"props,omitempty"`
}

// Section is one row of a page's section index.
type Section struct {
	PageID  string   `json:"page_id"`
	ID      string   `json:"id"`
	Parent  string   `json:"parent,omitempty"`
	Ord     int      `json:"ord"`
	Depth   int      `json:"depth"`
	Role    string   `json:"role"`
	Items   []string `json:"items,omitempty"`
	Heading string   `json:"heading"`
	Version int64    `json:"version"`
	HTML    string   `json:"html,omitempty"`
	Text    string   `json:"text,omitempty"`
	hash    string   // own-content hash, compared on save
}

// PageVersion is one stored version of a page.
type PageVersion struct {
	PageID     string   `json:"page_id"`
	Version    int64    `json:"version"`
	HTML       string   `json:"html,omitempty"`
	AuthorKind string   `json:"author_kind"`
	Model      string   `json:"model,omitempty"`
	SessionID  string   `json:"session_id,omitempty"`
	Summary    string   `json:"summary,omitempty"`
	Changed    []string `json:"changed"`
	At         int64    `json:"at"`
}

// Author is who makes a change: the person (Model empty) or a model in a session.
type Author struct {
	Kind      string `json:"kind"`
	Model     string `json:"model,omitempty"`
	SessionID string `json:"session_id,omitempty"`
	Summary   string `json:"summary,omitempty"`
}

// Patch ops.
const (
	PatchReplace = "replace"
	PatchInsert  = "insert"
	PatchDelete  = "delete"
)

// SectionPatch is one section-level edit. Replace and delete name the section and its
// current version; insert puts HTML after the section After, or first inside Parent
// when After is empty.
type SectionPatch struct {
	Op      string `json:"op"`
	ID      string `json:"id,omitempty"`
	Version int64  `json:"version,omitempty"`
	After   string `json:"after,omitempty"`
	Parent  string `json:"parent,omitempty"`
	HTML    string `json:"html,omitempty"`
}

// ItemLink says which page or section (SectionID "" = the whole page) describes an item.
type ItemLink struct {
	ItemID    string `json:"item_id"`
	PageID    string `json:"page_id"`
	SectionID string `json:"section_id"`
}

// Ref is a typed external reference or an attachment link found in a page.
type Ref struct {
	SectionID string `json:"section_id"`
	Kind      string `json:"kind"`
	Ref       string `json:"ref"`
	Title     string `json:"title,omitempty"`
}

// Attachment is a file stored with a page (the bytes live in the hub's files).
type Attachment struct {
	PageID    string `json:"page_id"`
	Name      string `json:"name"`
	FileID    string `json:"file_id"`
	Mime      string `json:"mime"`
	Size      int64  `json:"size"`
	SHA256    string `json:"sha256,omitempty"`
	CreatedAt int64  `json:"created_at"`
}

// SessionInfo is a session known to the provenance.
type SessionInfo struct {
	SessionID string `json:"session_id"`
	Source    string `json:"source"`
	Title     string `json:"title"`
	ActorKind string `json:"actor_kind"`
	Model     string `json:"model,omitempty"`
	Provider  string `json:"provider,omitempty"`
	StartedAt int64  `json:"started_at,omitempty"`
	EndedAt   int64  `json:"ended_at,omitempty"`
}

// Event is one provenance event. Sections empty: the page as a whole.
type Event struct {
	ID        int64    `json:"id"`
	PageID    string   `json:"page_id,omitempty"`
	MapID     string   `json:"map_id,omitempty"`
	Version   int64    `json:"version,omitempty"`
	Kind      string   `json:"kind"`
	ActorKind string   `json:"actor_kind"`
	Model     string   `json:"model,omitempty"`
	SessionID string   `json:"session_id,omitempty"`
	Summary   string   `json:"summary,omitempty"`
	Sections  []string `json:"sections"`
	At        int64    `json:"at"`
}

// ReadMark is the read state of one section at one version.
type ReadMark struct {
	PageID    string `json:"page_id"`
	SectionID string `json:"section_id"`
	Version   int64  `json:"version"`
	State     string `json:"state"`
	At        int64  `json:"at"`
	UpdatedAt int64  `json:"updated_at,omitempty"`
}

// Understanding is the person's recalled understanding of an item.
type Understanding struct {
	ItemID    string `json:"item_id"`
	Level     string `json:"level"`
	At        int64  `json:"at"`
	UpdatedAt int64  `json:"updated_at,omitempty"`
}

// ReadingPosition is where the person stopped in a page; Offset is the fraction 0..1
// of the section's height.
type ReadingPosition struct {
	PageID    string  `json:"page_id"`
	SectionID string  `json:"section_id"`
	Offset    float64 `json:"offset"`
	At        int64   `json:"at"`
	UpdatedAt int64   `json:"updated_at,omitempty"`
}

// Bookmark on a section; Active false is a removal kept for sync.
type Bookmark struct {
	PageID    string `json:"page_id"`
	SectionID string `json:"section_id"`
	Active    bool   `json:"active"`
	Note      string `json:"note,omitempty"`
	At        int64  `json:"at"`
	UpdatedAt int64  `json:"updated_at,omitempty"`
}

// Marks is a batch of marks, as synced by clients.
type Marks struct {
	Read          []ReadMark        `json:"read"`
	Understanding []Understanding   `json:"understanding"`
	Positions     []ReadingPosition `json:"positions"`
	Bookmarks     []Bookmark        `json:"bookmarks"`
}

// SessionScope is what one session may read (DESIGN §33.9).
type SessionScope struct {
	SessionID string   `json:"session_id"`
	Scope     string   `json:"scope"`
	Maps      []string `json:"maps"`
	Types     []string `json:"types"`
	UpdatedAt int64    `json:"updated_at,omitempty"`
}

// ProviderRule overrides access for one model provider. SubjectKind is "label",
// "record_type", "map" or "page"; Effect is a label.
type ProviderRule struct {
	Provider    string `json:"provider"`
	SubjectKind string `json:"subject_kind"`
	Subject     string `json:"subject"`
	Effect      string `json:"effect"`
}
