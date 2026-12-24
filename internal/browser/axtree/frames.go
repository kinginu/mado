package axtree

import (
	"context"
	"errors"
)

// frameOffset is the top-left of an element's frame viewport in the top-level
// viewport. getBoundingClientRect is frame-local; the owner iframe's content box,
// asked in the session that holds the owner, is in that session's root coordinates.
func (p *Page) frameOffset(ctx context.Context, e *refEntry) (Rect, error) {
	frames, main, err := p.frames(ctx)
	if err != nil {
		return Rect{}, err
	}
	return p.offsetOf(ctx, frames, main, e.Frame, 0)
}

func (p *Page) offsetOf(ctx context.Context, frames map[string]*frameInfo, main, fid string, depth int) (Rect, error) {
	if fid == main || depth > 8 {
		return Rect{}, nil
	}
	f := frames[fid]
	if f == nil {
		return Rect{}, errors.New("axtree: frame gone")
	}
	var cands []string
	if pf := frames[f.Parent]; pf != nil {
		cands = append(cands, pf.Session)
	}
	cands = append(cands, p.session)
	p.ev.Lock()
	for _, s := range p.children {
		cands = append(cands, s)
	}
	p.ev.Unlock()
	for _, sid := range cands {
		if sid == f.Session && f.OOPIF {
			continue
		}
		var owner struct {
			BackendNodeID int64 `json:"backendNodeId"`
		}
		if p.call(ctx, sid, "DOM.getFrameOwner", map[string]any{"frameId": fid}, &owner) != nil || owner.BackendNodeID == 0 {
			continue
		}
		var bm struct {
			Model struct {
				Content []float64 `json:"content"`
			} `json:"model"`
		}
		if err := p.call(ctx, sid, "DOM.getBoxModel", map[string]any{"backendNodeId": owner.BackendNodeID}, &bm); err != nil || len(bm.Model.Content) < 2 {
			return Rect{}, errors.New("axtree: no frame box")
		}
		off := Rect{X: bm.Model.Content[0], Y: bm.Model.Content[1]}
		if sid == p.session {
			return off, nil
		}
		// The owner is inside an out-of-process frame: add that frame's offset.
		for _, g := range frames {
			if g.Session == sid && g.OOPIF && g.Parent == "?" {
				up, err := p.offsetOf(ctx, frames, main, g.ID, depth+1)
				if err != nil {
					return Rect{}, err
				}
				off.X += up.X
				off.Y += up.Y
				break
			}
		}
		return off, nil
	}
	return Rect{}, errors.New("axtree: no frame owner")
}
