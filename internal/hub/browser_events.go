package hub

import (
	"context"
	"encoding/json"
	"fmt"

	brw "github.com/kinginu/mado/internal/browser"
	"github.com/kinginu/mado/internal/proto"
)

// Events from the worker's browsers (DESIGN §36.6, §36.9). Owned by the safety-tools
// track: record host and title, the busy flag (effective control paused), dialogs,
// file choosers, downloads (browser_downloads rows), blocked destinations, crashes
// and stops; publish each to the live viewers (browserPublish), the chat's transcript
// (SSE "browser") and, where it is something the page did, the action log.

// onBrowserEvent handles one browser_event from the machine of its session.
func (h *Hub) onBrowserEvent(ctx context.Context, wc *workerConn, m *proto.BrowserEvent) {
	if h.br == nil || h.browserMachine(m.BrowserSessionID) != wc.machineID {
		return
	}
	bs, ok := h.browserSessionByID(m.BrowserSessionID)
	if !ok {
		return
	}
	owner := bs.OwnerSub
	var detail map[string]any
	if len(m.Detail) > 0 && len(m.Detail) <= 8<<10 {
		_ = json.Unmarshal(m.Detail, &detail)
	}
	// The viewers get proto.BrowserEvent's shape with its detail (DESIGN §36.25).
	ev := map[string]any{"kind": m.Kind, "tab_id": m.TabID, "host": capStr(m.Host, 253), "secure": m.Secure,
		"title": capStr(m.Title, 200), "busy": m.Busy}
	if detail != nil {
		ev["detail"] = detail
	}
	str := func(k string, n int) string {
		v, _ := detail[k].(string)
		return capStr(v, n)
	}
	s := &Session{ID: bs.SessionID, OwnerSub: owner}
	switch m.Kind {
	case proto.EvNavigated:
		_ = h.br.store.SetPage(owner, bs.ID, m.Host, m.Title)
		if person, _ := detail["person"].(bool); person && bs.Control == proto.ControlHuman && m.Host != "" {
			// The person's own navigation (their input just before it), not one the page
			// started while they had control (DESIGN §36.26).
			h.browserSanction(owner, bs.SessionID, brw.SiteFromTakeover, []string{brw.Site(m.Host)})
		}
		h.brSafe().setChooser(bs.ID, false)
	case proto.EvBusy:
		if m.Busy != "" && m.Busy != "credential" {
			return
		}
		_ = h.br.store.SetBusy(owner, bs.ID, m.Busy)
	case proto.EvFileChooser:
		h.brSafe().setChooser(bs.ID, true)
	case proto.EvDialog:
		ev["dialog"] = str("type", 20)
		h.browserLog(s, bs, "dialog", str("type", 20), m.Host, bs.Control, "dismissed", "", "", "")
	case proto.EvDownload:
		d := brw.DownloadRow{ID: str("id", 100), OwnerSub: owner, BrowserSessionID: bs.ID, SessionID: bs.SessionID,
			Name: str("name", 255), MIME: str("mime", 100), SHA256: str("sha256", 64), Host: m.Host, State: str("state", 20)}
		if n, ok := detail["size"].(float64); ok && n >= 0 {
			d.Size = int64(n)
		}
		if d.ID != "" && d.State != "" {
			_ = h.br.store.PutDownload(d)
		}
		ev["download"] = map[string]any{"id": d.ID, "name": d.Name, "state": d.State, "size": d.Size}
	case proto.EvBlocked:
		ev["reason"] = str("reason", 40)
		target := m.Host
		// Coalesced refusals (the worker's bounded stream): a count, and for the
		// summary of a flood no host but the number of hosts.
		if n, _ := detail["count"].(float64); n > 1 {
			hosts, _ := detail["hosts"].(float64)
			if m.Host == "" {
				target = fmt.Sprintf("%d requests to %d hosts", int(n), max(int(hosts), 1))
			} else {
				target = fmt.Sprintf("%s (%d times)", m.Host, int(n))
			}
		}
		h.browserLog(s, bs, "proxy", target, m.Host, bs.Control, "blocked", "", str("reason", 40), "")
	case proto.EvCrashed:
		_ = h.br.store.SetState(owner, bs.ID, proto.BrowserError, "crashed")
	case proto.EvStopped:
		if str("reason", 40) == "quota" {
			// The profile or the downloads went over their cap: the owner clears the
			// profile in the browser settings.
			_ = h.br.store.SetState(owner, bs.ID, proto.BrowserError, browserQuotaText)
			ev["notice"] = browserQuotaText
			h.browserLog(s, bs, "browser", "profile over its size cap", "", bs.Control, "stopped", "", "quota", "")
			break
		}
		_ = h.br.store.SetState(owner, bs.ID, proto.BrowserStopped, "")
	case proto.EvTabOpened, proto.EvTabClosed:
	case proto.EvLoading:
		h.browserPublish(bs.ID, map[string]any{"t": "event", "event": ev})
		return
	case proto.EvTabs:
		if tabs, ok := detail["tabs"].([]any); ok && len(tabs) <= 100 {
			h.liveSetTabs(bs.ID, tabs)
		}
		return
	default:
		return
	}
	h.browserPublish(bs.ID, map[string]any{"t": "event", "event": ev})
	h.browserSSE(bs.SessionID, map[string]any{"event": ev})
	switch m.Kind {
	case proto.EvNavigated, proto.EvBusy, proto.EvCrashed, proto.EvStopped:
		h.browserPublishState(owner, bs.ID)
	}
}

// browserQuotaText tells the owner why the browser stopped and what to do.
const browserQuotaText = "The browser's profile or downloads are over their size cap, so it stopped. " +
	"Clear the profile (or delete downloads) in the browser settings, then use it again."

// browserSessionByID finds a live browser session of any owner (a worker's event).
func (h *Hub) browserSessionByID(id string) (brw.Session, bool) {
	var owner string
	if err := h.store.db.QueryRow(`SELECT owner_sub FROM browser_sessions WHERE id=? AND ended_at=0`, id).Scan(&owner); err != nil {
		return brw.Session{}, false
	}
	bs, err := h.br.store.Session(owner, id)
	return bs, err == nil
}

// browserStatusChanged is called after a worker's browser_status: a live browser
// session of that machine that no instance reports as attached is stopped (it starts
// again on the next tool call); one reported running is running.
func (h *Hub) browserStatusChanged(machineID string, users []proto.BrowserUser) {
	if h.br == nil {
		return
	}
	rows, err := h.store.db.Query(`SELECT id, owner_sub FROM browser_sessions WHERE machine_id=? AND ended_at=0`, machineID)
	if err != nil {
		return
	}
	type live struct{ id, owner string }
	var ls []live
	for rows.Next() {
		var l live
		if rows.Scan(&l.id, &l.owner) == nil {
			ls = append(ls, l)
		}
	}
	rows.Close()
	for _, l := range ls {
		bs, err := h.br.store.Session(l.owner, l.id)
		if err != nil {
			continue
		}
		state, errText := proto.BrowserStopped, ""
		for _, u := range users {
			if u.BrowserSessionID == l.id {
				state, errText = u.State, u.Error
			}
		}
		if state == bs.State {
			continue
		}
		if bs.State == proto.BrowserStarting && state == proto.BrowserStopped {
			continue // the start's answer decides
		}
		_ = h.br.store.SetState(l.owner, l.id, state, errText)
		h.browserPublishState(l.owner, l.id)
	}
}
