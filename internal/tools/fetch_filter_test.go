package tools

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/kinginu/mado/internal/prompts"
	"github.com/kinginu/mado/internal/toolname"
)

// searxngFixture is a SearXNG JSON answer as an instance sends it, with the fields
// web_search drops (engines, scores, thumbnails, an infobox, suggestions).
const searxngFixture = `{
 "query": "golang net/http timeout",
 "number_of_results": 0,
 "results": [
  {"url": "https://pkg.go.dev/net/http", "title": "http package - net/http - Go Packages",
   "content": "Package http provides HTTP client and server implementations.\n  Get, Head, Post, and PostForm make HTTP requests.",
   "engine": "duckduckgo", "parsed_url": ["https", "pkg.go.dev", "/net/http", "", "", ""], "template": "default.html",
   "engines": ["duckduckgo", "google", "brave"], "positions": [1, 1, 2], "score": 6.5, "category": "general",
   "thumbnail": "https://pkg.go.dev/static/shared/icon/favicon.ico", "publishedDate": null},
  {"url": "https://blog.cloudflare.com/the-complete-guide-to-golang-net-http-timeouts/",
   "title": "The complete guide to Go net/http timeouts", "content": "` + "When writing an HTTP server or client in Go, timeouts are amongst the easiest and most subtle things to get wrong. " +
	"There are many to choose from, and a mistake can have no consequences for a long time, until the network glitches and the process hangs. " +
	"HTTP is a complex multi-stage protocol, so there's no one-size fits all solution to timeouts. Think about a streaming endpoint versus a JSON API versus a Comet endpoint. " +
	"Indeed, the defaults are often not what you want. This post walks through the server timeouts first and the client timeouts after them." + `",
   "engine": "google", "engines": ["google", "bing"], "positions": [2, 1], "score": 3.0, "category": "general",
   "img_src": "https://blog.cloudflare.com/cover.png", "publishedDate": "2016-06-29T00:00:00"},
  {"url": "", "title": "an answer box without a URL", "content": "dropped", "engine": "wikipedia"},
  {"url": "http:///go/v1/abc123", "title": "a link without a host", "content": "dropped", "engine": "brave"},
  {"url": "https://stackoverflow.com/questions/16895294/how-to-set-timeout-for-http-get-requests-in-golang",
   "title": "How to set timeout for http.Get() requests in Golang?", "content": "",
   "engine": "brave", "engines": ["brave"], "positions": [3], "score": 0.33, "category": "general"}
 ],
 "answers": [],
 "corrections": [],
 "infoboxes": [{"infobox": "Go (programming language)", "id": "https://en.wikipedia.org/wiki/Go_(programming_language)",
   "content": "Go is a statically typed, compiled high-level programming language designed at Google.",
   "img_src": "https://upload.wikimedia.org/go.svg", "urls": [{"title": "Official website", "url": "https://go.dev"}],
   "attributes": [{"label": "Designed by", "value": "Robert Griesemer, Rob Pike, Ken Thompson"}], "engine": "wikipedia", "engines": ["wikipedia"]}],
 "suggestions": ["golang http client timeout", "golang context timeout"],
 "unresponsive_engines": [["qwant", "access denied"]]
}`

func TestSearXNGFixture(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("q") {
		case "golang net/http timeout":
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, searxngFixture)
		case "nothing":
			io.WriteString(w, `{"query":"nothing","number_of_results":0,"results":[],"answers":[],"suggestions":[],"infoboxes":[]}`)
		case "html":
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, "<!DOCTYPE html><html><body>SearXNG</body></html>")
		}
	}))
	defer srv.Close()
	c := Config{Search: SearchConfig{Kind: "searxng", BaseURL: srv.URL, AllowPrivate: true}}
	if err := c.Validate(nil); err != nil {
		t.Fatal(err)
	}
	r := New(c, nil)
	run := func(q string) (string, error) {
		in, _ := json.Marshal(map[string]string{"query": q})
		res, err := r.Run(context.Background(), toolname.WebSearch, in)
		return res.Text, err
	}
	got, err := run("golang net/http timeout")
	if err != nil {
		t.Fatal(err)
	}
	want := "1. http package - net/http - Go Packages\n" +
		"   https://pkg.go.dev/net/http\n" +
		"   Package http provides HTTP client and server implementations. Get, Head, Post, and PostForm make HTTP requests.\n" +
		"\n" +
		"2. The complete guide to Go net/http timeouts\n" +
		"   https://blog.cloudflare.com/the-complete-guide-to-golang-net-http-timeouts/\n" +
		"   When writing an HTTP server or client in Go, timeouts are amongst the easiest and most subtle things to get wrong. " +
		"There are many to choose from, and a mistake can have no consequences for a long time, until the network glitches and the process hangs. " +
		"HTTP is a complex multi-stage protocol, so there's no one-size fits all solution to timeouts. Think about a streaming endpoint versus a JSON API versus a Comet endpoint. " +
		"Indeed, the defaults are often not what you want. This post walks through the …\n" +
		"\n" +
		"3. How to set timeout for http.Get() requests in Golang?\n" +
		"   https://stackoverflow.com/questions/16895294/how-to-set-timeout-for-http-get-requests-in-golang"
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	for _, leak := range []string{"duckduckgo", "score", "favicon", "wikipedia", "Griesemer", "golang context timeout", "qwant", "dropped"} {
		if strings.Contains(got, leak) {
			t.Errorf("%q leaked", leak)
		}
	}
	if got, err := run("nothing"); err != nil || got != "No results for nothing." {
		t.Errorf("zero results: %q %v", got, err)
	}
	if _, err := run("html"); err == nil || err.Error() != "search failed: the answer is not JSON" {
		t.Errorf("html answer: %v", err)
	}
	srv.Close()
	if _, err := run("golang net/http timeout"); err == nil || !strings.HasPrefix(err.Error(), "search failed: ") {
		t.Errorf("unreachable: %v", err)
	}
}

func TestFetchRefusesSearchPages(t *testing.T) {
	refused := []string{
		"https://www.google.com/search?q=sea+otters",
		"https://google.co.jp/search?q=%E3%83%A9%E3%83%83%E3%82%B3&hl=ja",
		"https://www.google.de/search/?q=otter",
		"https://www.bing.com/search?q=otters&form=QBLH",
		"https://cn.bing.com/search?q=otters",
		"https://duckduckgo.com/?q=otters",
		"https://html.duckduckgo.com/html/?q=otters",
		"https://lite.duckduckgo.com/lite/?q=otters",
		"https://search.yahoo.com/search?p=otters",
		"https://uk.search.yahoo.com/search?p=otters",
		"https://search.yahoo.co.jp/search?p=%E3%83%A9%E3%83%83%E3%82%B3",
		"https://search.brave.com/search?q=otters&source=web",
		"https://yandex.ru/search/?text=otters",
		"https://yandex.com/search?text=otters",
		"https://www.baidu.com/s?wd=otters",
		"https://m.baidu.com/s?word=otters",
		"https://www.startpage.com/sp/search?query=otters",
		"https://www.startpage.com/do/search?q=otters",
		"https://www.ecosia.org/search?method=index&q=otters",
		"HTTPS://WWW.GOOGLE.COM./search?q=otters",
	}
	allowed := []string{
		"https://www.google.com/",
		"https://www.google.com/intl/en/about/",
		"https://www.google.com/search",
		"https://policies.google.com/privacy?q=1",
		"https://google.evilsite.com/search?q=otters",
		"https://www.bing.com/maps?q=tokyo",
		"https://duckduckgo.com/",
		"https://duckduckgo.com/about",
		"https://www.yahoo.co.jp/",
		"https://news.yahoo.co.jp/articles/abc?p=1",
		"https://brave.com/search/",
		"https://yandex.ru/maps/?text=cafe",
		"https://www.baidu.com/",
		"https://www.startpage.com/en/privacy-policy",
		"https://www.ecosia.org/trees",
		"https://example.com/search?q=otters",
		"https://github.com/search?q=mado",
	}
	on := &Fetcher{RefuseSearchPages: true}
	for _, raw := range refused {
		_, err := on.Fetch(context.Background(), raw)
		if err == nil || err.Error() != prompts.FetchSearchPage {
			t.Errorf("not refused: %s (%v)", raw, err)
		}
		u, _ := url.Parse(raw)
		if !isSearchPage(u) {
			t.Errorf("isSearchPage false: %s", raw)
		}
	}
	for _, raw := range allowed {
		u, _ := url.Parse(raw)
		if isSearchPage(u) {
			t.Errorf("refused: %s", raw)
		}
	}
	// Without web_search, a result page is fetched as before (a cancelled context keeps it offline).
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := (&Fetcher{}).Fetch(ctx, refused[0]); err != context.Canceled {
		t.Errorf("without web_search: %v", err)
	}
	// The registry sets the refusal only with a search backend.
	if New(Config{}, nil).Fetcher.RefuseSearchPages {
		t.Error("refusal without web_search")
	}
	if !New(Config{Search: SearchConfig{Kind: "searxng", BaseURL: "http://127.0.0.1:8888"}}, nil).Fetcher.RefuseSearchPages {
		t.Error("no refusal with web_search")
	}
}

// githubRepoSearch is an api.github.com/search/repositories answer, trimmed to two
// items but with every field GitHub sends.
const githubRepoSearch = `{
  "total_count": 1342,
  "incomplete_results": false,
  "items": [
    {
      "id": 23096959, "node_id": "MDEwOlJlcG9zaXRvcnkyMzA5Njk1OQ==", "name": "go", "full_name": "golang/go", "private": false,
      "owner": {"login": "golang", "id": 4314092, "node_id": "MDEyOk9yZ2FuaXphdGlvbjQzMTQwOTI=",
        "avatar_url": "https://avatars.githubusercontent.com/u/4314092?v=4", "gravatar_id": "",
        "url": "https://api.github.com/users/golang", "html_url": "https://github.com/golang",
        "followers_url": "https://api.github.com/users/golang/followers",
        "repos_url": "https://api.github.com/users/golang/repos", "type": "Organization", "site_admin": false},
      "html_url": "https://github.com/golang/go", "description": "The Go programming language", "fork": false,
      "url": "https://api.github.com/repos/golang/go", "forks_url": "https://api.github.com/repos/golang/go/forks",
      "keys_url": "https://api.github.com/repos/golang/go/keys{/key_id}",
      "issues_url": "https://api.github.com/repos/golang/go/issues{/number}",
      "pulls_url": "https://api.github.com/repos/golang/go/pulls{/number}",
      "created_at": "2014-08-19T04:33:40Z", "updated_at": "2026-12-09T23:58:01Z", "pushed_at": "2026-12-09T23:41:12Z",
      "git_url": "git://github.com/golang/go.git", "ssh_url": "git@github.com:golang/go.git",
      "clone_url": "https://github.com/golang/go.git", "homepage": "https://go.dev", "size": 345678,
      "stargazers_count": 128000, "watchers_count": 128000, "language": "Go", "forks_count": 18000,
      "open_issues_count": 9500, "license": {"key": "bsd-3-clause", "name": "BSD 3-Clause \"New\" or \"Revised\" License"},
      "topics": ["go", "golang", "language"], "visibility": "public", "default_branch": "master", "score": 1.0
    },
    {
      "id": 1, "name": "nodesc", "full_name": "someone/nodesc",
      "owner": {"login": "someone", "avatar_url": "https://avatars.githubusercontent.com/u/1?v=4"},
      "html_url": "https://github.com/someone/nodesc", "description": null,
      "updated_at": "2020-01-01T00:00:00Z", "stargazers_count": 0, "score": 1.0
    }
  ]
}`

func TestTrimGitHubSearch(t *testing.T) {
	gh := func(path string) *url.URL { return &url.URL{Scheme: "https", Host: "api.github.com", Path: path} }
	got, ok := trimGitHubSearch(gh("/search/repositories"), githubRepoSearch)
	want := `{"total_count":1342,"items":[` +
		`{"full_name":"golang/go","description":"The Go programming language","stargazers_count":128000,"html_url":"https://github.com/golang/go","updated_at":"2026-12-09T23:58:01Z"},` +
		`{"full_name":"someone/nodesc","stargazers_count":0,"html_url":"https://github.com/someone/nodesc","updated_at":"2020-01-01T00:00:00Z"}]}`
	if !ok || got != want {
		t.Fatalf("repositories:\n%s\nwant\n%s", got, want)
	}
	if strings.Contains(got, "avatar_url") || len(got)*4 > len(githubRepoSearch) {
		t.Errorf("not trimmed: %d of %d bytes", len(got), len(githubRepoSearch))
	}

	issues := `{"total_count":2,"incomplete_results":false,"items":[{"url":"https://api.github.com/repos/a/b/issues/7",
		"html_url":"https://github.com/a/b/issues/7","number":7,"title":"Timeouts leak","state":"open",
		"user":{"login":"x","avatar_url":"https://avatars.githubusercontent.com/u/2"},"labels":[{"name":"bug"}],
		"body":"long text","updated_at":"2026-11-01T00:00:00Z","score":1}]}`
	if got, ok := trimGitHubSearch(gh("/search/issues"), issues); !ok ||
		got != `{"total_count":2,"items":[{"title":"Timeouts leak","html_url":"https://github.com/a/b/issues/7","updated_at":"2026-11-01T00:00:00Z"}]}` {
		t.Errorf("issues: %s", got)
	}
	code := `{"total_count":1,"incomplete_results":false,"items":[{"name":"client.go","path":"src/net/http/client.go","sha":"abc",
		"url":"https://api.github.com/repositories/1/contents/src/net/http/client.go","git_url":"https://api.github.com/x",
		"html_url":"https://github.com/golang/go/blob/abc/src/net/http/client.go",
		"repository":{"full_name":"golang/go","owner":{"avatar_url":"https://avatars.githubusercontent.com/u/4314092"}},"score":1}]}`
	if got, ok := trimGitHubSearch(gh("/search/code"), code); !ok ||
		got != `{"total_count":1,"items":[{"path":"src/net/http/client.go","html_url":"https://github.com/golang/go/blob/abc/src/net/http/client.go"}]}` {
		t.Errorf("code: %s", got)
	}
	users := `{"total_count":1,"incomplete_results":false,"items":[{"login":"octocat","id":1,"avatar_url":"https://avatars.githubusercontent.com/u/583231",
		"url":"https://api.github.com/users/octocat","html_url":"https://github.com/octocat","type":"User","score":1}]}`
	if got, ok := trimGitHubSearch(gh("/search/users"), users); !ok ||
		got != `{"total_count":1,"items":[{"login":"octocat","html_url":"https://github.com/octocat"}]}` {
		t.Errorf("users: %s", got)
	}

	// Anything else stays as it is.
	for _, c := range []struct {
		u    *url.URL
		body string
	}{
		{gh("/repos/golang/go"), githubRepoSearch},
		{gh("/search/commits"), githubRepoSearch},
		{&url.URL{Scheme: "https", Host: "example.com", Path: "/search/repositories"}, githubRepoSearch},
		{gh("/search/repositories"), `{"message":"API rate limit exceeded","documentation_url":"https://docs.github.com"}`},
		{gh("/search/repositories"), `{"total_count":1,"items":[{"full_name":"no/url"}]}`},
		{gh("/search/repositories"), `{"total_count":1,"items":[1]}`},
		{gh("/search/repositories"), `not json`},
	} {
		if got, ok := trimGitHubSearch(c.u, c.body); ok {
			t.Errorf("%s %.40s trimmed to %s", c.u, c.body, got)
		}
	}
}
