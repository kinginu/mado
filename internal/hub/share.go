package hub

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"net/url"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/kinginu/mado/internal/kb"
	"github.com/kinginu/mado/internal/proto"
	"github.com/kinginu/mado/internal/share"
)

// Share links and HTML/PDF export: the hub renders a static snapshot, seals it and
// pushes it to a static host. Owner-only browser actions, never model tools.

// ShareConfig is [share]. Without a target only publishing is off; previews still work.
type ShareConfig struct {
	// BaseURL is the public URL of the host directory the shares land in.
	BaseURL string `toml:"base_url"`
	// Target is "dir:/abs/path" or "sftp://user@host[:port]/abs/path".
	Target string `toml:"target"`
	// KeyFile is the ssh identity of an sftp target; KnownHostsFile overrides ssh's.
	KeyFile        string `toml:"key_file"`
	KnownHostsFile string `toml:"known_hosts_file"`
	// Timeout bounds one upload, delete or listing (default 60s).
	Timeout string `toml:"timeout"`
	// MaxMB caps one published file (default 32).
	MaxMB int `toml:"max_mb"`
}

func (c *ShareConfig) on() bool { return c.Target != "" }

func (c *ShareConfig) timeout() time.Duration {
	if d, err := time.ParseDuration(c.Timeout); err == nil && d > 0 {
		return d
	}
	return 60 * time.Second
}

func (c *ShareConfig) maxBytes() int {
	if c.MaxMB <= 0 {
		return 32 << 20
	}
	return c.MaxMB << 20
}

// applyDefaults validates [share] and expands its paths; it may run more than once.
func (c *ShareConfig) applyDefaults() error {
	c.KeyFile = expandHome(c.KeyFile)
	c.KnownHostsFile = expandHome(c.KnownHostsFile)
	c.BaseURL = strings.TrimRight(c.BaseURL, "/")
	if c.Target == "" {
		if c.BaseURL != "" {
			return errors.New("[share] target is required with base_url")
		}
		return nil
	}
	if c.BaseURL == "" {
		return errors.New("[share] base_url is required with target")
	}
	u, err := url.Parse(c.BaseURL)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("[share] base_url must be an absolute https URL")
	}
	if u.Scheme != "https" && !loopbackHost(u.Hostname()) {
		return errors.New("[share] base_url must be https: readers decrypt shares with WebCrypto, which browsers offer only on https (or localhost)")
	}
	t, err := share.ParseTarget(c.Target)
	if err != nil {
		return fmt.Errorf("[share] %v", err)
	}
	if t.Scheme == "sftp" {
		if c.KeyFile == "" {
			return errors.New("[share] key_file is required for an sftp target")
		}
		if _, err := os.Stat(c.KeyFile); err != nil {
			return fmt.Errorf("[share] key_file: %v", err)
		}
		if c.KnownHostsFile != "" {
			if _, err := os.Stat(c.KnownHostsFile); err != nil {
				return fmt.Errorf("[share] known_hosts_file: %v", err)
			}
		}
	}
	if c.Timeout != "" {
		if d, err := time.ParseDuration(c.Timeout); err != nil || d <= 0 {
			return errors.New("[share] timeout: a duration such as 60s")
		}
	}
	if c.MaxMB < 0 {
		return errors.New("[share] max_mb: not negative")
	}
	return nil
}

const (
	sharePreviewTTL     = 15 * time.Minute
	sharePreviewPerUser = 8
	sharePreviewBytes   = 256 << 20 // all held previews of every user
)

// sharePreview is a built plaintext document waiting to be published or printed.
type sharePreview struct {
	owner, kind, ref, title string
	options                 json.RawMessage
	doc                     []byte
	sha                     string
	expires                 time.Time
}

type shareState struct {
	up share.Uploader // nil without a target: preview and download only
	mu sync.Mutex
	// previews by token
	previews map[string]*sharePreview
}

func (h *Hub) setupShare() error {
	if err := h.store.failInterruptedShares(); err != nil {
		return err
	}
	c := &h.cfg.Share
	if err := c.applyDefaults(); err != nil {
		return err
	}
	h.share = &shareState{previews: map[string]*sharePreview{}}
	if !c.on() {
		return nil
	}
	t, _ := share.ParseTarget(c.Target)
	up, err := share.NewUploader(t, share.SSHOptions{KeyFile: c.KeyFile, KnownHostsFile: c.KnownHostsFile})
	if err != nil {
		return fmt.Errorf("[share] %v", err)
	}
	h.share.up = up
	return nil
}

func (h *Hub) shareRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/shares", h.requireAPI(h.apiShares))
	mux.HandleFunc("POST /api/shares/preview", h.requireAPI(h.apiSharePreview))
	mux.HandleFunc("POST /api/shares", h.requireAPI(h.shareOn(h.apiSharePublish)))
	mux.HandleFunc("POST /api/shares/check", h.requireAPI(h.shareOn(h.apiShareCheck)))
	mux.HandleFunc("DELETE /api/shares/{id}", h.requireAPI(h.shareOn(h.apiShareRevoke)))
	mux.HandleFunc("GET /share-preview/{token}", h.requireUser(h.handleSharePreview))
}

func (h *Hub) shareOn(next func(http.ResponseWriter, *http.Request, *WebSession)) func(http.ResponseWriter, *http.Request, *WebSession) {
	return func(w http.ResponseWriter, r *http.Request, ws *WebSession) {
		if h.share.up == nil {
			apiError(w, http.StatusNotFound, "sharing is off on this hub ([share] in hub.toml)")
			return
		}
		next(w, r, ws)
	}
}

func init() { shellRoutes = append(shellRoutes, "GET /shares") }

func (h *Hub) shareURL(r *ShareRow) string {
	u := h.cfg.Share.BaseURL + "/" + r.ID + "/"
	if r.Key != "" {
		u += "#k=" + r.Key
	}
	return u
}

type apiShare struct {
	ID          string          `json:"id"`
	Kind        string          `json:"kind"`
	Ref         string          `json:"ref"`
	Title       string          `json:"title"`
	Options     json.RawMessage `json:"options"`
	HasPassword bool            `json:"has_password"`
	Size        int64           `json:"size"`
	State       string          `json:"state"`
	LastError   string          `json:"last_error"`
	CreatedAt   int64           `json:"created_at"`
	RevokedAt   int64           `json:"revoked_at"`
	URL         string          `json:"url"`
}

func (h *Hub) shareJSON(r *ShareRow) apiShare {
	out := apiShare{ID: r.ID, Kind: r.Kind, Ref: r.Ref, Title: r.Title, Options: r.Options, HasPassword: r.HasPassword, Size: r.Size,
		State: r.State, LastError: r.LastError, CreatedAt: r.CreatedAt, RevokedAt: r.RevokedAt}
	if r.State != ShareRevoked && h.cfg.Share.BaseURL != "" {
		out.URL = h.shareURL(r)
	}
	return out
}

// apiShares is GET /api/shares: every share of the owner, revoked ones too.
func (h *Hub) apiShares(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	rows, err := h.store.Shares(ws.User.Sub)
	if err != nil {
		apiError(w, http.StatusInternalServerError, "internal error")
		return
	}
	items := []apiShare{}
	for _, row := range rows {
		items = append(items, h.shareJSON(row))
	}
	on := h.share.up != nil
	base := ""
	if on {
		base = h.cfg.Share.BaseURL
	}
	writeJSON(w, http.StatusOK, map[string]any{"enabled": on, "base_url": base, "items": items})
}

// apiSharePreview is POST /api/shares/preview {kind, ref, title, html, options}: builds
// the plaintext document and keeps it under a token for printing, download and publishing.
func (h *Hub) apiSharePreview(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	limit := h.cfg.Share.maxBytes()
	var in struct {
		Kind    string          `json:"kind"`
		Ref     string          `json:"ref"`
		Title   string          `json:"title"`
		HTML    string          `json:"html"`
		Options json.RawMessage `json:"options"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, int64(2*limit+(1<<20)))).Decode(&in); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			apiError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("the page is larger than this hub's %d MB limit ([share] max_mb)", limit>>20))
			return
		}
		apiError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	opts := json.RawMessage("{}")
	if len(in.Options) > 0 && string(in.Options) != "null" {
		var m map[string]any
		if len(in.Options) > 4096 || json.Unmarshal(in.Options, &m) != nil {
			apiError(w, http.StatusBadRequest, "options: a JSON object")
			return
		}
		opts = in.Options
	}
	title := strings.TrimSpace(in.Title)
	if len(title) > 500 {
		apiError(w, http.StatusBadRequest, "title: at most 500 bytes")
		return
	}
	ctx, sub := r.Context(), ws.User.Sub
	warnings := []shareWarning{}
	var doc share.Doc
	switch in.Kind {
	case share.KindPage:
		if h.kb == nil {
			apiError(w, http.StatusNotFound, "the knowledge base is off")
			return
		}
		p, err := h.kb.store.Page(ctx, sub, in.Ref)
		if err != nil {
			kbError(w, err)
			return
		}
		// only a sanity check: nothing relies on it (the document's CSP allows no script)
		if strings.Contains(strings.ToLower(in.HTML), "<script") {
			apiError(w, http.StatusBadRequest, "html: the page body must not contain scripts")
			return
		}
		if len(in.HTML) > limit {
			apiError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("the page is larger than this hub's %d MB limit ([share] max_mb)", limit>>20))
			return
		}
		label, _, err := h.kb.store.EffectivePageLabel(ctx, sub, in.Ref)
		if err != nil {
			kbError(w, err)
			return
		}
		switch label {
		case kb.LabelAsk:
			warnings = append(warnings, shareWarning{Code: "label_ask"})
		case kb.LabelNever:
			warnings = append(warnings, shareWarning{Code: "label_never"})
		}
		if title == "" {
			title = p.Title
		}
		doc = share.Doc{Kind: share.KindPage, Title: title, Body: []byte(in.HTML)}
		in.HTML = ""
	case share.KindSession:
		if !proto.ValidSessionID(in.Ref) {
			apiError(w, http.StatusNotFound, "no such session")
			return
		}
		s, err := h.store.Session(in.Ref)
		if err != nil || s.OwnerSub != sub {
			apiError(w, http.StatusNotFound, "no such session")
			return
		}
		var so shareSessionOpts
		_ = json.Unmarshal(opts, &so)
		opts, _ = json.Marshal(so)
		if h.store.SessionUnrecorded(s.ID) {
			warnings = append(warnings, shareWarning{Code: "scope_unrecorded"})
		}
		reads, releases, err := h.store.shareSessionCounts(s.ID)
		if err != nil {
			apiError(w, http.StatusInternalServerError, "internal error")
			return
		}
		if reads > 0 {
			warnings = append(warnings, shareWarning{Code: "restricted_reads", Detail: fmt.Sprint(reads)})
		}
		if releases > 0 {
			warnings = append(warnings, shareWarning{Code: "vault_releases", Detail: fmt.Sprint(releases)})
		}
		st, body, ws2, err := h.renderSession(s, so)
		if err != nil {
			apiError(w, http.StatusInternalServerError, "internal error")
			return
		}
		warnings = append(warnings, ws2...)
		if title == "" {
			title = st
		}
		doc = share.Doc{Kind: share.KindSession, Title: title, Body: body}
	default:
		apiError(w, http.StatusBadRequest, `kind: "page" or "session"`)
		return
	}
	if n := privateLinks(doc.Body); n > 0 {
		warnings = append(warnings, shareWarning{Code: "private_links", Detail: fmt.Sprint(n)})
	}
	doc.Lang = docLang(doc.Title, doc.Body)
	doc.Snapshot = time.Now().In(h.userLoc(sub))
	out := share.Build(doc)
	doc.Body = nil
	if len(out) > limit {
		apiError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("the snapshot is %.1f MB, above this hub's %d MB limit ([share] max_mb)",
			float64(len(out))/(1<<20), limit>>20))
		return
	}
	sum := sha256.Sum256(out)
	p := &sharePreview{owner: sub, kind: doc.Kind, ref: in.Ref, title: doc.Title, options: opts, doc: out,
		sha: hex.EncodeToString(sum[:]), expires: time.Now().Add(sharePreviewTTL)}
	tok := RandomToken(24)
	h.share.put(tok, p)
	writeJSON(w, http.StatusOK, map[string]any{"token": tok, "sha256": p.sha, "size": len(out), "title": p.title, "warnings": warnings})
}

// put stores a preview, dropping expired ones, the owner's oldest beyond the per-user
// cap and everyone's oldest beyond sharePreviewBytes.
func (s *shareState) put(tok string, p *sharePreview) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.prune()
	var mine, all []string
	total := len(p.doc)
	for k, v := range s.previews {
		all = append(all, k)
		total += len(v.doc)
		if v.owner == p.owner {
			mine = append(mine, k)
		}
	}
	older := func(ks []string) func(i, j int) bool {
		return func(i, j int) bool { return s.previews[ks[i]].expires.Before(s.previews[ks[j]].expires) }
	}
	sort.Slice(mine, older(mine))
	for len(mine) >= sharePreviewPerUser {
		total -= len(s.previews[mine[0]].doc)
		delete(s.previews, mine[0])
		mine = mine[1:]
	}
	sort.Slice(all, older(all))
	for _, k := range all {
		if total <= sharePreviewBytes {
			break
		}
		if v := s.previews[k]; v != nil {
			total -= len(v.doc)
			delete(s.previews, k)
		}
	}
	s.previews[tok] = p
}

// prune drops expired previews; the caller holds mu.
func (s *shareState) prune() {
	now := time.Now()
	for k, v := range s.previews {
		if now.After(v.expires) {
			delete(s.previews, k)
		}
	}
}

// get is the owner's live preview of token, or nil.
func (s *shareState) get(tok, owner string) *sharePreview {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.prune()
	p := s.previews[tok]
	if p == nil || p.owner != owner || time.Now().After(p.expires) {
		return nil
	}
	return p
}

// handleSharePreview is GET /share-preview/{token}: the plaintext document, scriptless
// and sandboxed, for the owner to read, print to PDF or download (?download=1).
func (h *Hub) handleSharePreview(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	p := h.share.get(r.PathValue("token"), ws.User.Sub)
	if p == nil {
		http.Error(w, "this preview has expired; make it again from the share dialog", http.StatusNotFound)
		return
	}
	hd := w.Header()
	hd.Set("Content-Security-Policy", "sandbox; default-src 'none'; style-src 'unsafe-inline'; img-src data:")
	hd.Set("Cache-Control", "no-store")
	hd.Set("X-Content-Type-Options", "nosniff")
	hd.Set("Content-Type", "text/html; charset=utf-8")
	if r.URL.Query().Get("download") == "1" {
		cd := mime.FormatMediaType("attachment", map[string]string{"filename": shareFileName(p.title)})
		if cd == "" {
			cd = `attachment; filename="snapshot.html"`
		}
		hd.Set("Content-Disposition", cd)
	}
	_, _ = w.Write(p.doc)
}

// shareFileName is a download name from a title.
func shareFileName(title string) string {
	name := strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || strings.ContainsRune(`/\:*?"<>|`, r) {
			return '_'
		}
		return r
	}, strings.TrimSpace(title))
	if r := []rune(name); len(r) > 100 {
		name = string(r[:100])
	}
	name = strings.Trim(name, ". ")
	if name == "" {
		name = "snapshot"
	}
	return name + ".html"
}

// apiSharePublish is POST /api/shares {token, password}: seals the previewed document
// and uploads it in the background.
func (h *Hub) apiSharePublish(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	var in struct {
		Token    string `json:"token"`
		Password string `json:"password"`
	}
	if !decodeBody(w, r, &in) {
		return
	}
	p := h.share.get(in.Token, ws.User.Sub)
	if p == nil {
		apiError(w, http.StatusConflict, "the preview has expired or is unknown; preview the snapshot again")
		return
	}
	if len(in.Password) > 1024 {
		apiError(w, http.StatusBadRequest, "password: at most 1024 bytes")
		return
	}
	sealed, key, err := share.Seal(p.doc, share.SealOptions{Password: in.Password})
	if err != nil {
		apiError(w, http.StatusInternalServerError, "internal error")
		return
	}
	if limit := h.cfg.Share.maxBytes(); len(sealed) > limit {
		apiError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("the sealed file is %.1f MB, above this hub's %d MB limit ([share] max_mb)",
			float64(len(sealed))/(1<<20), limit>>20))
		return
	}
	if h.planCtx.Err() != nil {
		apiError(w, http.StatusServiceUnavailable, "the hub is stopping")
		return
	}
	sum := sha256.Sum256(sealed)
	row := &ShareRow{ID: share.NewID(), Owner: ws.User.Sub, Kind: p.kind, Ref: p.ref, Title: p.title, Options: p.options, Key: key,
		HasPassword: in.Password != "", Size: int64(len(sealed)), SHA256: hex.EncodeToString(sum[:]), State: ShareUploading,
		CreatedAt: time.Now().UnixMilli()}
	if err := h.store.InsertShare(row); err != nil {
		apiError(w, http.StatusInternalServerError, "internal error")
		return
	}
	h.store.Audit(ws.User.Sub, "share_create", fmt.Sprintf("%s %s %s", row.Kind, row.Ref, row.ID))
	ctx, cancel := context.WithTimeout(h.planCtx, h.cfg.Share.timeout())
	h.planWG.Add(1)
	go func() {
		defer h.planWG.Done()
		defer cancel()
		err := h.share.up.Put(ctx, row.ID, map[string][]byte{share.IndexFile: sealed})
		state, msg := ShareLive, ""
		if err != nil {
			state, msg = ShareFailed, shareErr(err)
			h.log.Warn("share upload failed", "id", row.ID, "err", err)
		}
		if err := h.store.SetShareState(row.ID, state, msg); err != nil {
			h.log.Warn("share state", "id", row.ID, "err", err)
		}
	}()
	writeJSON(w, http.StatusAccepted, map[string]any{"id": row.ID, "url": h.shareURL(row), "state": row.State})
}

func shareErr(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return "the host did not answer within [share] timeout"
	}
	s := err.Error()
	if len(s) > 600 {
		s = s[:600] + "…"
	}
	return s
}

// apiShareRevoke is DELETE /api/shares/{id}: removes the file from the host. On failure
// the row says revoke_failed and the answer is 502: the file may still be public.
func (h *Hub) apiShareRevoke(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	row, err := h.store.Share(ws.User.Sub, r.PathValue("id"))
	if errors.Is(err, sql.ErrNoRows) {
		apiError(w, http.StatusNotFound, "no such share")
		return
	} else if err != nil {
		apiError(w, http.StatusInternalServerError, "internal error")
		return
	}
	switch row.State {
	case ShareRevoked:
		writeJSON(w, http.StatusOK, h.shareJSON(row))
		return
	case ShareUploading:
		apiError(w, http.StatusConflict, "the upload is still running; try again when it has finished")
		return
	}
	// not the request's context: closing the tab must not abort a revoke
	ctx, cancel := context.WithTimeout(h.planCtx, h.cfg.Share.timeout())
	defer cancel()
	err = h.share.up.Delete(ctx, row.ID)
	h.store.Audit(ws.User.Sub, "share_revoke", fmt.Sprintf("%s %s %s ok=%t", row.Kind, row.Ref, row.ID, err == nil))
	if err != nil {
		msg := shareErr(err)
		_ = h.store.SetShareState(row.ID, ShareRevokeFailed, msg)
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": "the file could not be removed from the host and may still be public: " + msg,
			"state": ShareRevokeFailed})
		return
	}
	if err := h.store.SetShareState(row.ID, ShareRevoked, ""); err != nil {
		apiError(w, http.StatusInternalServerError, "internal error")
		return
	}
	row, _ = h.store.Share(ws.User.Sub, row.ID)
	writeJSON(w, http.StatusOK, h.shareJSON(row))
}

// apiShareCheck is POST /api/shares/check: compares the host's directories with the
// owner's live rows. It deletes nothing.
func (h *Hub) apiShareCheck(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	ctx, cancel := context.WithTimeout(r.Context(), h.cfg.Share.timeout())
	defer cancel()
	remote, err := h.share.up.List(ctx)
	if err != nil {
		apiError(w, http.StatusBadGateway, "listing the host failed: "+shareErr(err))
		return
	}
	idx, err := h.store.shareIndex()
	if err != nil {
		apiError(w, http.StatusInternalServerError, "internal error")
		return
	}
	missing, orphans := []string{}, []string{}
	for id, row := range idx {
		if row.Owner == ws.User.Sub && row.State == ShareLive && !slices.Contains(remote, id) {
			missing = append(missing, id)
		}
	}
	for _, id := range remote {
		row := idx[id]
		switch {
		case row == nil: // nobody's: shown to every user of the host
			orphans = append(orphans, id)
		case row.Owner == ws.User.Sub && row.State != ShareLive && row.State != ShareUploading:
			orphans = append(orphans, id)
		}
	}
	sort.Strings(missing)
	sort.Strings(orphans)
	writeJSON(w, http.StatusOK, map[string]any{"missing": missing, "orphans": orphans})
}
