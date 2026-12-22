// Package share builds, seals and uploads the standalone HTML snapshots of pages and
// sessions that mado publishes to an external static host.
package share

import (
	"bytes"
	_ "embed"
	"html/template"
	"strings"
	"time"
)

//go:embed share.css
var shareCSS string

// pageCSS styles the page bodies the browser renders; the UI owns its content.
//
//go:embed page.css
var pageCSS string

// Kinds of a snapshot.
const (
	KindPage    = "page"
	KindSession = "session"
)

// Doc is one snapshot. Body is trusted HTML: the hub's own transcript renderer, or a
// page body the owner's browser rendered.
type Doc struct {
	Kind     string
	Title    string
	Lang     string // the html lang attribute; "" leaves it out
	Snapshot time.Time
	Body     []byte
}

// DocCSP allows no script, inline styles and data: images only. Build writes it as a
// meta tag; the hub's preview response sends the same policy plus sandbox.
const DocCSP = "default-src 'none'; style-src 'unsafe-inline'; img-src data:; base-uri 'none'; form-action 'none'"

// CSS is the stylesheet a document inlines.
func CSS() string { return shareCSS + "\n" + pageCSS }

// Build renders the complete plaintext document: the form previewed, printed to PDF
// and downloaded, and the content that Seal encrypts.
func Build(d Doc) []byte {
	var b bytes.Buffer
	esc := template.HTMLEscapeString
	b.WriteString("<!doctype html>\n<html")
	if d.Lang != "" {
		b.WriteString(` lang="` + esc(d.Lang) + `"`)
	}
	b.WriteString(">\n<head>\n<meta charset=\"utf-8\">\n")
	b.WriteString(`<meta name="viewport" content="width=device-width, initial-scale=1">` + "\n")
	b.WriteString(`<meta http-equiv="Content-Security-Policy" content="` + DocCSP + `">` + "\n")
	b.WriteString(`<meta name="robots" content="noindex,nofollow">` + "\n")
	b.WriteString(`<meta name="referrer" content="no-referrer">` + "\n")
	b.WriteString("<title>" + esc(d.Title) + "</title>\n")
	b.WriteString("<style>\n" + CSS() + "\n</style>\n</head>\n<body>\n")
	b.Write(mainHTML(d))
	b.WriteString("\n</body>\n</html>\n")
	return b.Bytes()
}

func mainHTML(d Doc) []byte {
	var b bytes.Buffer
	esc := template.HTMLEscapeString
	cls := "share-page"
	if d.Kind == KindSession {
		cls = "share-session"
	}
	b.WriteString(`<main class="share ` + cls + `">` + "\n")
	b.WriteString(`<header class="share-head"><h1>` + esc(d.Title) + `</h1>`)
	if !d.Snapshot.IsZero() {
		b.WriteString(`<p class="share-when">Snapshot of <time datetime="` + d.Snapshot.Format(time.RFC3339) + `">` +
			esc(d.Snapshot.Format("2006-01-02 15:04 MST")) + `</time></p>`)
	}
	b.WriteString("</header>\n")
	b.Write(d.Body)
	b.WriteString("\n</main>")
	return b.Bytes()
}

// parts splits a document from Build into its title, stylesheet and body.
func parts(doc []byte) (title, css, body string, ok bool) {
	s := string(doc)
	head, rest, found := strings.Cut(s, "\n<body>\n")
	if !found {
		return "", "", "", false
	}
	i := strings.LastIndex(rest, "\n</body>")
	if i < 0 {
		return "", "", "", false
	}
	body = rest[:i]
	t0, t1 := strings.Index(head, "<title>"), strings.Index(head, "</title>")
	c0, c1 := strings.Index(head, "<style>\n"), strings.LastIndex(head, "\n</style>")
	if t0 < 0 || t1 < t0 || c0 < 0 || c1 < c0 {
		return "", "", "", false
	}
	title = htmlUnescape(head[t0+len("<title>") : t1])
	css = head[c0+len("<style>\n") : c1]
	return title, css, body, true
}

// htmlUnescape reverses template.HTMLEscapeString.
func htmlUnescape(s string) string {
	return strings.NewReplacer("&lt;", "<", "&gt;", ">", "&#34;", `"`, "&#39;", "'", "&amp;", "&").Replace(s)
}

// lang reads the lang attribute Build wrote.
func lang(doc []byte) string {
	s := string(doc)
	const pre = "<!doctype html>\n<html lang=\""
	if !strings.HasPrefix(s, pre) {
		return ""
	}
	v, _, _ := strings.Cut(s[len(pre):], `"`)
	return htmlUnescape(v)
}
