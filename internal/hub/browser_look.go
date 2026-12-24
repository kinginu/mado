package hub

import (
	"context"
	"encoding/json"
	"strings"

	brw "github.com/kinginu/mado/internal/browser"
	"github.com/kinginu/mado/internal/kb"
	"github.com/kinginu/mado/internal/prompts"
	"github.com/kinginu/mado/internal/tools"
)

// Page text through the read path (DESIGN §36.7): a look whose text is over the hub's
// result cap returns its first part and the read marker; read more:H hands out the rest
// from a browser handle. Every part is wrapped as untrusted page content on its own and
// remembered by the tripwire when it is given to the model.

// browserLookMeta is a browser handle's own data (kb.Handle.Meta).
type browserLookMeta struct {
	Host string `json:"host"`
	Note string `json:"note,omitempty"` // mado's line after the last part
}

// browserLook returns a look's text: the header, the page text wrapped, then note. The
// text is cut at brw.LookCeiling and defused once as a whole, so a part's boundary
// cannot join two halves of a marker.
func (h *Hub) browserLook(ctx context.Context, s *Session, header, host, text, note string) (tools.Result, error) {
	text, cut := brw.CapRunes(text, brw.LookCeiling)
	if cut && note == "" {
		note = prompts.BrowserLookCut
	}
	text = brw.DefuseMarkers(text)
	if len(text) <= browserPartRoom(header, note) {
		return tools.Result{Text: h.browserPartText(s, "", header, host, text, 0, note)}, nil
	}
	id := ""
	if h.kb != nil {
		meta, _ := json.Marshal(browserLookMeta{Host: host, Note: note})
		id, _ = h.kb.store.PutHandleOf(ctx, s.OwnerSub, s.ID, kb.HandleBrowser, string(meta), text)
	}
	if id == "" { // no handle store: the first part and the cut's note
		note = prompts.BrowserLookCut
	}
	return tools.Result{Text: h.browserPartText(s, id, header, host, text, 0, note)}, nil
}

// browserMore is read more:H of a browser handle, for the session that made it while
// its browser switch is on.
func (h *Hub) browserMore(s *Session, hd *kb.Handle, cursor int) (tools.Result, error) {
	if h.br == nil || !h.store.SessionBrowser(s.ID).On {
		return tools.Result{}, notFound("no handle " + hd.ID + " (the browser is off for this chat)")
	}
	var m browserLookMeta
	_ = json.Unmarshal([]byte(hd.Meta), &m)
	header := "page: " + m.Host + " (continued)\n"
	return tools.Result{Text: h.browserPartText(s, hd.ID, header, m.Host, hd.Text, cursor, m.Note)}, nil
}

// browserPartText is the part of text from cursor that fits the result cap: header,
// the part wrapped, then the read marker when more follows (id "" gives none), else note.
func (h *Hub) browserPartText(s *Session, id, header, host, text string, cursor int, note string) string {
	part, next := kb.Paginate(text, cursor, browserPartRoom(header, note))
	if next > 0 {
		part = part[:strings.LastIndex(part, "[続き cursor=")]
	}
	h.brSafe().trip.Remember(s.ID, host, part)
	out := header + brw.WrapUntrusted(part) + "\n"
	switch {
	case next > 0 && id != "":
		return withMarker(out, id, next)
	case next > 0 || note != "":
		return out + note + "\n"
	}
	return out
}

// browserPartRoom is the room for page text in one result after header, the wrapper,
// the marker and note.
func browserPartRoom(header, note string) int {
	return kbResultCap - len(header) - len(brw.UntrustedOpen) - len(brw.UntrustedClose) - 3 - max(kbMarkerRoom, len(note)+1)
}
