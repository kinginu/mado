package hub

import (
	"net/url"
	"sort"
	"strings"

	"github.com/kinginu/mado/internal/kb"
	"github.com/kinginu/mado/internal/proto"
)

// Model providers for access rules (DESIGN §33.19). A provider id names who serves the
// session's model, stable across sessions and restarts:
//
//	anthropic                    Claude Code on the Anthropic subscription
//	anthropic-api                any upstream whose base URL is api.anthropic.com
//	chat:<model name>            a [[chat.models]] entry of the lightweight chat
//	router:<profile>/<upstream>  an upstream of a router profile

const (
	ProviderAnthropic    = "anthropic"
	ProviderAnthropicAPI = "anthropic-api"
)

// providerForURL is anthropic-api for Anthropic's own API, else the fallback id.
func providerForURL(base, fallback string) string {
	if u, err := url.Parse(base); err == nil && strings.EqualFold(u.Hostname(), "api.anthropic.com") {
		return ProviderAnthropicAPI
	}
	return fallback
}

// sessionModel names the provider and the model serving a session now; the provider is
// "" when it cannot be told (a deleted profile, chat model or upstream).
func (h *Hub) sessionModel(s *Session) (provider, model string) {
	if s.IsChat() {
		ms, _ := h.store.ChatModels()
		for _, m := range ms {
			if m.Name == s.Model {
				return providerForURL(m.BaseURL, "chat:"+m.Name), m.Model
			}
		}
		return "", s.Model // the chat model is gone: an unknown provider
	}
	p, err := h.store.Profile(s.ProfileName)
	if err != nil {
		return "", s.MainModel
	}
	if p.Kind != proto.KindRouter {
		model = s.MainModel
		if model == "" {
			model = p.Main
		}
		if model == "" {
			model = "claude"
		}
		return ProviderAnthropic, model
	}
	up := s.MainModel
	if up == "" {
		up = p.Main
	}
	u, ok := p.Upstreams[up]
	if !ok {
		return "", up // the upstream is gone: an unknown provider
	}
	return providerForURL(u.BaseURL, "router:"+p.Name+"/"+up), u.Model
}

// ProviderInfo is one provider the hub knows, for the settings view.
type ProviderInfo struct {
	ID     string   `json:"id"`
	Kind   string   `json:"kind"` // subscription, api, chat, router
	Models []string `json:"models"`
	Hosts  []string `json:"hosts"`
}

// knownProviders lists the providers of the hub's profiles and chat models.
func (h *Hub) knownProviders() []ProviderInfo {
	by := map[string]*ProviderInfo{}
	add := func(id, kind, model, base string) {
		p := by[id]
		if p == nil {
			p = &ProviderInfo{ID: id, Kind: kind, Models: []string{}, Hosts: []string{}}
			by[id] = p
		}
		if model != "" && !contains(p.Models, model) {
			p.Models = append(p.Models, model)
		}
		if u, err := url.Parse(base); err == nil && u.Host != "" && !contains(p.Hosts, u.Host) {
			p.Hosts = append(p.Hosts, u.Host)
		}
	}
	add(ProviderAnthropic, "subscription", "", "")
	if ps, err := h.store.Profiles(); err == nil {
		for _, p := range ps {
			if p.Kind != proto.KindRouter {
				continue
			}
			for name, u := range p.Upstreams {
				id := providerForURL(u.BaseURL, "router:"+p.Name+"/"+name)
				kind := "router"
				if id == ProviderAnthropicAPI {
					kind = "api"
				}
				add(id, kind, u.Model, u.BaseURL)
			}
		}
	}
	if ms, err := h.store.ChatModels(); err == nil {
		for _, m := range ms {
			id := providerForURL(m.BaseURL, "chat:"+m.Name)
			kind := "chat"
			if id == ProviderAnthropicAPI {
				kind = "api"
			}
			add(id, kind, m.Model, m.BaseURL)
		}
	}
	out := make([]ProviderInfo, 0, len(by))
	for _, p := range by {
		sort.Strings(p.Models)
		sort.Strings(p.Hosts)
		out = append(out, *p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

// kbReader is the access reader of a tool call: the owner, the session, its model and
// provider, and its scope.
func (h *Hub) kbReader(c toolCtx) kb.Reader {
	prov, model := h.sessionModel(c.S)
	return kb.Reader{UserID: c.S.OwnerSub, SessionID: c.S.ID, Provider: prov, Model: model,
		Scope: kb.ReaderScope{Mode: c.Scope.Mode, Maps: c.Scope.Maps, RecordTypes: c.Scope.RecordTypes, Paths: c.Scope.Paths}}
}
