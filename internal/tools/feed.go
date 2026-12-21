package tools

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/net/html/charset"

	"github.com/kinginu/mado/internal/prompts"
)

// MaxFeedBytes is how far fetch_url reads a feed: the stream parser keeps only the
// items, so it may read past MaxFetchBytes.
const MaxFeedBytes = 10 << 20

// feedSummarySteps are the summary lengths (characters) tried in turn until the list
// fits; 0 drops the summaries.
var feedSummarySteps = []int{600, 400, 250, 150, 80, 0}

// feedFieldMax caps the raw text kept per item field, so article bodies cost no memory.
const feedFieldMax = 64 << 10

const (
	atomNS  = "http://www.w3.org/2005/Atom"
	atom03  = "http://purl.org/atom/ns#"
	rdfNS   = "http://www.w3.org/1999/02/22-rdf-syntax-ns#"
	dateFmt = "2006-01-02 15:04 UTC"
)

type feedItem struct {
	title, link, summary string
	date                 time.Time
}

type feed struct {
	kind  string // RSS, RSS 1.0 or Atom
	title string
	items []feedItem
	cut   string // why the feed was not read to its end; empty when it was
}

// feedType reports whether a response of this media type may be a feed; the root
// element decides. HTML and plain text count, since the root of a real HTML page is
// never a feed's.
func feedType(mt string) bool {
	switch mt {
	case "application/xml", "text/xml", "text/html", "text/plain":
		return true
	}
	return strings.HasSuffix(mt, "+xml") && mt != "application/xhtml+xml"
}

// countReader counts the bytes read and keeps the first error other than EOF.
type countReader struct {
	r   io.Reader
	n   int64
	err error
}

func (c *countReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	if err != nil && err != io.EOF && c.err == nil {
		c.err = err
	}
	return n, err
}

// field is an item child being captured.
type field struct {
	name  string
	depth int
	plain bool // Atom type="text": no HTML to strip
	buf   strings.Builder
}

func (f *field) write(b []byte) {
	if room := feedFieldMax - f.buf.Len(); room > 0 {
		if len(b) > room {
			b = b[:room]
		}
		f.buf.Write(b)
	}
}

// parseFeed reads an RSS (0.9x, 1.0, 2.0) or Atom document as a stream and keeps the
// complete items. It returns nil when r is not a feed or breaks before any item.
func parseFeed(r io.Reader) (*feed, error) {
	d := xml.NewDecoder(r)
	d.Strict = false
	d.Entity = xml.HTMLEntity
	d.CharsetReader = charset.NewReaderLabel
	var root xml.StartElement
	for {
		tok, err := d.Token()
		if err != nil {
			return nil, err
		}
		if cd, ok := tok.(xml.CharData); ok && len(bytes.Trim(cd, " \t\r\n\ufeff")) > 0 {
			return nil, nil
		}
		if se, ok := tok.(xml.StartElement); ok {
			root = se
			break
		}
	}
	f := &feed{}
	switch {
	case root.Name.Local == "rss":
		f.kind = "RSS"
		if v := attr(root, "version"); v != "" {
			f.kind += " " + v
		}
	case root.Name.Local == "RDF" && root.Name.Space == rdfNS:
		f.kind = "RSS 1.0"
	case root.Name.Local == "feed" && (root.Name.Space == atomNS || root.Name.Space == atom03):
		f.kind = "Atom"
	default:
		return nil, nil
	}
	atom := f.kind == "Atom"
	var (
		depth, chanDepth, itemDepth = 1, 0, 0
		it                          *itemFields
		cur                         *field
		titleField                  *field
		complete                    bool
	)
	var err error
	for !complete {
		var tok xml.Token
		tok, err = d.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			depth++
			switch {
			case cur != nil || titleField != nil:
				// Markup inside a field (Atom xhtml content) only separates words.
				capturing(cur, titleField).write([]byte{' '})
			case it != nil && depth == itemDepth+1:
				cur = it.start(t, depth, atom)
			case it == nil && (atom && t.Name.Local == "entry" && depth == 2 ||
				!atom && t.Name.Local == "item" && depth <= 3):
				it, itemDepth = &itemFields{}, depth
			case !atom && t.Name.Local == "channel" && depth == 2:
				chanDepth = depth
			case it == nil && f.title == "" && t.Name.Local == "title" &&
				(atom && depth == 2 || chanDepth > 0 && depth == chanDepth+1):
				titleField = &field{name: "title", depth: depth, plain: atom && attr(t, "type") == "text"}
			}
		case xml.EndElement:
			switch {
			case titleField != nil && depth == titleField.depth:
				f.title = fieldText(titleField)
				titleField = nil
			case cur != nil && depth == cur.depth:
				it.end(cur)
				cur = nil
			case cur != nil || titleField != nil:
				capturing(cur, titleField).write([]byte{' '})
			case it != nil && depth == itemDepth:
				f.items = append(f.items, it.item())
				it = nil
			case depth == chanDepth:
				chanDepth = -1
			}
			depth--
			complete = depth == 0
		case xml.CharData:
			if fl := capturing(cur, titleField); fl != nil {
				fl.write(t)
			}
		}
	}
	if f.kind == "RSS 1.0" && chanDepth == 0 {
		return nil, nil // an RDF document with no channel is not a feed
	}
	if !complete && len(f.items) == 0 {
		return nil, err
	}
	return f, err // err is nil when the document was read to its end
}

func capturing(a, b *field) *field {
	if a != nil {
		return a
	}
	return b
}

func attr(e xml.StartElement, local string) string {
	for _, a := range e.Attr {
		if a.Name.Local == local {
			return a.Value
		}
	}
	return ""
}

// itemFields collects one item's children until its end tag.
type itemFields struct {
	title, link, guid, desc, summary, body string
	dates                                  map[string]string
}

func (it *itemFields) start(e xml.StartElement, depth int, atom bool) *field {
	n := e.Name.Local
	switch n {
	case "link":
		if href := attr(e, "href"); href != "" {
			if rel := attr(e, "rel"); (rel == "" || rel == "alternate") && it.link == "" {
				it.link = strings.TrimSpace(href)
			}
			return nil
		}
	case "content":
		if !atom || e.Name.Space != atomNS && e.Name.Space != atom03 {
			return nil
		}
	case "guid":
		if attr(e, "isPermaLink") == "false" {
			return nil
		}
	case "title", "id", "description", "summary", "encoded",
		"pubDate", "published", "issued", "date", "updated", "modified":
	default:
		return nil
	}
	return &field{name: n, depth: depth, plain: atom && attr(e, "type") == "text"}
}

func (it *itemFields) end(f *field) {
	switch f.name {
	case "title":
		it.title = fieldText(f)
	case "link":
		if it.link == "" {
			it.link = strings.TrimSpace(f.buf.String())
		}
	case "guid", "id":
		if s := strings.TrimSpace(f.buf.String()); it.guid == "" && strings.HasPrefix(s, "http") {
			it.guid = s
		}
	case "description":
		it.desc = summaryText(f)
	case "summary":
		it.summary = summaryText(f)
	case "encoded", "content":
		if it.body == "" {
			it.body = summaryText(f)
		}
	default:
		if it.dates == nil {
			it.dates = map[string]string{}
		}
		it.dates[f.name] = f.buf.String()
	}
}

func (it *itemFields) item() feedItem {
	out := feedItem{title: it.title, link: it.link, summary: it.desc}
	if out.link == "" {
		out.link = it.guid
	}
	if out.summary == "" {
		out.summary = it.summary
	}
	if out.summary == "" {
		out.summary = it.body
	}
	for _, k := range []string{"pubDate", "published", "issued", "date", "updated", "modified"} {
		if t, ok := parseFeedDate(it.dates[k]); ok {
			out.date = t
			break
		}
	}
	return out
}

func fieldText(f *field) string {
	s := f.buf.String()
	if !f.plain && strings.ContainsAny(s, "<&") {
		s = HTMLText(s)
	}
	return strings.Join(strings.Fields(s), " ")
}

// summaryText is a field as one line of plain text, no longer than the longest step.
func summaryText(f *field) string {
	s := fieldText(f)
	if r := []rune(s); len(r) > feedSummarySteps[0] {
		s = string(r[:feedSummarySteps[0]+1])
	}
	return s
}

var feedDateLayouts = []string{
	time.RFC1123Z, time.RFC1123, time.RFC3339Nano, time.RFC3339, time.RFC822Z, time.RFC822,
	"Mon, 2 Jan 2006 15:04:05 -0700", "Mon, 2 Jan 2006 15:04:05 MST", "2 Jan 2006 15:04:05 -0700",
	"2 Jan 2006 15:04:05 MST", "Mon, 2 Jan 2006 15:04 -0700", "Mon, 2 Jan 2006 15:04 MST",
	"Mon, 2 January 2006 15:04:05 -0700", "2006-01-02T15:04:05", "2006-01-02T15:04Z07:00",
	"2006-01-02 15:04:05", "2006-01-02",
}

func parseFeedDate(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, false
	}
	for _, l := range feedDateLayouts {
		if t, err := time.Parse(l, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// feedText renders the items newest first within max characters: summaries shrink
// step by step, then the oldest items go, always whole.
func feedText(f *feed, max int) string {
	items := append([]feedItem(nil), f.items...)
	sort.SliceStable(items, func(i, j int) bool {
		a, b := items[i].date, items[j].date
		return !a.IsZero() && (b.IsZero() || a.After(b))
	})
	unit := "items"
	if len(items) == 1 {
		unit = "item"
	}
	head := fmt.Sprintf("%s feed: %d %s, newest first", f.kind, len(items), unit)
	if f.cut != "" {
		head += "\n" + fmt.Sprintf(prompts.FeedCut, f.cut)
	}
	size := func(es []string) int {
		total := utf8.RuneCountInString(head)
		for _, e := range es {
			total += 2 + utf8.RuneCountInString(e)
		}
		return total
	}
	var entries []string
	for _, step := range feedSummarySteps {
		entries = entries[:0]
		for _, it := range items {
			entries = append(entries, feedEntry(it, step))
		}
		if size(entries) <= max {
			return join(head, entries)
		}
	}
	// The note's length with the largest numbers bounds it for any n.
	note := func(n int) string { return fmt.Sprintf(prompts.FeedShown, n, len(items), max) }
	budget := max - utf8.RuneCountInString(note(len(items))) - 1
	n := 0
	for total := utf8.RuneCountInString(head); n < len(entries); n++ {
		total += 2 + utf8.RuneCountInString(entries[n])
		if total > budget {
			break
		}
	}
	return join(head+"\n"+note(n), entries[:n])
}

func join(head string, entries []string) string {
	if len(entries) == 0 {
		return head
	}
	return head + "\n\n" + strings.Join(entries, "\n\n")
}

func feedEntry(it feedItem, summary int) string {
	date := "no date"
	if !it.date.IsZero() {
		date = it.date.UTC().Format(dateFmt)
	}
	title := oneLine(it.title, 300)
	if title == "" {
		title = "(untitled)"
	}
	s := date + " | " + title
	if it.link != "" {
		s += "\n" + oneLine(it.link, 500)
	}
	if summary > 0 && it.summary != "" {
		sum := oneLine(it.summary, summary)
		if strings.HasSuffix(sum, " …") {
			sum = strings.TrimSuffix(sum, " …") + "…"
		}
		s += "\n" + sum
	}
	return s
}

// feedCutReason names why a parse stopped before the end of the feed (read: bytes read).
func feedCutReason(read int64, readErr, parseErr error) string {
	switch {
	case read > MaxFeedBytes:
		return "it is larger than " + strconv.Itoa(MaxFeedBytes>>20) + " MB"
	case readErr != nil:
		return "the download stopped"
	case parseErr == nil || errors.Is(parseErr, io.EOF) || strings.Contains(parseErr.Error(), "unexpected EOF"):
		return "the XML ends early"
	default:
		return "the XML breaks off"
	}
}
