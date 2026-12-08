package hub

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/kinginu/mado/internal/kb"
)

// Page lists (DESIGN §41.6): a data-pages embed resolved for the person and for models,
// and the start-up backfill of the header properties it reads.

// backfillPropertyRefs indexes the header properties of pages saved before the index.
func (h *Hub) backfillPropertyRefs(ctx context.Context) {
	if h.kb == nil {
		return
	}
	n, err := h.kb.store.BackfillPropertyRefs(ctx)
	if err != nil {
		h.log.Warn("kb: header properties backfill", "err", err)
		return
	}
	h.log.Info("kb: header properties backfill", "pages", n)
}

// pageListAccess says how a model sees a listed page: absent, title only or whole.
type pageListAccess func(ctx context.Context, id string) (show, titleOnly bool)

// kbPageList resolves one embed of page self; access nil is the person's (every page).
func (h *Hub) kbPageList(ctx context.Context, user string, self *kb.Page, ref string, access pageListAccess) (kb.PageList, map[string]bool) {
	l := h.kb.store.PageList(ctx, user, self, ref)
	titleOnly := map[string]bool{}
	if access != nil && l.Error == "" {
		kept := l.Rows[:0]
		for _, r := range l.Rows {
			show, only := access(ctx, r.ID)
			if !show {
				continue
			}
			if only {
				titleOnly[r.ID] = true
			}
			kept = append(kept, r)
		}
		l.Rows = kept
		// title-only pages go last, so their place in a sort reveals nothing
		slices.SortStableFunc(l.Rows, func(a, b kb.PageListRow) int { return cmp.Compare(b2i(titleOnly[a.ID]), b2i(titleOnly[b.ID])) })
	}
	l.Cap()
	return l, titleOnly
}

// pageListHeads are the reader view's column names.
var pageListHeads = map[string]string{"title": "ページ", "type": "種類", "status": "状態", "period": "期間", "date": "日付",
	"updated": "更新", "folder": "フォルダ"}

// pageListMarkdown renders a resolved list for the reader view: at most
// kbReaderTableRows rows and the count; a title-only page shows no other cell.
func pageListMarkdown(l kb.PageList, titleOnly map[string]bool) string {
	if l.Error != "" {
		return "（" + l.Error + "）"
	}
	if len(l.Rows) == 0 {
		return "（ページなし）"
	}
	esc := func(s string) string { return strings.ReplaceAll(s, "|", `\|`) }
	var b strings.Builder
	b.WriteString("|")
	for _, k := range l.Keys {
		b.WriteString(" " + pageListHeads[k] + " |")
	}
	b.WriteString("\n|" + strings.Repeat("---|", len(l.Keys)) + "\n")
	rows := l.Rows
	if len(rows) > kbReaderTableRows {
		rows = rows[:kbReaderTableRows]
	}
	for _, r := range rows {
		b.WriteString("|")
		for _, k := range l.Keys {
			c := r.Cell(k, l.Folder)
			switch {
			case k == "title":
				c += " (page:" + r.ID + ")"
				if titleOnly[r.ID] {
					c += " [ask]"
				}
			case titleOnly[r.ID]:
				c = ""
			}
			b.WriteString(" " + esc(c) + " |")
		}
		b.WriteString("\n")
	}
	if len(rows) < l.Total {
		fmt.Fprintf(&b, "（%d 件中 %d 件。続きは search prefix=%s）\n", l.Total, len(rows), l.Folder)
	} else {
		fmt.Fprintf(&b, "（%d 件）\n", l.Total)
	}
	return b.String()
}

// kbPersonPages is the person's reader view of a page's lists (every page visible).
func (h *Hub) kbPersonPages(user, pageID string) func(context.Context, string) (string, error) {
	return func(ctx context.Context, ref string) (string, error) {
		p, err := h.kb.store.Page(ctx, user, pageID)
		if err != nil {
			return "", err
		}
		l, _ := h.kbPageList(ctx, user, p, ref, nil)
		return pageListMarkdown(l, nil), nil
	}
}

// pageListEmbed resolves a page's lists through the access rules: never pages are
// absent, ask pages show their title only.
func (t *kbToolSet) pageListEmbed(v *kb.AccessView, self *kb.Page) func(context.Context, string) (string, error) {
	access := func(ctx context.Context, id string) (bool, bool) {
		d, err := v.Page(ctx, id)
		if err != nil || d.Verdict == kb.Deny {
			return false, false
		}
		return true, d.Verdict == kb.Ask && t.approved != kbPageGrant(id)
	}
	return func(ctx context.Context, ref string) (string, error) {
		l, only := t.h.kbPageList(ctx, t.user(), self, ref, access)
		return pageListMarkdown(l, only), nil
	}
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}
