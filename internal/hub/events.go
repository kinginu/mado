package hub

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/kinginu/mado/internal/approval"
	"github.com/kinginu/mado/internal/inbox/push"
	"github.com/kinginu/mado/internal/kb"
	"github.com/kinginu/mado/internal/proto"
	"github.com/kinginu/mado/internal/tools"
)

// `mado event emit` (docs/events.md): an authenticated POST names an event and its
// scheduled time; the hub fires the event's jobs once per pair. A job starts its session
// only on the section text the owner approved; otherwise it raises a card with no session.

// eventJobTool is the tool name of an event job's approval card; no model has this tool.
const eventJobTool = "event_job"

// eventFireTimeout bounds one event's starts (a code session may wait 2 minutes for its worker).
const eventFireTimeout = 5 * time.Minute

type eventState struct {
	limit ingestLimiter
	locks sync.Map // job id -> *sync.Mutex: one fire of a job at a time
}

func (h *Hub) setupEvents() error {
	h.registerApproval(eventJobTool, eventJobHandler{h})
	if ref := h.cfg.Events.KeyRef; ref != "" {
		if _, ok := h.secrets.Keys[ref]; !ok {
			return fmt.Errorf("[events] key_ref %q not in secrets file", ref)
		}
	}
	return nil
}

func (h *Hub) eventRoutes(mux *http.ServeMux) {
	// No cookie, no CSRF: the bearer token of [events] key_ref.
	mux.HandleFunc("POST /api/events/emit", h.handleEmit)
	h.eventUIRoutes(mux)
}

// EmitResult is the answer to an emit: the rows of the pair, earlier ones for a repeat.
type EmitResult struct {
	Event     string        `json:"event"`
	At        string        `json:"at"`
	Duplicate bool          `json:"duplicate"`
	Done      bool          `json:"done"`
	Results   []EventLogRow `json:"results"`
}

// NormalizeEventTime parses an RFC 3339 time and spells the instant in UTC, so the same
// instant written with another offset is the same pair.
func NormalizeEventTime(s string) (string, error) {
	t, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(s))
	if err != nil {
		return "", fmt.Errorf("at: an RFC 3339 time such as 2026-12-10T09:00:00+09:00")
	}
	return t.UTC().Format(time.RFC3339Nano), nil
}

func (h *Hub) handleEmit(w http.ResponseWriter, r *http.Request) {
	ref := h.cfg.Events.KeyRef
	if ref == "" {
		apiError(w, http.StatusNotFound, "event emits are off on this hub ([events] key_ref)")
		return
	}
	tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || !push.CheckToken(tok, h.secrets.Keys[ref]) {
		time.Sleep(200 * time.Millisecond)
		apiError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	if !h.events.limit.allow("emit", time.Now()) {
		w.Header().Set("Retry-After", "60")
		apiError(w, http.StatusTooManyRequests, "at most 60 requests per minute")
		return
	}
	var q struct {
		Name string `json:"name"`
		At   string `json:"at"`
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4096))
	if err != nil || json.Unmarshal(body, &q) != nil {
		apiError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if err := CheckEventName("event", q.Name); err != nil {
		apiError(w, http.StatusBadRequest, err.Error())
		return
	}
	at, err := NormalizeEventTime(q.At)
	if err != nil {
		apiError(w, http.StatusBadRequest, err.Error())
		return
	}
	res, err := h.fireEvent(q.Name, at)
	if err != nil {
		h.log.Error("event emit", "event", q.Name, "at", at, "err", err)
		apiError(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// fireEvent claims (name, at) and runs each job of the event; a repeat of the pair runs
// nothing and returns what the first one logged so far.
func (h *Hub) fireEvent(name, at string) (*EmitResult, error) {
	emitID, fresh, err := h.store.claimEmit(name, at)
	if err != nil {
		return nil, err
	}
	res := &EmitResult{Event: name, At: at, Duplicate: !fresh}
	if fresh {
		h.runEmit(emitID, name, at)
	}
	res.Done = h.store.emitDone(emitID)
	res.Results, err = h.store.eventLog(`emit_id=? ORDER BY id`, emitID)
	return res, err
}

func (h *Hub) runEmit(emitID int64, name, at string) {
	defer h.store.finishEmit(emitID)
	jobs, err := h.store.EventJobs(name)
	if err != nil {
		h.store.addEventLog(emitID, name, at, nil, EventFailed, "could not read the jobs", "", "")
		return
	}
	if len(jobs) == 0 {
		h.store.addEventLog(emitID, name, at, nil, EventNoJob, "no job is registered for this event", "", "")
		return
	}
	ctx, cancel := context.WithTimeout(h.planCtx, eventFireTimeout)
	defer cancel()
	var wg sync.WaitGroup
	for _, j := range jobs {
		wg.Add(1)
		h.planWG.Add(1)
		go func() {
			defer wg.Done()
			defer h.planWG.Done()
			h.fireJob(ctx, emitID, name, at, j)
		}()
	}
	wg.Wait()
}

func (h *Hub) jobLock(id int64) *sync.Mutex {
	m, _ := h.events.locks.LoadOrStore(id, &sync.Mutex{})
	return m.(*sync.Mutex)
}

// fireJob decides one job: skip while its last session runs, start on the approved text,
// otherwise raise (or point at) the card for the text as it is now.
func (h *Hub) fireJob(ctx context.Context, emitID int64, ev, at string, j0 *EventJob) {
	mu := h.jobLock(j0.ID)
	mu.Lock()
	defer mu.Unlock()
	j, err := h.store.eventJobByID(j0.ID) // the decision reads the job under its lock
	if err != nil {
		h.store.addEventLog(emitID, ev, at, j0, EventFailed, "the job was removed", "", "")
		return
	}
	logRow := func(outcome, detail, sid, aid string) int64 {
		return h.store.addEventLog(emitID, ev, at, j, outcome, detail, sid, aid)
	}
	if state := h.sessionBusy(j.LastSession); state != "" {
		logRow(EventSkipped, "the previous session is still "+state, j.LastSession, "")
		return
	}
	brief, version, err := h.jobBrief(ctx, j)
	if err != nil {
		logRow(EventFailed, approvalErr(err), "", "")
		return
	}
	q := h.jobStartReq(j, brief)
	if err := h.normalizeStart(j.Owner, &q); err != nil {
		logRow(EventFailed, approvalErr(err), "", "")
		return
	}
	hash := briefHash(brief)
	if j.ApprovedVersion == 0 || j.ApprovedVersion != version || j.ApprovedHash != hash {
		aid, fresh, err := h.raiseJobCard(ctx, ev, at, j, version, hash, q)
		switch {
		case err != nil:
			logRow(EventFailed, approvalErr(err), "", "")
		case fresh:
			logRow(EventAwaiting, fmt.Sprintf("section v=%d is not approved; card raised", version), "", aid)
		default:
			logRow(EventAwaiting, fmt.Sprintf("section v=%d is not approved; the card raised earlier still waits", version), "", aid)
		}
		return
	}
	row := logRow(EventStarting, fmt.Sprintf("approved v=%d", version), "", "")
	sid, _, err := h.startWorkSession(ctx, j.Owner, q)
	if sid != "" {
		h.store.setEventJobSession(j.ID, sid)
	}
	if err != nil {
		h.store.setEventLog(row, EventFailed, approvalErr(err), sid)
		return
	}
	h.store.setEventLog(row, EventStarted, fmt.Sprintf("approved v=%d", version), sid)
}

// sessionBusy is the state of a session that still runs ("" when it does not, or is
// gone), as session_status sees it.
func (h *Hub) sessionBusy(id string) string {
	if id == "" {
		return ""
	}
	s, err := h.store.Session(id)
	if err != nil {
		return ""
	}
	state := s.State
	if s.IsChat() && h.runner != nil && h.runner.Running(s.ID) {
		state = proto.StateRunning
	}
	switch state {
	case proto.StateStarting, proto.StateRunning, proto.StateWaitingApproval:
		return state
	}
	return ""
}

// jobBrief is the section's reader text (nested sections included) and its version.
func (h *Hub) jobBrief(ctx context.Context, j *EventJob) (string, int64, error) {
	if h.kb == nil || h.records == nil {
		return "", 0, userError("the knowledge base or the records are off on this hub")
	}
	text, version, err := h.sectionText(ctx, j.Owner, j.Page, j.Section)
	if err != nil {
		return "", 0, err
	}
	if len(text) > maxBrief {
		return "", 0, userError(fmt.Sprintf("the section text is %d bytes; a brief holds at most %d", len(text), maxBrief))
	}
	return text, version, nil
}

// sectionText is a page section's reader text (nested sections included) and its version.
func (h *Hub) sectionText(ctx context.Context, owner, page, section string) (string, int64, error) {
	if h.kb == nil {
		return "", 0, userError("the knowledge base is off on this hub")
	}
	p, err := h.kb.store.Page(ctx, owner, page)
	if err != nil {
		return "", 0, userError("no page " + page)
	}
	sec, err := h.kb.store.GetSection(ctx, owner, p.ID, section)
	if err != nil {
		return "", 0, userError(fmt.Sprintf("page %s has no section %s", page, section))
	}
	text, err := h.kb.reader.Section(ctx, p, section, kb.ReaderOptions{})
	if err != nil {
		return "", 0, userError(fmt.Sprintf("page %s has no section %s", page, section))
	}
	return strings.TrimSpace(text), sec.Version, nil
}

func briefHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func (h *Hub) jobStartReq(j *EventJob, brief string) startReq {
	return startReq{Kind: j.Kind, Item: j.Item, Approach: "event job " + j.Name, Brief: brief, Profile: j.Profile,
		Folder: j.Folder, Caller: "event:" + j.Name}
}

// jobCardCont is an event job card's continuation: the start exactly as the card shows it.
type jobCardCont struct {
	Job     int64    `json:"job"`
	Name    string   `json:"name"`
	Rev     int64    `json:"rev"`
	Version int64    `json:"version"`
	Hash    string   `json:"hash"`
	Start   startReq `json:"start"`
}

// raiseJobCard stores the card for this job, revision and text; when one still waits it
// is returned instead (fresh false). A card for another text of the job supersedes.
func (h *Hub) raiseJobCard(ctx context.Context, ev, at string, j *EventJob, version int64, hash string, q startReq) (string, bool, error) {
	ref := fmt.Sprintf("%d/%d/%d/%s", j.ID, j.Rev, version, hash[:16])
	if as, err := h.store.toolApprovals(`tool=? AND ref=? AND state=? AND (expires_at=0 OR expires_at>?) ORDER BY created_at DESC LIMIT 1`,
		eventJobTool, ref, apPending, nowMS()); err == nil && len(as) == 1 {
		return as[0].ID, false, nil
	}
	cont, _ := json.Marshal(jobCardCont{Job: j.ID, Name: j.Name, Rev: j.Rev, Version: version, Hash: hash, Start: q})
	fields := []approval.Field{{Key: "Job", Value: fmt.Sprintf("%s (revision %d)", j.Name, j.Rev)}, {Key: "Event", Value: ev + " at " + at},
		{Key: "Brief from", Value: fmt.Sprintf("%s#%s v=%d", j.Page, j.Section, version)},
		{Key: "Work item", Value: fmt.Sprintf("#%d %s", q.Item, q.ItemTitle)}, {Key: "Kind", Value: q.Kind}}
	if q.Kind == "code" {
		fields = append(fields, approval.Field{Key: "Machine", Value: q.Machine}, approval.Field{Key: "Directory", Value: q.CWD})
	} else {
		fields = append(fields, approval.Field{Key: "Backend", Value: q.Backend})
	}
	if q.Profile != "" {
		fields = append(fields, approval.Field{Key: "Profile", Value: q.Profile})
	}
	if q.Folder != "" {
		fields = append(fields, approval.Field{Key: "Folder", Value: q.Folder})
	}
	req := &approval.Request{Title: "Run event job " + j.Name, Detail: approval.Detail{Fields: fields, Text: q.Brief}, Risk: approval.Other,
		TTL: 24 * time.Hour, Timeout: eventFireTimeout, Continuation: cont, Ref: ref, ReplaceKey: "job:" + strconv.FormatInt(j.ID, 10),
		NoteKind: "approval"}
	if _, err := h.requestApproval(ctx, "", j.Owner, eventJobTool, tools.Result{Approval: req}); err != nil {
		return "", false, err
	}
	a, err := h.store.ToolApprovalByRef(eventJobTool, ref)
	if err != nil {
		return "", false, err
	}
	return a.ID, true, nil
}

// eventJobHandler runs an approved event job card: it records the version as approved
// and starts the session with the card's text.
type eventJobHandler struct{ h *Hub }

func (eh eventJobHandler) Resume(ctx context.Context, c approval.Call) (approval.Outcome, error) {
	h := eh.h
	var jc jobCardCont
	if err := json.Unmarshal(c.Continuation, &jc); err != nil {
		return approval.Outcome{}, tools.Error("bad continuation")
	}
	fail := func(msg string) (approval.Outcome, error) {
		h.store.settleCard(c.ID, EventFailed, msg, "")
		return approval.Outcome{}, tools.Error(msg)
	}
	j, err := h.store.eventJobByID(jc.Job)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && j.Owner != c.Owner) {
		return fail("the job " + jc.Name + " no longer exists")
	}
	if err != nil {
		return fail("could not read the job")
	}
	mu := h.jobLock(j.ID)
	mu.Lock()
	defer mu.Unlock()
	if ok, err := h.store.approveEventJob(j.ID, jc.Rev, jc.Version, jc.Hash); err != nil || !ok {
		return fail("the job changed after this card was raised; the next event raises a new card")
	}
	h.store.Audit(c.Owner, "event_job_approve", fmt.Sprintf("%s rev=%d v=%d approval=%s", j.Name, jc.Rev, jc.Version, c.ID))
	sid, aid, err := h.startWorkSession(ctx, c.Owner, jc.Start)
	if sid != "" {
		h.store.setEventJobSession(j.ID, sid)
	}
	if err != nil {
		h.store.settleCard(c.ID, EventFailed, "approved v="+strconv.FormatInt(jc.Version, 10)+"; "+approvalErr(err), sid)
		return approval.Outcome{}, err
	}
	h.store.settleCard(c.ID, EventStarted, fmt.Sprintf("approved v=%d on card %s", jc.Version, c.ID), sid)
	return approval.Outcome{Text: "session_id: " + sid + "\nattempt_id: " + strconv.FormatInt(aid, 10)}, nil
}

// Closed records a card that did not run on the rows that waited for it.
func (eh eventJobHandler) Closed(c approval.Call, state, reason string) approval.Outcome {
	outcome := EventRejected
	switch state {
	case "expired":
		outcome = EventExpired
	case "superseded":
		outcome, reason = EventSuperseded, "a newer card for the job replaced it"
	}
	eh.h.store.settleCard(c.ID, outcome, reason, "")
	return approval.Outcome{Quiet: true}
}
