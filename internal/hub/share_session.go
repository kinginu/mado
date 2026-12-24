package hub

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html/template"
	"net"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"

	"github.com/kinginu/mado/internal/approve"
	"github.com/kinginu/mado/internal/chat"
	"github.com/kinginu/mado/internal/kb"
	"github.com/kinginu/mado/internal/render"
	"github.com/kinginu/mado/internal/toolname"
)

// The transcript of a shared session (rendered here, not by the SPA): the human and
// assistant prose of the main thread, tool calls only when asked for, attachments.

const (
	shareImageMax  = 5 << 20  // one inlined image
	shareImagesMax = 25 << 20 // all inlined images of one export
	shareEventPage = 1000
)

type shareSessionOpts struct {
	Tools bool `json:"tools"`
}

// shareWarning is something the owner should know before publishing.
type shareWarning struct {
	Code   string `json:"code"`
	Detail string `json:"detail,omitempty"`
}

// staticHTML keeps rendered transcript HTML static for a share: a link stays only when it
// is an absolute http(s) URL outside the hub, and an image only when it is inlined.
func staticHTML(s, hubBase string) string {
	z := html.NewTokenizer(strings.NewReader(s))
	var b strings.Builder
	var kept []bool // per open <a>: whether its tags are written
	for {
		tt := z.Next()
		if tt == html.ErrorToken {
			return b.String()
		}
		raw := append([]byte(nil), z.Raw()...) // Token unescapes text in place
		tok := z.Token()
		switch {
		case tok.DataAtom == atom.A && (tt == html.StartTagToken || tt == html.SelfClosingTagToken):
			href := attrOf(tok, "href")
			ok := externalURL(href, hubBase)
			if tt == html.StartTagToken {
				kept = append(kept, ok)
			}
			if ok {
				tok.Attr = []html.Attribute{{Key: "href", Val: href}, {Key: "rel", Val: "noopener noreferrer"}}
				b.WriteString(tok.String())
			}
			continue
		case tok.DataAtom == atom.A && tt == html.EndTagToken:
			if n := len(kept); n > 0 {
				ok := kept[n-1]
				kept = kept[:n-1]
				if !ok {
					continue
				}
			}
		case tok.DataAtom == atom.Img:
			if !strings.HasPrefix(attrOf(tok, "src"), "data:image/") {
				b.WriteString(`<span class="att-file">(image omitted)</span>`)
				continue
			}
		}
		b.Write(raw)
	}
}

func attrOf(t html.Token, key string) string {
	for _, a := range t.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

// externalURL reports an absolute http(s) URL that does not point into the hub.
func externalURL(href, hubBase string) bool {
	href = strings.TrimSpace(href)
	u, err := url.Parse(href)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return false
	}
	hubBase = strings.ToLower(strings.TrimRight(hubBase, "/"))
	h := strings.ToLower(href)
	return hubBase == "" || (h != hubBase && !strings.HasPrefix(h, hubBase+"/") && !strings.HasPrefix(h, hubBase+"?") && !strings.HasPrefix(h, hubBase+"#"))
}

// md is a transcript text as static, secret-masked HTML.
func (x *sessionExport) md(text string) string {
	return `<div class="md">` + staticHTML(string(render.Markdown(redactSecrets(text))), x.h.cfg.BaseURL) + "</div>\n"
}

var wrapperTagRe = regexp.MustCompile(`^<([a-z][a-z0-9_-]*)>`)

// wrapperOnly reports user text that is only Claude Code's tags (slash command
// wrappers, command output, reminders), as the transcript importer treats it.
func wrapperOnly(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" {
		return true
	}
	for s != "" {
		m := wrapperTagRe.FindStringSubmatch(s)
		if m == nil {
			return false
		}
		end := strings.Index(s, "</"+m[1]+">")
		if end < 0 {
			return false
		}
		s = strings.TrimSpace(s[end+len(m[1])+3:])
	}
	return true
}

type shareTurn struct {
	role string
	ts   time.Time
	body bytes.Buffer
}

// sessionExport builds one transcript.
type sessionExport struct {
	h          *Hub
	owner      string
	opts       shareSessionOpts
	loc        *time.Location
	out        bytes.Buffer
	cur        *shareTurn
	day        string
	imageBytes int
	warnings   []shareWarning
	omitted    int
	// The browser's calls: their page content and screenshots stay out of an export.
	browserCalls map[string]bool
	browserLeft  int
}

// renderSession is a session's transcript as a share body. The caller checked ownership.
func (h *Hub) renderSession(s *Session, opts shareSessionOpts) (title string, body []byte, warnings []shareWarning, err error) {
	x := &sessionExport{h: h, owner: s.OwnerSub, opts: opts, loc: h.userLoc(s.OwnerSub)}
	var after int64
	for {
		evs, err := h.store.shareEvents(s.ID, after, shareEventPage)
		if err != nil {
			return "", nil, nil, err
		}
		for _, e := range evs {
			x.event(e)
			after = e.Seq
		}
		if len(evs) < shareEventPage {
			break
		}
	}
	x.flush()
	if x.omitted > 0 {
		x.warnings = append(x.warnings, shareWarning{Code: "images_omitted", Detail: fmt.Sprint(x.omitted)})
	}
	if x.browserLeft > 0 {
		x.warnings = append(x.warnings, shareWarning{Code: "browser_omitted", Detail: fmt.Sprint(x.browserLeft)})
	}
	title = strings.TrimSpace(s.Title)
	if title == "" {
		title = "Session " + s.ID
	}
	if x.out.Len() == 0 {
		x.out.WriteString(`<p class="empty">No messages.</p>`)
	}
	return title, x.out.Bytes(), x.warnings, nil
}

func (x *sessionExport) event(e shareEvent) {
	var top struct {
		Type             string `json:"type"`
		IsMeta           bool   `json:"isMeta"`
		IsCompactSummary bool   `json:"isCompactSummary"`
		IsSidechain      bool   `json:"isSidechain"` // a subagent's line in an imported transcript
	}
	if json.Unmarshal(e.Raw, &top) != nil || top.IsMeta || top.IsCompactSummary || top.IsSidechain {
		return
	}
	if top.Type != "user" && top.Type != "assistant" {
		return
	}
	bs := render.Blocks(e.Raw)
	browserEvent := x.browserBlocks(bs)
	for _, b := range bs {
		if b.Subagent || b.Noise {
			continue
		}
		if x.browserCalls[b.ToolID] && (b.Kind == render.KindToolUse || b.Kind == render.KindToolResult) ||
			browserEvent && b.Kind == render.KindFile {
			continue
		}
		switch b.Kind {
		case render.KindUser:
			if wrapperOnly(b.Text) {
				continue
			}
			x.turn("user", e.TS).body.WriteString(x.md(b.Text))
		case render.KindAssistant:
			if strings.TrimSpace(b.Text) == "" {
				continue
			}
			x.turn("assistant", e.TS).body.WriteString(x.md(b.Text))
		case render.KindFile:
			// a tool's image rides in the tool-result carrier but is the assistant's output
			if b.Origin == chat.OriginGenerated {
				if x.opts.Tools {
					x.turn("assistant", e.TS).body.WriteString(x.attachment(b))
				}
				continue
			}
			x.turn(top.Type, e.TS).body.WriteString(x.attachment(b))
		case render.KindSystem:
			// an inline image block: its bytes are not kept as a file
			if b.Text == "(image)" && (b.Label == "user" || b.Label == "assistant") {
				x.turn(b.Label, e.TS).body.WriteString(`<p class="att-file">(image omitted)</p>` + "\n")
			}
		case render.KindToolUse, render.KindToolResult:
			if x.opts.Tools {
				x.turn("assistant", e.TS).body.WriteString(toolHTML(b))
			}
		}
	}
}

// browserBlocks notes the event's browser tool calls and says whether it carries the
// result of one (whose files are the browser's screenshots).
func (x *sessionExport) browserBlocks(bs []render.Block) bool {
	res := false
	for _, b := range bs {
		switch {
		case b.Kind == render.KindToolUse && b.ToolID != "" && browserCall(b):
			if x.browserCalls == nil {
				x.browserCalls = map[string]bool{}
			}
			x.browserCalls[b.ToolID] = true
			if x.opts.Tools {
				x.browserLeft++
			}
		case b.Kind == render.KindToolResult && x.browserCalls[b.ToolID]:
			res = true
		}
	}
	return res
}

// browserCall: a call of a browser tool, or a read of the rest of a page through a
// browser handle (its id says so even after the handle expired).
func browserCall(b render.Block) bool {
	name := strings.TrimPrefix(b.Label, approve.MCPToolName(""))
	if strings.HasPrefix(name, "browser_") {
		return true
	}
	return (name == toolname.Read || name == toolname.KBMore) &&
		(strings.Contains(b.Text, kb.BrowserHandlePrefix) || strings.Contains(b.Detail, kb.BrowserHandlePrefix))
}

// turn is the open turn of role, starting a new one (and a day line) when the role changes.
func (x *sessionExport) turn(role string, ts time.Time) *shareTurn {
	if x.cur != nil && x.cur.role == role {
		return x.cur
	}
	x.flush()
	x.cur = &shareTurn{role: role, ts: ts}
	return x.cur
}

func (x *sessionExport) flush() {
	t := x.cur
	if t == nil {
		return
	}
	x.cur = nil
	if !t.ts.IsZero() {
		lt := t.ts.In(x.loc)
		if d := lt.Format("2006-01-02"); d != x.day {
			x.day = d
			x.out.WriteString(`<div class="day">` + d + "</div>\n")
		}
	}
	who := "User"
	if t.role == "assistant" {
		who = "Assistant"
	}
	fmt.Fprintf(&x.out, `<section class="turn turn-%s"><header><span class="who">%s</span>`, t.role, who)
	if !t.ts.IsZero() {
		lt := t.ts.In(x.loc)
		fmt.Fprintf(&x.out, ` <time datetime="%s">%s</time>`, lt.Format(time.RFC3339), lt.Format("15:04"))
	}
	x.out.WriteString("</header>\n<div class=\"body\">\n")
	x.out.Write(t.body.Bytes())
	x.out.WriteString("</div></section>\n")
}

// attachment inlines an owned image within the caps; anything else is its name.
func (x *sessionExport) attachment(b render.Block) string {
	esc := template.HTMLEscapeString
	name := b.Label
	if name == "" {
		name = "file"
	}
	if !b.IsImage() {
		return `<p class="att-file">Attached file: ` + esc(name) + "</p>\n"
	}
	f, err := x.h.store.File(b.FileID)
	if err != nil || f.OwnerSub != x.owner || !strings.HasPrefix(f.Mime, "image/") {
		return `<p class="att-file">Image: ` + esc(name) + " (not available)</p>\n"
	}
	if f.Size > shareImageMax || x.imageBytes+int(f.Size) > shareImagesMax {
		x.omitted++
		return `<p class="att-file">Image: ` + esc(name) + " (left out: too large)</p>\n"
	}
	data, err := x.h.blobs.Read(f.SHA256)
	if err != nil {
		return `<p class="att-file">Image: ` + esc(name) + " (not available)</p>\n"
	}
	x.imageBytes += len(data)
	return `<figure class="att"><img alt="` + esc(name) + `" src="data:` + esc(f.Mime) + ";base64," +
		base64.StdEncoding.EncodeToString(data) + `"><figcaption>` + esc(name) + "</figcaption></figure>\n"
}

func toolHTML(b render.Block) string {
	esc := template.HTMLEscapeString
	detail := redactSecrets(b.Detail)
	if detail == "" {
		detail = redactSecrets(b.Text)
	}
	label, summary := b.Label, redactSecrets(b.Text)
	if b.Kind == render.KindToolResult {
		label, summary = "result", render.Abbrev(strings.Join(strings.Fields(summary), " "), 120)
	}
	errAttr := ""
	if b.IsError {
		errAttr = " data-error"
	}
	var s strings.Builder
	s.WriteString(`<details class="tool"` + errAttr + `><summary><span class="tool-name">` + esc(label) + "</span>")
	if summary != "" {
		s.WriteString(" " + esc(summary))
	}
	s.WriteString("</summary>")
	if detail != "" {
		s.WriteString("<pre>" + esc(detail) + "</pre>")
	}
	s.WriteString("</details>\n")
	return s.String()
}

var shareURLRe = regexp.MustCompile(`(?i)\bhttps?://[^\s"'<>]+`)

// privateLinks counts the distinct http(s) URLs in a document body whose host is private:
// a tailnet name, a single label, localhost, or a loopback, private or link-local address.
func privateLinks(body []byte) int {
	seen := map[string]bool{}
	for _, m := range shareURLRe.FindAll(body, -1) {
		s := html.UnescapeString(string(m))
		if seen[s] {
			continue
		}
		if u, err := url.Parse(s); err == nil && privateHost(u.Hostname()) {
			seen[s] = true
		}
	}
	return len(seen)
}

func privateHost(h string) bool {
	h = strings.TrimSuffix(strings.ToLower(h), ".")
	if h == "" {
		return false
	}
	if ip := net.ParseIP(h); ip != nil {
		return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() || ip.IsLinkLocalMulticast()
	}
	return h == "localhost" || strings.HasSuffix(h, ".localhost") || strings.HasSuffix(h, ".ts.net") ||
		strings.HasSuffix(h, ".local") || strings.HasSuffix(h, ".internal") || !strings.Contains(h, ".")
}

// docLang is "ja" when the title or body has Japanese script, else "en".
func docLang(title string, body []byte) string {
	for _, s := range []string{title, string(body)} {
		for _, r := range s {
			if r > 0x2fff && unicode.In(r, unicode.Hiragana, unicode.Katakana, unicode.Han) {
				return "ja"
			}
		}
	}
	return "en"
}
