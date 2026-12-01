package kbimport

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/kinginu/mado/internal/kb"
)

// The import's own state: which source file became which page, at which version and
// with which generated HTML, so a re-import updates instead of duplicating and can tell
// the sections someone edited since.
func init() {
	kb.AddSchema(
		`CREATE TABLE IF NOT EXISTS kbimport_pages(user_id TEXT NOT NULL, source TEXT NOT NULL, key TEXT NOT NULL,
			page_id TEXT NOT NULL, html_hash TEXT NOT NULL, version INTEGER NOT NULL, imported_at INTEGER NOT NULL,
			PRIMARY KEY(user_id, source, key))`,
		`CREATE INDEX IF NOT EXISTS kbimport_pages_page ON kbimport_pages(user_id, page_id)`,
		`CREATE TABLE IF NOT EXISTS kbimport_maps(user_id TEXT NOT NULL, source TEXT NOT NULL, plan TEXT NOT NULL,
			map_id TEXT NOT NULL, created_at INTEGER NOT NULL, PRIMARY KEY(user_id, source, plan))`,
		`ALTER TABLE kbimport_maps ADD COLUMN fingerprint TEXT NOT NULL DEFAULT ''`,
		`CREATE TABLE IF NOT EXISTS kbimport_runs(user_id TEXT NOT NULL, id TEXT NOT NULL, kind TEXT NOT NULL,
			source TEXT NOT NULL, request TEXT NOT NULL, state TEXT NOT NULL, progress TEXT NOT NULL DEFAULT '{}',
			report TEXT NOT NULL DEFAULT '', error TEXT NOT NULL DEFAULT '', started_at INTEGER NOT NULL,
			ended_at INTEGER NOT NULL DEFAULT 0, PRIMARY KEY(user_id, id))`,
	)
}

// Files stores attachment bytes for a page (the hub's files in production).
type Files interface {
	PutAttachment(ctx context.Context, user, pageID string, a *Attachment) error
}

// Env is where an import writes.
type Env struct {
	Store    *kb.Store
	Files    Files
	User     string
	DryRun   bool
	Progress func(done, total int, current string)
	Now      func() time.Time
}

type mapping struct {
	pageID   string
	htmlHash string
	version  int64
}

type known struct {
	planned map[string]bool            // items that exist or will
	ids     map[string]map[string]bool // batch page id -> section and figure ids
	skipped map[string]bool
}

// Apply stores a converted batch: items, pages (created, updated or left alone),
// attachments and draft maps, and fills the report.
func Apply(ctx context.Context, env Env, b *Batch, rep *Report) error {
	st, user := env.Store, env.User
	if b.Source == "" {
		return errors.New("an import needs a source name (it keys the page mapping)")
	}
	now := time.Now
	if env.Now != nil {
		now = env.Now
	}
	session := fmt.Sprintf("import-%d", now().UnixMilli())
	author := kb.Author{Kind: kb.ActorImport, SessionID: session}
	maps, err := loadMappings(ctx, st.DB, user, b.Source)
	if err != nil {
		return err
	}
	if err := assignIDs(ctx, st, user, b, maps); err != nil {
		return err
	}
	// items
	kn := &known{planned: map[string]bool{}, ids: map[string]map[string]bool{}, skipped: map[string]bool{}}
	for _, it := range b.Items {
		if _, err := st.Item(ctx, user, it.ID); err == nil {
			rep.Items = append(rep.Items, ItemReport{ID: it.ID, Ja: it.Ja, En: it.En, Status: "reused"})
		} else if env.DryRun {
			rep.Items = append(rep.Items, ItemReport{ID: it.ID, Ja: it.Ja, En: it.En, Status: StatusPlanned})
		} else if _, err := st.CreateItem(ctx, user, it); err != nil {
			rep.errorf("item %s: %v", it.ID, err)
			continue
		} else {
			rep.Items = append(rep.Items, ItemReport{ID: it.ID, Ja: it.Ja, En: it.En, Status: StatusCreated})
		}
		kn.planned[it.ID] = true
	}
	byID := map[string]*Page{}
	for _, p := range b.Pages {
		byID[p.ID] = p
		kn.ids[p.ID] = p.targetIDs()
	}
	// resolve and check until no further page drops out
	type checked struct {
		html      string
		fallbacks int
		err       error
	}
	results := map[*Page]*checked{}
	for round := 0; round < 6; round++ {
		dropped := false
		for _, p := range b.Pages {
			if kn.skipped[p.ID] {
				continue
			}
			resolveLinks(p, b, kn)
			html, fb, err := checkWithFallback(ctx, st, user, p, kn, rep)
			if prev := results[p]; prev != nil {
				fb += prev.fallbacks
			}
			results[p] = &checked{html: html, fallbacks: fb, err: err}
			if err != nil {
				kn.skipped[p.ID] = true
				dropped = true
			}
		}
		if !dropped {
			break
		}
	}
	for _, p := range b.Pages {
		for _, l := range p.Links {
			if l.missing {
				rep.unresolved(l.File, l.Line, linkName(l))
			}
		}
	}
	if !env.DryRun {
		_ = st.PutSession(ctx, user, kb.SessionInfo{SessionID: session, Source: kb.SourceImport, Title: "取り込み: " + b.Source,
			ActorKind: kb.ActorImport, StartedAt: now().UnixMilli()})
	}
	for i, p := range b.Pages {
		if env.Progress != nil {
			env.Progress(i, len(b.Pages), p.Key)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		res := results[p]
		pr := PageReport{Key: p.Key, File: p.File, ID: p.ID, Path: p.Path, Type: p.Type, Label: p.Label, Sections: p.SectionCount(),
			Rewrite: p.Rewrite, NeedDesc: p.NeedDesc}
		if res == nil || res.err != nil {
			pr.Status = StatusSkipped
			if res != nil {
				pr.Error = res.err.Error()
			}
			rep.addPage(pr)
			continue
		}
		pr.Fallbacks, pr.Bytes = res.fallbacks, len(res.html)
		a := author
		a.Summary = "import: " + p.File
		m, mapped := maps[p.Key]
		if env.DryRun {
			pr.Status = StatusPlanned
			if mapped && m.htmlHash == Hash(res.html, 32) {
				pr.Status = StatusUnchanged
			}
			pr.Warnings = warningsOf(ctx, st, user, p, kn, res.html)
			rep.addPage(pr)
			continue
		}
		if mapped {
			writeUpdate(ctx, env, b.Source, p, m, res.html, kn, a, &pr, rep)
		} else {
			writeCreate(ctx, env, b.Source, p, res.html, kn, a, &pr)
		}
		rep.addPage(pr)
	}
	if env.Progress != nil {
		env.Progress(len(b.Pages), len(b.Pages), "")
	}
	for _, mp := range b.Maps {
		createMap(ctx, env, b.Source, mp, author, rep)
	}
	return nil
}

func linkName(l *Link) string {
	if l.Anchor != "" {
		return l.Target + "#" + l.Anchor
	}
	return l.Target
}

func loadMappings(ctx context.Context, db *sql.DB, user, source string) (map[string]mapping, error) {
	rows, err := db.QueryContext(ctx, `SELECT key, page_id, html_hash, version FROM kbimport_pages WHERE user_id=? AND source=?`, user, source)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]mapping{}
	for rows.Next() {
		var k string
		var m mapping
		if err := rows.Scan(&k, &m.pageID, &m.htmlHash, &m.version); err != nil {
			return nil, err
		}
		out[k] = m
	}
	return out, rows.Err()
}

// assignIDs gives mapped pages their stored ids and new pages free ids and paths.
func assignIDs(ctx context.Context, st *kb.Store, user string, b *Batch, maps map[string]mapping) error {
	takenID := map[string]bool{}
	takenPath := map[string]bool{}
	rows, err := st.DB.QueryContext(ctx, `SELECT id, path FROM kb_pages WHERE user_id=?`, user)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id, p string
		if err := rows.Scan(&id, &p); err != nil {
			rows.Close()
			return err
		}
		takenID[id], takenPath[p] = true, true
	}
	rows.Close()
	for _, p := range b.Pages {
		if m, ok := maps[p.Key]; ok {
			p.ID = m.pageID
			takenID[p.ID] = true
		}
	}
	for _, p := range b.Pages {
		if _, ok := maps[p.Key]; ok {
			continue
		}
		base := p.ID
		for i := 2; takenID[p.ID]; i++ {
			p.ID = clipID(base, 58) + fmt.Sprintf("-%d", i)
		}
		takenID[p.ID] = true
		basePath := p.Path
		for i := 2; takenPath[p.Path]; i++ {
			p.Path = basePath + fmt.Sprintf(" (%d)", i)
		}
		takenPath[p.Path] = true
	}
	return nil
}

// targetIDs are the section and figure ids other pages may link to.
func (p *Page) targetIDs() map[string]bool {
	ids := map[string]bool{}
	var walk func([]*Sec)
	walk = func(ss []*Sec) {
		for _, s := range ss {
			ids[s.ID] = true
			for _, bl := range s.Blocks {
				if bl.Kind == "figure" {
					if id := figureIDOf(bl.HTML); id != "" {
						ids[id] = true
					}
				}
			}
			walk(s.subs())
		}
	}
	walk(p.Secs)
	return ids
}

func figureIDOf(h string) string {
	const pre = `<figure id="`
	if strings.HasPrefix(h, pre) {
		if e := strings.IndexByte(h[len(pre):], '"'); e > 0 {
			return h[len(pre) : len(pre)+e]
		}
	}
	return ""
}

func resolveLinks(p *Page, b *Batch, kn *known) {
	for _, l := range p.Links {
		l.href, l.missing = "", false
		href, ok := b.Resolve(p, l)
		if ok && strings.HasPrefix(href, "page:") {
			id, _, _ := strings.Cut(strings.TrimPrefix(href, "page:"), "#")
			if kn.skipped[id] {
				ok = false
			}
		}
		if ok {
			l.href = href
		} else {
			l.missing = true
		}
	}
}

// knownFor resolves the targets of html for the checker, with the batch overlaid.
func knownFor(ctx context.Context, st *kb.Store, user string, p *Page, kn *known, html string) (*kb.KnownTargets, error) {
	t := kb.CollectTargets(html)
	k, err := st.ResolveKnown(ctx, user, p.ID, t)
	if err != nil {
		return nil, err
	}
	for _, it := range t.Items {
		if kn.planned[it] {
			k.Items[it] = true
		}
	}
	for _, pid := range t.Pages {
		if ids, ok := kn.ids[pid]; ok && !kn.skipped[pid] && pid != p.ID {
			k.Pages[pid] = ids
		}
	}
	for _, a := range p.Attach {
		k.Attachments[a.Name] = true
		if k.AttachmentTypes != nil {
			k.AttachmentTypes[a.Name] = a.Mime
		}
	}
	k.Records = map[string]bool{}
	return k, nil
}

// checkWithFallback renders and checks a page; each block the checker refuses is
// shrunk to a code block with its source (a list item to its text) and the page is
// checked again. A page whose errors are outside any block is refused.
func checkWithFallback(ctx context.Context, st *kb.Store, user string, p *Page, kn *known, rep *Report) (string, int, error) {
	fallbacks := 0
	for attempt := 0; attempt < 50; attempt++ {
		html, spans := p.render()
		k, err := knownFor(ctx, st, user, p, kn, html)
		if err != nil {
			return "", fallbacks, err
		}
		_, err = kb.Checker{}.Check(kb.WithKnown(ctx, k), p.Type, html)
		if err == nil {
			return html, fallbacks, nil
		}
		var ce *kb.CheckError
		if !errors.As(err, &ce) {
			return "", fallbacks, err
		}
		fixed := false
		var first string
		for _, pr := range ce.Problems {
			if pr.Severity != "error" {
				continue
			}
			if first == "" {
				first = fmt.Sprintf("line %d: %s (%s)", pr.Line, pr.Message, pr.Code)
			}
			for _, sp := range spans {
				if pr.Line >= sp.from && pr.Line <= sp.to {
					if shrink(sp, p) {
						fixed = true
						fallbacks++
						rep.Note(sp.b.File, sp.b.Line, "fallback-code", pr.Code+": "+pr.Message)
					}
					break
				}
			}
		}
		if !fixed {
			return "", fallbacks, errors.New(first)
		}
	}
	return "", fallbacks, errors.New("too many fallbacks")
}

func shrink(sp span, p *Page) bool {
	b := sp.b
	if b.Kind == "fallback" {
		return false
	}
	switch {
	case sp.sec.Role == "summary":
		b.HTML = P(Esc(SummaryText(PlainText(p.resolve(b.HTML)))))
		if PlainText(b.HTML) == "" {
			b.HTML = P(Esc(p.Title + "についてのメモ．"))
		}
	case b.Kind == "li":
		b.HTML = "<li>" + Esc(PlainText(p.resolve(b.HTML))) + "</li>"
	default:
		b.HTML = Pre(b.Src)
	}
	b.Kind = "fallback"
	return true
}

func warningsOf(ctx context.Context, st *kb.Store, user string, p *Page, kn *known, html string) []Warning {
	k, err := knownFor(ctx, st, user, p, kn, html)
	if err != nil {
		return nil
	}
	parsed, err := kb.Checker{}.Check(kb.WithKnown(ctx, k), p.Type, html)
	if err != nil {
		return nil
	}
	return toWarnings(parsed.Warnings)
}

func toWarnings(ps []kb.Problem) []Warning {
	var out []Warning
	for _, w := range ps {
		if w.Severity == "warning" {
			out = append(out, Warning{Code: w.Code, Line: w.Line, Section: w.Section, Message: w.Message})
		}
	}
	return out
}

func writeCreate(ctx context.Context, env Env, src string, p *Page, html string, kn *known, a kb.Author, pr *PageReport) {
	st, user := env.Store, env.User
	k, err := knownFor(ctx, st, user, p, kn, html)
	if err != nil {
		pr.Status, pr.Error = StatusFailed, err.Error()
		return
	}
	res, err := st.CreatePageWith(kb.WithKnown(ctx, k), user, kb.NewPage{ID: p.ID, Path: p.Path, Title: p.Title, Type: p.Type, HTML: html,
		Label: p.Label}, a, kb.SaveOptions{})
	if err != nil {
		pr.Status, pr.Error = StatusFailed, err.Error()
		return
	}
	for _, at := range p.Attach {
		if env.Files == nil {
			break
		}
		if err := env.Files.PutAttachment(ctx, user, p.ID, at); err != nil {
			_ = st.DeletePage(ctx, user, p.ID)
			pr.Status, pr.Error = StatusFailed, "attachment "+at.Name+": "+err.Error()
			return
		}
	}
	pr.Status, pr.Version, pr.Warnings = StatusCreated, res.Page.Version, toWarnings(res.Warnings)
	if err := putMapping(ctx, env, src, p, html, res.Page.Version); err != nil {
		pr.Error = "mapping: " + err.Error()
	}
}

func putMapping(ctx context.Context, env Env, src string, p *Page, html string, version int64) error {
	_, err := env.Store.DB.ExecContext(ctx, `INSERT INTO kbimport_pages(user_id, source, key, page_id, html_hash, version, imported_at)
		VALUES(?,?,?,?,?,?,?) ON CONFLICT(user_id, source, key) DO UPDATE SET page_id=excluded.page_id, html_hash=excluded.html_hash,
		version=excluded.version, imported_at=excluded.imported_at`, env.User, src, p.Key, p.ID, Hash(html, 32), version,
		time.Now().UnixMilli())
	return err
}

// writeUpdate re-imports a page: sections edited since the last import are kept as
// they are (conflicts), sections deleted since are not brought back.
func writeUpdate(ctx context.Context, env Env, src string, p *Page, m mapping, html string, kn *known, a kb.Author, pr *PageReport, rep *Report) {
	st, user := env.Store, env.User
	cur, err := st.Page(ctx, user, p.ID)
	if errors.Is(err, kb.ErrNotFound) {
		pr.Status, pr.Error = StatusSkipped, "deleted since the last import"
		return
	} else if err != nil {
		pr.Status, pr.Error = StatusFailed, err.Error()
		return
	}
	pr.Path, pr.Label = cur.Path, cur.Label
	newHash := Hash(html, 32)
	if newHash == m.htmlHash {
		pr.Status, pr.Version = StatusUnchanged, cur.Version
		return
	}
	secs, err := st.Sections(ctx, user, p.ID)
	if err != nil {
		pr.Status, pr.Error = StatusFailed, err.Error()
		return
	}
	edited := map[string]kb.Section{}
	present := map[string]bool{}
	for _, s := range secs {
		present[s.ID] = true
		if s.Version > m.version {
			edited[s.ID] = s
		}
	}
	// sections the import wrote that are gone now were deleted on purpose
	if old, err := st.Version(ctx, user, p.ID, m.version); err == nil {
		if idx, err := kb.IndexSections(old.HTML); err == nil {
			for _, s := range idx {
				if !present[s.ID] && p.Find(s.ID) != nil {
					removeSec(p, s.ID)
					pr.Conflicts = append(pr.Conflicts, s.ID+" (deleted)")
				}
			}
		}
	}
	for _, s := range secs {
		e, ok := edited[s.ID]
		if !ok || s.Parent != "" && edited[s.Parent].ID != "" {
			continue
		}
		full, err := st.GetSection(ctx, user, p.ID, s.ID)
		if err != nil {
			continue
		}
		pr.Conflicts = append(pr.Conflicts, s.ID)
		if t := p.Find(s.ID); t != nil {
			t.Raw = full.HTML
			continue
		}
		keep := &Sec{ID: e.ID, Raw: full.HTML}
		if par := p.Find(e.Parent); par != nil && e.Parent != "" {
			par.Kids = append(par.Kids, keep)
		} else {
			insertBeforeTail(p, keep)
		}
	}
	merged, _ := p.render()
	k, err := knownFor(ctx, st, user, p, kn, merged)
	if err != nil {
		pr.Status, pr.Error = StatusFailed, err.Error()
		return
	}
	res, err := st.ReplacePageWith(kb.WithKnown(ctx, k), user, p.ID, cur.Version, merged, a, kb.SaveOptions{})
	if err != nil {
		pr.Status, pr.Error = StatusFailed, err.Error()
		return
	}
	if env.Files != nil {
		have := map[string]bool{}
		if as, err := st.Attachments(ctx, user, p.ID); err == nil {
			for _, x := range as {
				have[x.Name] = true
			}
		}
		for _, at := range p.Attach {
			if !have[at.Name] {
				if err := env.Files.PutAttachment(ctx, user, p.ID, at); err != nil {
					rep.errorf("%s: attachment %s: %v", p.Key, at.Name, err)
				}
			}
		}
	}
	pr.Status, pr.Version, pr.Warnings = StatusUpdated, res.Page.Version, toWarnings(res.Warnings)
	if len(pr.Conflicts) > 0 {
		pr.Status = StatusConflicted
	}
	if err := putMapping(ctx, env, src, p, html, res.Page.Version); err != nil {
		pr.Error = "mapping: " + err.Error()
	}
}

func removeSec(p *Page, id string) {
	var walk func([]*Sec) []*Sec
	walk = func(ss []*Sec) []*Sec {
		out := ss[:0]
		for _, s := range ss {
			if s.ID == id {
				continue
			}
			s.Kids = walk(s.Kids)
			bs := s.Blocks[:0]
			for _, b := range s.Blocks {
				if b.Sub != nil {
					if b.Sub.ID == id {
						continue
					}
					b.Sub.Kids = walk(b.Sub.Kids)
				}
				bs = append(bs, b)
			}
			s.Blocks = bs
			out = append(out, s)
		}
		return out
	}
	p.Secs = walk(p.Secs)
}

// insertBeforeTail puts a kept section before the trailing metadata and references.
func insertBeforeTail(p *Page, s *Sec) {
	at := len(p.Secs)
	for at > 0 {
		r := p.Secs[at-1]
		if r.Role == "sources" || r.Role == "references" || r.ID == "meta" {
			at--
			continue
		}
		break
	}
	p.Secs = append(p.Secs[:at], append([]*Sec{s}, p.Secs[at:]...)...)
}

func createMap(ctx context.Context, env Env, source string, mp MapPlan, a kb.Author, rep *Report) {
	st, user := env.Store, env.User
	nodes := countNodes(mp.Root)
	mr := MapReport{ID: mp.ID, Title: mp.TitleJa, Nodes: nodes, Status: StatusPlanned}
	if env.DryRun {
		rep.Maps = append(rep.Maps, mr)
		return
	}
	var existing, fp string
	var createdAt int64
	_ = st.DB.QueryRowContext(ctx, `SELECT map_id, fingerprint, created_at FROM kbimport_maps WHERE user_id=? AND source=? AND plan=?`,
		user, source, mp.ID).Scan(&existing, &fp, &createdAt)
	if existing != "" {
		if m, err := st.Map(ctx, user, existing); err == nil {
			mr.ID = existing
			growMap(ctx, env, source, mp, m, fp, createdAt, a, &mr)
			rep.Maps = append(rep.Maps, mr)
			return
		}
	}
	id := mp.ID
	for i := 2; ; i++ {
		if _, err := st.Map(ctx, user, id); err != nil {
			break
		}
		id = fmt.Sprintf("%s-%d", mp.ID, i)
	}
	mr.ID = id
	if _, err := st.CreateMapFromOutline(ctx, user, kb.Map{ID: id, TitleJa: mp.TitleJa, TitleEn: mp.TitleEn, Arrangement: kb.ArrangeHybrid},
		mp.Root, a); err != nil {
		mr.Status, mr.Error = StatusFailed, err.Error()
	} else {
		mr.Status = StatusCreated
		fp, _ := mapFingerprint(ctx, st, user, id)
		_, _ = st.DB.ExecContext(ctx, `INSERT OR REPLACE INTO kbimport_maps(user_id, source, plan, map_id, created_at, fingerprint)
			VALUES(?,?,?,?,?,?)`, user, source, mp.ID, id, time.Now().UnixMilli(), fp)
	}
	rep.Maps = append(rep.Maps, mr)
}

// growMap adds the planned nodes a draft map from an earlier import lacks, under their
// planned parents in planned order, unless the map was frozen or changed since.
func growMap(ctx context.Context, env Env, source string, mp MapPlan, m *kb.Map, fp string, createdAt int64, a kb.Author, mr *MapReport) {
	st, user := env.Store, env.User
	t, err := st.Tree(ctx, user, m.ID)
	if err != nil {
		mr.Status, mr.Error = StatusFailed, err.Error()
		return
	}
	mr.Nodes = len(t.Placements)
	ops := missingNodes(mp.Root, t)
	if len(ops) == 0 {
		mr.Status = StatusUnchanged
		return
	}
	touched, err := mapTouched(ctx, st, user, m.ID, fp, createdAt)
	switch {
	case err != nil:
		mr.Status, mr.Error = StatusFailed, err.Error()
		return
	case m.State != kb.MapDraft:
		mr.Status, mr.Conflict = StatusConflicted, fmt.Sprintf("frozen since the import; left as it is, %d planned nodes not added", len(ops))
		return
	case touched:
		mr.Status, mr.Conflict = StatusConflicted, fmt.Sprintf("edited since the import; left as it is, %d planned nodes not added", len(ops))
		return
	}
	for i := 0; i < len(ops); i += 200 {
		chunk := ops[i:min(i+200, len(ops))]
		if _, err := st.ApplyStructure(ctx, user, m.ID, chunk, a); err != nil {
			mr.Error = err.Error()
			break
		}
		mr.Added += len(chunk)
	}
	mr.Nodes += mr.Added
	mr.Status = StatusUpdated
	if mr.Added == 0 {
		mr.Status = StatusFailed
	}
	// the importer's own additions leave the map untouched for the next run
	if fp, err := mapFingerprint(ctx, st, user, m.ID); err == nil {
		_, _ = st.DB.ExecContext(ctx, `UPDATE kbimport_maps SET fingerprint=? WHERE user_id=? AND source=? AND plan=?`, fp, user, source, mp.ID)
	}
}

// missingNodes lists inserts for the planned nodes the map lacks, in pre-order, each at
// its planned position among the siblings already there. A different root adds nothing.
func missingNodes(root kb.OutlineNode, t *kb.MapTree) []kb.StructureOp {
	on := map[string]bool{}
	for _, p := range t.Placements {
		on[p.ItemID] = true
	}
	if !on[root.ID] {
		return nil
	}
	var ops []kb.StructureOp
	var walk func(n kb.OutlineNode, parent string, at int)
	walk = func(n kb.OutlineNode, parent string, at int) {
		if n.ID == "" {
			return
		}
		if !on[n.ID] {
			on[n.ID] = true
			op := kb.StructureOp{Op: kb.OpInsert, Item: n.ID, Parent: parent, At: &at}
			if n.Ja != "" {
				op.New = &kb.Item{Ja: n.Ja, En: n.En, GlossJa: n.GlossJa, GlossEn: n.GlossEn}
			}
			ops = append(ops, op)
		}
		present := 0
		for _, c := range n.Children {
			walk(c, n.ID, present)
			if on[c.ID] {
				present++
			}
		}
	}
	walk(root, "", 0)
	return ops
}

// mapTouched tells whether a map changed since the importer last wrote it: its
// structure differs from the recorded fingerprint, or (rows from before fingerprints)
// a map event by anyone but an import exists.
func mapTouched(ctx context.Context, st *kb.Store, user, mapID, fp string, createdAt int64) (bool, error) {
	if fp != "" {
		cur, err := mapFingerprint(ctx, st, user, mapID)
		return cur != fp, err
	}
	evs, err := st.MapEvents(ctx, user, mapID)
	if err != nil {
		return false, err
	}
	for _, e := range evs {
		if e.ActorKind != kb.ActorImport && e.At >= createdAt {
			return true, nil
		}
	}
	return false, nil
}

// mapFingerprint hashes a map's structure: placements with parent, order and group
// fields, and links. Positions are left out: a draft is laid out afresh anyway.
func mapFingerprint(ctx context.Context, st *kb.Store, user, mapID string) (string, error) {
	t, err := st.Tree(ctx, user, mapID)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	for _, p := range t.Placements {
		fmt.Fprintf(&b, "p\t%s\t%s\t%d\t%s\t%s\t%s\t%s\t%s\t%d\n", p.ItemID, p.Parent, p.Ord, p.Group, p.AxisJa, p.AxisEn, p.TraitJa, p.TraitEn, p.Expect)
	}
	for _, l := range t.Links {
		fmt.Fprintf(&b, "l\t%s\t%s\t%s\t%s\n", l.From, l.To, l.Ja, l.En)
	}
	return Hash(b.String(), 32), nil
}

func countNodes(n kb.OutlineNode) int {
	c := 1
	for _, k := range n.Children {
		c += countNodes(k)
	}
	return c
}
