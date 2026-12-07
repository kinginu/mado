package hub

import (
	"context"
	"path"
	"strings"

	"github.com/kinginu/mado/internal/kb"
)

// Which pages belong to a project (DESIGN §38.1). A project's folder is the folder
// its page lies in, unless another project page shares that folder (or the page is at
// the top): then it is the project page's own path. A page belongs to the project
// whose folder is the longest prefix of its path; a project page to itself.

// projectFolders maps each of the user's project pages to its folder.
func projectFolders(pages []kb.Page) map[string]string {
	byDir := map[string]int{}
	for _, p := range pages {
		if p.Type == PageTypeProject {
			byDir[path.Dir(p.Path)]++
		}
	}
	out := map[string]string{}
	for _, p := range pages {
		if p.Type != PageTypeProject {
			continue
		}
		dir := path.Dir(p.Path)
		if dir == "." || dir == "/" || byDir[dir] > 1 {
			dir = p.Path
		}
		out[p.ID] = dir
	}
	return out
}

// projectOfPage is the project a page belongs to, "" when none.
func projectOfPage(p kb.Page, folders map[string]string) string {
	if p.Type == PageTypeProject {
		return p.ID
	}
	best, bestLen := "", -1
	for id, dir := range folders {
		if strings.HasPrefix(p.Path, dir+"/") && len(dir) > bestLen {
			best, bestLen = id, len(dir)
		}
	}
	return best
}

// pageProject is the project of one page, "" when none or on error.
func (h *Hub) pageProject(ctx context.Context, user, pageID string) string {
	if h.kb == nil {
		return ""
	}
	pages, err := h.kb.store.Pages(ctx, user, "")
	if err != nil {
		return ""
	}
	for _, p := range pages {
		if p.ID == pageID {
			return projectOfPage(p, projectFolders(pages))
		}
	}
	return ""
}

// projectPageSet lists the pages that belong to a project, the project page first.
func (h *Hub) projectPageSet(ctx context.Context, user, project string) ([]kb.Page, error) {
	pages, err := h.kb.store.Pages(ctx, user, "")
	if err != nil {
		return nil, err
	}
	folders := projectFolders(pages)
	var out []kb.Page
	for _, p := range pages {
		if projectOfPage(p, folders) != project {
			continue
		}
		if p.ID == project {
			out = append([]kb.Page{p}, out...)
		} else {
			out = append(out, p)
		}
	}
	return out, nil
}
