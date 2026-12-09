package pmtiles

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// rangeSource reads byte ranges of an archive. ReadRange may return fewer than n
// bytes only when the range runs past the end of the archive.
type rangeSource interface {
	ReadRange(ctx context.Context, off, n int64) (io.ReadCloser, error)
	Close() error
}

// permanentError marks a failure that retrying cannot fix.
type permanentError struct{ err error }

func (e permanentError) Error() string { return e.err.Error() }
func (e permanentError) Unwrap() error { return e.err }

// ErrRangeIgnored reports an HTTP server that answered a Range request with the whole file.
var ErrRangeIgnored = errors.New("pmtiles: server ignored the Range request (status 200); range requests are required")

// ErrSourceChanged reports that the remote archive changed during an extract.
var ErrSourceChanged = errors.New("pmtiles: source archive changed during the extract (ETag mismatch)")

func openSource(opts ExtractOptions) (rangeSource, error) {
	if strings.HasPrefix(opts.Source, "http://") || strings.HasPrefix(opts.Source, "https://") {
		c := opts.HTTPClient
		if c == nil {
			c = defaultHTTPClient()
		}
		ua := opts.UserAgent
		if ua == "" {
			ua = "mado-pmtiles"
		}
		return &httpSource{url: opts.Source, client: c, ua: ua}, nil
	}
	f, err := os.Open(opts.Source)
	if err != nil {
		return nil, err
	}
	return fileSource{f}, nil
}

type fileSource struct{ f *os.File }

func (s fileSource) ReadRange(_ context.Context, off, n int64) (io.ReadCloser, error) {
	return io.NopCloser(io.NewSectionReader(s.f, off, n)), nil
}

func (s fileSource) Close() error { return s.f.Close() }

func defaultHTTPClient() *http.Client {
	// No overall timeout: a large range may take minutes; ctx bounds the whole run.
	return &http.Client{Transport: &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		IdleConnTimeout:       90 * time.Second,
		MaxIdleConnsPerHost:   8,
		ForceAttemptHTTP2:     true,
	}}
}

type httpSource struct {
	url    string
	client *http.Client
	ua     string

	mu   sync.Mutex
	etag string // from the first response; later ones must match
	seen bool
}

func (s *httpSource) Close() error { return nil }

func (s *httpSource) ReadRange(ctx context.Context, off, n int64) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.url, nil)
	if err != nil {
		return nil, permanentError{err}
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", off, off+n-1))
	req.Header.Set("User-Agent", s.ua)
	// Without this the transport asks for gzip and would hand back a decoded,
	// differently sized representation of the range.
	req.Header.Set("Accept-Encoding", "identity")
	s.mu.Lock()
	etag, seen := s.etag, s.seen
	s.mu.Unlock()
	if etag != "" && !strings.HasPrefix(etag, "W/") {
		req.Header.Set("If-Match", etag)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, err
	}
	fail := func(err error) (io.ReadCloser, error) {
		resp.Body.Close()
		return nil, err
	}
	switch {
	case resp.StatusCode == http.StatusPartialContent:
	case resp.StatusCode == http.StatusOK:
		return fail(permanentError{ErrRangeIgnored})
	case resp.StatusCode == http.StatusPreconditionFailed:
		return fail(permanentError{ErrSourceChanged})
	case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
		return fail(fmt.Errorf("pmtiles: %s: %s", s.url, resp.Status))
	default:
		return fail(permanentError{fmt.Errorf("pmtiles: %s: %s", s.url, resp.Status)})
	}
	if ce := resp.Header.Get("Content-Encoding"); ce != "" && ce != "identity" {
		return fail(permanentError{fmt.Errorf("pmtiles: %s: unexpected Content-Encoding %q on a range", s.url, ce)})
	}
	got := resp.Header.Get("ETag")
	if seen && got != etag {
		return fail(permanentError{fmt.Errorf("%w: %q then %q", ErrSourceChanged, etag, got)})
	}
	if !seen {
		s.mu.Lock()
		if !s.seen {
			s.etag, s.seen = got, true
		} else if s.etag != got {
			s.mu.Unlock()
			return fail(permanentError{fmt.Errorf("%w: %q then %q", ErrSourceChanged, s.etag, got)})
		}
		s.mu.Unlock()
	}
	first, last, total, err := parseContentRange(resp.Header.Get("Content-Range"))
	if err != nil {
		return fail(permanentError{fmt.Errorf("pmtiles: %s: %w", s.url, err)})
	}
	want := off + n - 1
	if first != off || last > want || (last < want && (total < 0 || last != total-1)) {
		return fail(permanentError{fmt.Errorf("pmtiles: %s: asked for bytes %d-%d, got %d-%d/%d", s.url, off, want, first, last, total)})
	}
	if resp.ContentLength >= 0 && resp.ContentLength != last-first+1 {
		return fail(permanentError{fmt.Errorf("pmtiles: %s: Content-Length %d for bytes %d-%d", s.url, resp.ContentLength, first, last)})
	}
	return resp.Body, nil
}

// parseContentRange parses "bytes first-last/total"; total is -1 when given as "*".
func parseContentRange(v string) (first, last, total int64, err error) {
	rest, ok := strings.CutPrefix(v, "bytes ")
	span, size, ok2 := strings.Cut(rest, "/")
	a, b, ok3 := strings.Cut(span, "-")
	if !ok || !ok2 || !ok3 {
		return 0, 0, 0, fmt.Errorf("bad Content-Range %q", v)
	}
	if first, err = strconv.ParseInt(a, 10, 64); err == nil {
		last, err = strconv.ParseInt(b, 10, 64)
	}
	total = -1
	if err == nil && size != "*" {
		total, err = strconv.ParseInt(size, 10, 64)
	}
	if err != nil || last < first {
		return 0, 0, 0, fmt.Errorf("bad Content-Range %q", v)
	}
	return first, last, total, nil
}

// countingSource tallies requests and body bytes for ExtractResult.
type countingSource struct {
	src      rangeSource
	requests atomic.Int64
	bytes    atomic.Int64
	backoff  time.Duration // first retry delay; doubles per attempt
	attempts int
}

type countingBody struct {
	io.ReadCloser
	n *atomic.Int64
}

func (b countingBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.n.Add(int64(n))
	return n, err
}

// fetch reads [off, off+n) and hands the body to fn, retrying transient failures of
// either the request or fn's reading. fn must be safe to run again from scratch.
func (c *countingSource) fetch(ctx context.Context, off, n int64, fn func(io.Reader) error) error {
	delay := c.backoff
	var err error
	for attempt := 1; ; attempt++ {
		err = c.fetchOnce(ctx, off, n, fn)
		var perm permanentError
		if err == nil || ctx.Err() != nil || errors.As(err, &perm) || attempt >= c.attempts {
			break
		}
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return ctx.Err()
		}
		delay *= 2
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var perm permanentError
	if errors.As(err, &perm) {
		return perm.err
	}
	return err
}

func (c *countingSource) fetchOnce(ctx context.Context, off, n int64, fn func(io.Reader) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.requests.Add(1)
	body, err := c.src.ReadRange(ctx, off, n)
	if err != nil {
		return err
	}
	defer body.Close()
	return fn(countingBody{body, &c.bytes})
}
