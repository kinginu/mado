package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/kinginu/mado/internal/files"
	"github.com/kinginu/mado/internal/kb"
	"github.com/kinginu/mado/internal/kbimport"
	"github.com/kinginu/mado/internal/proto"
)

// Imports into the knowledge base (DESIGN §33.20): the request, the attachment sink
// over the hub's files, and the one function both the routes and `mado hub kb-import`
// run. Pages are saved through the store's checked pipeline (CreatePageWith,
// ReplacePageWith) with the real checker and an import author.

// KBImportConfig is [kb_import]: what the hub's import routes may read.
type KBImportConfig struct {
	// Allow lists directories an import may read from the server (each with everything
	// under it); empty refuses every server-side path (uploads still work).
	Allow []string `toml:"allow"`
	// TeXImage is the Docker image that compiles TikZ figures; "" imports LaTeX books
	// without figures.
	TeXImage string `toml:"tex_image"`
	// MaxUploadMB caps an uploaded vault zip (default 200).
	MaxUploadMB int `toml:"max_upload_mb"`
	// Scratch is where uploads are unpacked and figures built (default the system temp).
	Scratch string `toml:"scratch"`
}

// KBImportRequest describes one import.
type KBImportRequest struct {
	Kind     string   `json:"kind"` // vault | latex
	Path     string   `json:"path,omitempty"`
	Source   string   `json:"source,omitempty"`
	Prefix   string   `json:"prefix,omitempty"`
	Include  []string `json:"include,omitempty"`
	Exclude  []string `json:"exclude,omitempty"`
	Mapping  string   `json:"mapping,omitempty"` // the mapping file's TOML
	TagItems bool     `json:"tag_items,omitempty"`
	Book     string   `json:"book,omitempty"`
	Figures  *bool    `json:"figures,omitempty"`
	English  bool     `json:"english,omitempty"`
	Map      *bool    `json:"map,omitempty"`
	Chapters []int    `json:"chapters,omitempty"`
	DryRun   bool     `json:"dry_run,omitempty"`
	TeXImage string   `json:"-"` // set by the caller from config or flags
	Scratch  string   `json:"-"`
	Upload   string   `json:"upload,omitempty"` // an unpacked upload (the hub's own directory)
}

// KBImportProgress is reported while an import runs.
type KBImportProgress struct {
	Phase   string `json:"phase"` // convert | figures | store | done
	Done    int    `json:"done"`
	Total   int    `json:"total"`
	Current string `json:"current,omitempty"`
}

// kbImportFiles stores attachment bytes as hub files (as the upload route does).
type kbImportFiles struct {
	store *Store
	blobs files.Blobs
	kb    *kb.Store
	quota int64
}

func (f kbImportFiles) PutAttachment(ctx context.Context, user, pageID string, a *kbimport.Attachment) error {
	name := cleanAttachmentName(a.Name)
	mimeType, _, err := files.Classify(name, a.Data)
	if err != nil {
		return err
	}
	if f.quota > 0 && f.store.UserFileBytes(user)+int64(len(a.Data)) > f.quota {
		return errors.New("the files quota would be exceeded")
	}
	sha, err := f.blobs.Put(a.Data)
	if err != nil {
		return err
	}
	row := FileRow{ID: proto.NewID(), OwnerSub: user, Name: name, Mime: mimeType, Size: int64(len(a.Data)), SHA256: sha, Origin: "kb"}
	if err := f.store.InsertFile(row); err != nil {
		return err
	}
	if err := f.kb.AddAttachment(ctx, user, kb.Attachment{PageID: pageID, Name: name, FileID: row.ID, Mime: mimeType, Size: row.Size, SHA256: sha}); err != nil {
		if orphan, derr := f.store.DeleteFile(&row); derr == nil && orphan {
			_ = f.blobs.Remove(sha)
		}
		return err
	}
	return nil
}

// RunKBImport converts and stores one import for user. ks is the knowledge store
// (its Checker nil or the real checker).
func RunKBImport(ctx context.Context, cfg *Config, st *Store, ks *kb.Store, user string, req KBImportRequest,
	progress func(KBImportProgress)) (*kbimport.Report, error) {
	if progress == nil {
		progress = func(KBImportProgress) {}
	}
	started := time.Now()
	dir := req.Path
	if req.Upload != "" {
		dir = req.Upload
	}
	if dir == "" {
		return nil, userError("a path is required")
	}
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return nil, userError("not a directory: " + dir)
	}
	rep := kbimport.NewReport(req.Kind, req.DryRun)
	progress(KBImportProgress{Phase: "convert"})
	var batch *kbimport.Batch
	var err error
	switch req.Kind {
	case "vault":
		var m *kbimport.Mapping
		if strings.TrimSpace(req.Mapping) != "" {
			if m, err = kbimport.ParseMapping(req.Mapping); err != nil {
				return nil, userError(err.Error())
			}
		}
		src := req.Source
		if src == "" {
			src = "vault:" + filepath.Base(filepath.Clean(dir))
		}
		batch, err = kbimport.ConvertVault(os.DirFS(dir), kbimport.VaultOptions{Source: src, Prefix: req.Prefix, Include: req.Include,
			Exclude: req.Exclude, Mapping: m, TagItems: req.TagItems}, rep)
	case "latex":
		figures := req.TeXImage != ""
		if req.Figures != nil {
			figures = *req.Figures && req.TeXImage != ""
		}
		mapOn := req.Map == nil || *req.Map
		if figures {
			progress(KBImportProgress{Phase: "figures"})
		}
		batch, err = kbimport.ConvertLatex(ctx, os.DirFS(dir), kbimport.LatexOptions{Source: req.Source, Prefix: req.Prefix, Book: req.Book,
			Figures: figures, Compiler: kbimport.Compiler{Image: req.TeXImage, Scratch: req.Scratch, Jobs: 8}, English: req.English,
			Map: mapOn, Chapters: req.Chapters}, rep)
	default:
		return nil, userError("kind: expected vault or latex")
	}
	if err != nil {
		return nil, err
	}
	rep.Source = batch.Source
	quota := int64(cfg.Chat.UserQuotaMB) << 20
	env := kbimport.Env{Store: ks, User: user, DryRun: req.DryRun,
		Files: kbImportFiles{store: st, blobs: files.Blobs{Dir: cfg.Chat.DataDir}, kb: ks, quota: quota},
		Progress: func(done, total int, cur string) {
			progress(KBImportProgress{Phase: "store", Done: done, Total: total, Current: cur})
		}}
	if err := kbimport.Apply(ctx, env, batch, rep); err != nil {
		return rep, err
	}
	rep.Finish(started)
	progress(KBImportProgress{Phase: "done", Done: len(batch.Pages), Total: len(batch.Pages)})
	return rep, nil
}

// --- run records (kbimport_runs)

// KBImportRun is one import as the routes show it.
type KBImportRun struct {
	ID        string           `json:"id"`
	Kind      string           `json:"kind"`
	Source    string           `json:"source"`
	State     string           `json:"state"` // running | done | failed | interrupted
	DryRun    bool             `json:"dry_run"`
	Progress  KBImportProgress `json:"progress"`
	Error     string           `json:"error,omitempty"`
	StartedAt int64            `json:"started_at"`
	EndedAt   int64            `json:"ended_at,omitempty"`
	Counts    map[string]int   `json:"counts,omitempty"`
	request   KBImportRequest
}

func (s *Store) kbImportInsert(user string, r *KBImportRun) error {
	req, _ := json.Marshal(r.request)
	prog, _ := json.Marshal(r.Progress)
	_, err := s.db.Exec(`INSERT INTO kbimport_runs(user_id, id, kind, source, request, state, progress, started_at) VALUES(?,?,?,?,?,?,?,?)`,
		user, r.ID, r.Kind, r.Source, string(req), r.State, string(prog), r.StartedAt)
	return err
}

func (s *Store) kbImportUpdate(user, id, state string, prog *KBImportProgress, rep *kbimport.Report, errText string) error {
	sets := []string{"state=?"}
	args := []any{state}
	if prog != nil {
		b, _ := json.Marshal(prog)
		sets, args = append(sets, "progress=?"), append(args, string(b))
	}
	if rep != nil {
		b, _ := json.Marshal(rep)
		sets, args = append(sets, "report=?"), append(args, string(b))
	}
	if state != "running" {
		sets, args = append(sets, "ended_at=?", "error=?"), append(args, time.Now().UnixMilli(), errText)
	}
	args = append(args, user, id)
	_, err := s.db.Exec(`UPDATE kbimport_runs SET `+strings.Join(sets, ", ")+` WHERE user_id=? AND id=?`, args...)
	return err
}

func (s *Store) kbImportRuns(user, id string) ([]KBImportRun, error) {
	q := `SELECT id, kind, source, request, state, progress, error, started_at, ended_at, report FROM kbimport_runs WHERE user_id=?`
	args := []any{user}
	if id != "" {
		q += ` AND id=?`
		args = append(args, id)
	}
	rows, err := s.db.Query(q+` ORDER BY started_at DESC LIMIT 100`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []KBImportRun{}
	for rows.Next() {
		var r KBImportRun
		var req, prog, rep string
		if err := rows.Scan(&r.ID, &r.Kind, &r.Source, &req, &r.State, &prog, &r.Error, &r.StartedAt, &r.EndedAt, &rep); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(req), &r.request)
		_ = json.Unmarshal([]byte(prog), &r.Progress)
		r.DryRun = r.request.DryRun
		if rep != "" {
			var c struct {
				Counts map[string]int `json:"counts"`
			}
			_ = json.Unmarshal([]byte(rep), &c)
			r.Counts = c.Counts
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) kbImportReport(user, id string) (string, error) {
	var rep string
	err := s.db.QueryRow(`SELECT report FROM kbimport_runs WHERE user_id=? AND id=?`, user, id).Scan(&rep)
	return rep, err
}

// kbImportInterrupt marks the runs a stopped hub left running as interrupted.
func (s *Store) kbImportInterrupt() error {
	_, err := s.db.Exec(`UPDATE kbimport_runs SET state='interrupted', ended_at=? WHERE state='running'`, time.Now().UnixMilli())
	return err
}

func newRunID() string { return "imp-" + strings.ToLower(proto.NewID()[:16]) }

func describeErr(err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, context.Canceled) {
		return "interrupted"
	}
	return fmt.Sprint(err)
}
