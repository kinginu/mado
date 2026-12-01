package kb

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"time"
)

// The mock-up content (DESIGN §33.13), converted by tools/kb-fixtures.py.
//
//go:embed testdata/maps.json testdata/pages.json testdata/provenance.json testdata/pages
var fixtureFS embed.FS

// FixtureSet is the converted mock-up data.
type FixtureSet struct {
	Items []Item `json:"items"`
	Maps  []struct {
		Map
		Placements []struct {
			PlacementSpec
			Session int `json:"session,omitempty"` // the mock-up's growth session, 0 = base
		} `json:"placements"`
		Links []Link `json:"links"`
	} `json:"maps"`
	Understanding []Understanding `json:"understanding"`
	Pages         []struct {
		ID   string `json:"id"`
		Path string `json:"path"`
		File string `json:"file"`
		HTML string `json:"-"`
	} `json:"-"`
	Sessions []SessionInfo `json:"-"`
	Events   []Event       `json:"-"`
}

// Fixtures reads the embedded fixture set.
func Fixtures() (*FixtureSet, error) {
	var fx FixtureSet
	b, err := fixtureFS.ReadFile("testdata/maps.json")
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &fx); err != nil {
		return nil, err
	}
	if b, err = fixtureFS.ReadFile("testdata/pages.json"); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &fx.Pages); err != nil {
		return nil, err
	}
	for i := range fx.Pages {
		h, err := fixtureFS.ReadFile("testdata/" + fx.Pages[i].File)
		if err != nil {
			return nil, err
		}
		fx.Pages[i].HTML = string(h)
	}
	var prov struct {
		Sessions []SessionInfo `json:"sessions"`
		Events   []Event       `json:"events"`
	}
	if b, err = fixtureFS.ReadFile("testdata/provenance.json"); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &prov); err != nil {
		return nil, err
	}
	fx.Sessions, fx.Events = prov.Sessions, prov.Events
	return &fx, nil
}

// fixtureClock is when the fixture's understanding marks were set.
var fixtureClock = time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)

// LoadFixtures loads the mock-up content into user's knowledge base: items, the maps
// ca and os (placements without positions, links, stored hues), understanding marks,
// the four sample pages and the provenance sample. checker nil uses the store's checker,
// so the stored section hashes match what a later save computes.
func LoadFixtures(ctx context.Context, st *Store, user string, checker PageChecker) error {
	fx, err := Fixtures()
	if err != nil {
		return err
	}
	if checker == nil {
		checker = st.checker()
	}
	s := *st
	s.Checker = checker
	for _, it := range fx.Items {
		if _, err := s.CreateItem(ctx, user, it); err != nil {
			return fmt.Errorf("item %s: %w", it.ID, err)
		}
	}
	for _, m := range fx.Maps {
		if _, err := s.CreateMap(ctx, user, m.Map); err != nil {
			return fmt.Errorf("map %s: %w", m.ID, err)
		}
		if err := s.SetHues(ctx, user, m.ID, m.Hues); err != nil {
			return err
		}
		for _, p := range m.Placements {
			if _, err := s.InsertPlacement(ctx, user, m.ID, p.PlacementSpec, -1); err != nil {
				return fmt.Errorf("map %s placement %s: %w", m.ID, p.ItemID, err)
			}
		}
		for _, l := range m.Links {
			l.MapID = m.ID
			if err := s.AddLink(ctx, user, l); err != nil {
				return fmt.Errorf("map %s link %s→%s: %w", m.ID, l.From, l.To, err)
			}
		}
	}
	for i := range fx.Understanding {
		fx.Understanding[i].At = fixtureClock.UnixMilli()
	}
	if _, err := s.SetMarks(ctx, user, Marks{Understanding: fx.Understanding}); err != nil {
		return err
	}
	for _, si := range fx.Sessions {
		if err := s.PutSession(ctx, user, si); err != nil {
			return err
		}
	}
	created := map[string]Event{}
	for _, e := range fx.Events {
		if e.Kind == EventCreated && e.PageID != "" {
			created[e.PageID] = e
		}
	}
	for _, p := range fx.Pages {
		e := created[p.ID]
		ps := s
		at := time.UnixMilli(e.At)
		ps.Now = func() time.Time { return at }
		a := Author{Kind: e.ActorKind, Model: e.Model, SessionID: e.SessionID, Summary: e.Summary}
		if a.Kind == "" {
			a.Kind = ActorPerson
		}
		if _, err := ps.CreatePage(ctx, user, NewPage{ID: p.ID, Path: p.Path, HTML: p.HTML}, a); err != nil {
			return fmt.Errorf("page %s: %w", p.ID, err)
		}
	}
	for _, e := range fx.Events {
		if e.Kind == EventCreated && e.PageID != "" {
			continue
		}
		if _, err := s.AppendEvent(ctx, user, e); err != nil {
			return fmt.Errorf("event %s %s: %w", e.Kind, e.PageID, err)
		}
	}
	return nil
}
