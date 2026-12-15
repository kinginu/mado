package tools

import (
	"bytes"
	"encoding/json"
	"net/url"
	"slices"
	"strings"
)

// searchEngine matches one engine's result pages: the host (www. stripped), the
// result paths and the query parameters that hold the search words.
type searchEngine struct {
	host   func(string) bool
	paths  []string
	params []string
}

func hostIs(names ...string) func(string) bool {
	return func(h string) bool { return slices.Contains(names, h) }
}

// brandHost matches brand.<tld> and brand.<sld>.<tld> (google.de, google.co.jp).
func brandHost(brand string) func(string) bool {
	return func(h string) bool {
		rest, ok := strings.CutPrefix(h, brand+".")
		if !ok {
			return false
		}
		labels := strings.Split(rest, ".")
		if len(labels) > 2 {
			return false
		}
		for _, l := range labels {
			if l == "" || len(l) > 3 {
				return false
			}
		}
		return true
	}
}

var searchEngines = []searchEngine{
	{brandHost("google"), []string{"/search"}, []string{"q"}},
	{hostIs("bing.com", "cn.bing.com"), []string{"/search"}, []string{"q"}},
	{hostIs("duckduckgo.com", "html.duckduckgo.com", "lite.duckduckgo.com"), []string{"/", "/html", "/lite"}, []string{"q"}},
	{func(h string) bool {
		return h == "search.yahoo.co.jp" || h == "search.yahoo.com" || strings.HasSuffix(h, ".search.yahoo.com")
	},
		[]string{"/search"}, []string{"p"}},
	{hostIs("search.brave.com"), []string{"/search"}, []string{"q"}},
	{func(h string) bool { return brandHost("yandex")(h) || h == "ya.ru" }, []string{"/search"}, []string{"text"}},
	{hostIs("baidu.com", "m.baidu.com"), []string{"/s"}, []string{"wd", "word"}},
	{hostIs("startpage.com"), []string{"/do/search", "/sp/search", "/do/dsearch"}, []string{"query", "q"}},
	{hostIs("ecosia.org"), []string{"/search"}, []string{"q"}},
}

// isSearchPage reports whether u is a search engine's result page for some words.
// Other pages of the same hosts (bing.com/maps, google.com/intl/...) are not.
func isSearchPage(u *url.URL) bool {
	host := strings.TrimPrefix(strings.TrimSuffix(strings.ToLower(u.Hostname()), "."), "www.")
	path := u.Path
	if len(path) > 1 {
		path = strings.TrimSuffix(path, "/")
	}
	if path == "" {
		path = "/"
	}
	q := u.Query()
	for _, e := range searchEngines {
		if !e.host(host) || !slices.Contains(e.paths, path) {
			continue
		}
		for _, p := range e.params {
			if strings.TrimSpace(q.Get(p)) != "" {
				return true
			}
		}
	}
	return false
}

// githubSearchKinds are the api.github.com/search endpoints whose answers are trimmed.
var githubSearchKinds = map[string]bool{"repositories": true, "issues": true, "code": true, "users": true}

// ghItem is the part of a GitHub search hit the model gets; the rest (owner objects,
// avatars, *_url templates) is about a tenth of the useful text.
type ghItem struct {
	FullName    string  `json:"full_name,omitempty"`
	Title       string  `json:"title,omitempty"`
	Path        string  `json:"path,omitempty"`
	Name        string  `json:"name,omitempty"`
	Login       string  `json:"login,omitempty"`
	Description *string `json:"description,omitempty"`
	Stars       *int    `json:"stargazers_count,omitempty"`
	HTMLURL     string  `json:"html_url,omitempty"`
	UpdatedAt   string  `json:"updated_at,omitempty"`
}

// trimGitHubSearch reduces an api.github.com/search answer to total_count and the
// identifying fields of each item. ok is false when u is not such an endpoint or the
// body is not the expected shape; the caller then keeps the body as is.
func trimGitHubSearch(u *url.URL, body string) (string, bool) {
	kind, found := strings.CutPrefix(strings.TrimSuffix(u.Path, "/"), "/search/")
	if !strings.EqualFold(u.Hostname(), "api.github.com") || !found || !githubSearchKinds[kind] {
		return "", false
	}
	var in struct {
		TotalCount *int              `json:"total_count"`
		Items      []json.RawMessage `json:"items"`
	}
	if json.Unmarshal([]byte(body), &in) != nil || in.TotalCount == nil || in.Items == nil {
		return "", false
	}
	out := struct {
		TotalCount int      `json:"total_count"`
		Items      []ghItem `json:"items"`
	}{TotalCount: *in.TotalCount, Items: []ghItem{}}
	for _, raw := range in.Items {
		var it ghItem
		if json.Unmarshal(raw, &it) != nil || it.HTMLURL == "" {
			return "", false
		}
		switch kind {
		case "repositories":
			if it.FullName != "" {
				it.Name = ""
			}
		case "code":
			it.Name = "" // path ends with it
			it.Description, it.Stars = nil, nil
		case "issues", "users":
			it.Description, it.Stars = nil, nil
		}
		out.Items = append(out.Items, it)
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if enc.Encode(out) != nil {
		return "", false
	}
	return strings.TrimSpace(b.String()), true
}
