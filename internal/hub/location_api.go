package hub

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/kinginu/mado/internal/location"
	"github.com/kinginu/mado/internal/records"
)

// The location API (DESIGN §30.9). Phones post with a device token; everything else is
// a browser route scoped to the caller.

func (h *Hub) locationRoutes(mux *http.ServeMux) {
	// No cookie, no CSRF: a device token (DESIGN §30.3).
	mux.HandleFunc("POST /api/loc/owntracks", h.handleOwnTracks)
	mux.HandleFunc("POST /api/loc/overland", h.handleOverland)

	mux.HandleFunc("GET /api/loc/status", h.requireAPI(h.locOn(h.apiLocStatus)))
	mux.HandleFunc("GET /api/loc/devices", h.requireAPI(h.locOn(h.apiLocDevices)))
	mux.HandleFunc("POST /api/loc/devices", h.requireAPI(h.locOn(h.apiLocCreateDevice)))
	mux.HandleFunc("PATCH /api/loc/devices/{id}", h.requireAPI(h.locOn(h.apiLocRenameDevice)))
	mux.HandleFunc("POST /api/loc/devices/{id}/revoke", h.requireAPI(h.locOn(h.apiLocRevokeDevice)))
	mux.HandleFunc("DELETE /api/loc/devices/{id}", h.requireAPI(h.locOn(h.apiLocDeleteDevice)))
	mux.HandleFunc("GET /api/loc/places", h.requireAPI(h.locOn(h.apiLocPlaces)))
	mux.HandleFunc("POST /api/loc/places", h.requireAPI(h.locOn(h.apiLocCreatePlace)))
	mux.HandleFunc("GET /api/loc/places/{id}", h.requireAPI(h.locOn(h.apiLocPlace)))
	mux.HandleFunc("PATCH /api/loc/places/{id}", h.requireAPI(h.locOn(h.apiLocPatchPlace)))
	mux.HandleFunc("DELETE /api/loc/places/{id}", h.requireAPI(h.locOn(h.apiLocDeletePlace)))
	mux.HandleFunc("POST /api/loc/imports", h.requireAPI(h.locOn(h.apiLocUpload)))
	mux.HandleFunc("GET /api/loc/imports", h.requireAPI(h.locOn(h.apiLocImports)))
	mux.HandleFunc("GET /api/loc/imports/{id}", h.requireAPI(h.locOn(h.apiLocImport)))
	mux.HandleFunc("GET /api/loc/days/{date}", h.requireAPI(h.locOn(h.apiLocDay)))
	mux.HandleFunc("POST /api/loc/rebuild", h.requireAPI(h.locOn(h.apiLocRebuild)))
	mux.HandleFunc("DELETE /api/loc/data", h.requireAPI(h.locOn(h.apiLocDeleteData)))
	mux.HandleFunc("GET /api/loc/tiles/{z}/{x}/{y}", h.requireAPI(h.locOn(h.apiLocTile)))
	mux.HandleFunc("POST /api/loc/qr", h.requireAPI(h.locOn(h.apiLocQR)))
}

func (h *Hub) locOn(next func(http.ResponseWriter, *http.Request, *WebSession)) func(http.ResponseWriter, *http.Request, *WebSession) {
	return func(w http.ResponseWriter, r *http.Request, ws *WebSession) {
		if h.loc == nil {
			apiError(w, http.StatusNotFound, "the location history is disabled on this hub")
			return
		}
		next(w, r, ws)
	}
}

func locError(w http.ResponseWriter, err error) {
	var le location.Error
	var re records.Error
	switch {
	case errors.Is(err, location.ErrNotFound), errors.Is(err, records.ErrNotFound):
		apiError(w, http.StatusNotFound, "not found")
	case errors.As(err, &le), errors.As(err, &re):
		apiError(w, http.StatusBadRequest, err.Error())
	default:
		apiError(w, http.StatusInternalServerError, "internal error")
	}
}

// --- ingest

// deviceToken takes the token from Basic auth (the password), a Bearer header or ?token=.
func deviceToken(r *http.Request) string {
	if _, pw, ok := r.BasicAuth(); ok && pw != "" {
		return pw
	}
	if t, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok && strings.TrimSpace(t) != "" {
		return strings.TrimSpace(t)
	}
	return r.URL.Query().Get("token")
}

// ingestDevice authenticates a phone; it answers 503 while the feature is off (the
// apps keep their data on a 5xx) and 401 for a missing or wrong token.
func (h *Hub) ingestDevice(w http.ResponseWriter, r *http.Request) *location.Device {
	if h.loc == nil {
		apiError(w, http.StatusServiceUnavailable, "the location history is disabled on this hub")
		return nil
	}
	d, err := h.loc.store.DeviceByToken(deviceToken(r))
	if err != nil {
		if !errors.Is(err, location.ErrNotFound) {
			apiError(w, http.StatusServiceUnavailable, "try again later")
			return nil
		}
		time.Sleep(200 * time.Millisecond)
		w.Header().Set("WWW-Authenticate", `Basic realm="mado"`)
		apiError(w, http.StatusUnauthorized, "unauthorized")
		return nil
	}
	return d
}

func writeRaw(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	io.WriteString(w, body)
}

// handleOwnTracks is the OwnTracks HTTP endpoint. The app drops a message on any 4xx,
// so only a bad token is one; 2xx is answered with the empty command list.
func (h *Hub) handleOwnTracks(w http.ResponseWriter, r *http.Request) {
	d := h.ingestDevice(w, r)
	if d == nil {
		return
	}
	l := h.loc
	max := int64(l.cfg.MaxBodyKB) << 10
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, max))
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			_ = l.store.TouchDevice(d.ID, "a message larger than "+strconv.Itoa(l.cfg.MaxBodyKB)+" KiB was dropped")
			writeRaw(w, http.StatusOK, "[]")
			return
		}
		apiError(w, http.StatusServiceUnavailable, "try again")
		return
	}
	ot := location.ParseOwnTracks(body)
	if ot.Encrypted {
		_ = l.store.TouchDevice(d.ID, "payload encryption is on: mado cannot read encrypted messages; turn off the encryption key in the OwnTracks settings")
		apiError(w, http.StatusServiceUnavailable, "encrypted payloads are not supported; turn payload encryption off")
		return
	}
	res, err := l.store.InsertPoints(d.UserID, d.ID, d.ID, ot.Points, l.cfg.thin)
	if err != nil {
		h.log.Warn("owntracks insert", "device", d.ID, "err", err)
		apiError(w, http.StatusServiceUnavailable, "try again")
		return
	}
	for _, p := range ot.Waypoints {
		if l.store.PlaceNamed(d.UserID, p.Name) {
			continue
		}
		if err := l.store.SavePlace(d.UserID, &p); err == nil {
			h.relabel(d.UserID, p, location.Place{})
		}
	}
	msg := ""
	if ot.Malformed != "" {
		msg = "a message was ignored: " + ot.Malformed
	}
	_ = l.store.TouchDevice(d.ID, msg)
	h.pointsAdded(d.UserID, res.MinTS, res.MaxTS)
	writeRaw(w, http.StatusOK, "[]")
}

// handleOverland is the Overland endpoint; the app keeps a batch unless it gets
// exactly {"result":"ok"}.
func (h *Hub) handleOverland(w http.ResponseWriter, r *http.Request) {
	d := h.ingestDevice(w, r)
	if d == nil {
		return
	}
	l := h.loc
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, int64(l.cfg.MaxBodyKB)<<10))
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			_ = l.store.TouchDevice(d.ID, "a batch larger than "+strconv.Itoa(l.cfg.MaxBodyKB)+" KiB was refused; lower the batch size in Overland")
			apiError(w, http.StatusRequestEntityTooLarge, "the batch is too large")
			return
		}
		apiError(w, http.StatusServiceUnavailable, "try again")
		return
	}
	ol, err := location.ParseOverland(body)
	if err != nil {
		_ = l.store.TouchDevice(d.ID, err.Error())
		apiError(w, http.StatusBadRequest, err.Error())
		return
	}
	res, err := l.store.InsertPoints(d.UserID, d.ID, d.ID, ol.Points, l.cfg.thin)
	if err != nil {
		h.log.Warn("overland insert", "device", d.ID, "err", err)
		apiError(w, http.StatusServiceUnavailable, "try again")
		return
	}
	msg := ""
	if ol.Malformed != "" {
		msg = "a location was ignored: " + ol.Malformed
	}
	_ = l.store.TouchDevice(d.ID, msg)
	h.pointsAdded(d.UserID, res.MinTS, res.MaxTS)
	writeRaw(w, http.StatusOK, `{"result":"ok"}`)
}

// --- devices

type apiLocDevice struct {
	*location.Device
	Points      int   `json:"points"`
	LastPointTS int64 `json:"last_point_ts"`
}

func (h *Hub) deviceViews(user string, ds []*location.Device) []apiLocDevice {
	stats, _ := h.loc.store.Stats(user)
	by := map[string]location.StreamStats{}
	for _, s := range stats {
		by[s.Stream] = s
	}
	out := make([]apiLocDevice, 0, len(ds))
	for _, d := range ds {
		s := by[d.ID]
		out = append(out, apiLocDevice{Device: d, Points: s.Points, LastPointTS: s.LastTS})
	}
	return out
}

func (h *Hub) apiLocDevices(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	ds, err := h.loc.store.Devices(ws.User.Sub)
	if err != nil {
		locError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"devices": h.deviceViews(ws.User.Sub, ds)})
}

// ownTracksUser is the username put in the OwnTracks configuration; the hub ignores it.
func ownTracksUser(u User) string {
	s := u.Email
	if i := strings.IndexByte(s, '@'); i > 0 {
		s = s[:i]
	}
	if s == "" {
		s = u.Name
	}
	var b strings.Builder
	for _, c := range strings.ToLower(s) {
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.' {
			b.WriteRune(c)
		}
	}
	if b.Len() == 0 {
		return "user"
	}
	return b.String()
}

func deviceSlug(name string) string {
	var b strings.Builder
	for _, c := range strings.ToLower(name) {
		switch {
		case (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9'):
			b.WriteRune(c)
		case c == ' ' || c == '-' || c == '_':
			b.WriteByte('-')
		}
	}
	if s := strings.Trim(b.String(), "-"); s != "" {
		return s
	}
	return "phone"
}

func (h *Hub) apiLocCreateDevice(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	var in struct {
		Name string `json:"name"`
		Kind string `json:"kind"`
	}
	if !decodeBody(w, r, &in) {
		return
	}
	d, tok, err := h.loc.store.CreateDevice(ws.User.Sub, in.Name, in.Kind)
	if err != nil {
		locError(w, err)
		return
	}
	h.store.Audit(ws.User.Sub, "loc_device_create", d.ID+" "+d.Name)
	ot, ol := h.cfg.BaseURL+"/api/loc/owntracks", h.cfg.BaseURL+"/api/loc/overland"
	writeJSON(w, http.StatusCreated, map[string]any{"device": h.deviceViews(ws.User.Sub, []*location.Device{d})[0], "token": tok,
		"owntracks_url": ot, "overland_url": ol,
		"owntracks_config_link": location.OwnTracksConfigURL(ot, ownTracksUser(ws.User), tok, deviceSlug(d.Name)),
		"overland_setup_link":   location.OverlandSetupURL(ol, tok, deviceSlug(d.Name))})
}

func (h *Hub) writeDevice(w http.ResponseWriter, user, id string) {
	d, err := h.loc.store.Device(user, id)
	if err != nil {
		locError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, h.deviceViews(user, []*location.Device{d})[0])
}

func (h *Hub) apiLocRenameDevice(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	var in struct {
		Name string `json:"name"`
	}
	if !decodeBody(w, r, &in) {
		return
	}
	if err := h.loc.store.RenameDevice(ws.User.Sub, r.PathValue("id"), in.Name); err != nil {
		locError(w, err)
		return
	}
	h.writeDevice(w, ws.User.Sub, r.PathValue("id"))
}

func (h *Hub) apiLocRevokeDevice(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	id := r.PathValue("id")
	if err := h.loc.store.RevokeDevice(ws.User.Sub, id); err != nil {
		if errors.Is(err, location.ErrNotFound) {
			if _, e := h.loc.store.Device(ws.User.Sub, id); e == nil {
				apiError(w, http.StatusConflict, "the device is already revoked")
				return
			}
		}
		locError(w, err)
		return
	}
	h.store.Audit(ws.User.Sub, "loc_device_revoke", id)
	h.writeDevice(w, ws.User.Sub, id)
}

func (h *Hub) apiLocDeleteDevice(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	id := r.PathValue("id")
	if err := h.loc.store.DeleteDevice(ws.User.Sub, id); err != nil {
		locError(w, err)
		return
	}
	h.store.Audit(ws.User.Sub, "loc_device_delete", id)
	w.WriteHeader(http.StatusNoContent)
}

// --- places

// relabel re-snaps the stays and trips around a place's new and old position.
func (h *Hub) relabel(user string, p, old location.Place) int {
	l := h.loc
	l.work.Lock()
	defer l.work.Unlock()
	n := 0
	for _, q := range []location.Place{p, old} {
		if q.ID == 0 && q.Lat == 0 && q.Lon == 0 {
			continue
		}
		k, err := l.derive.Relabel(user, q.Lat, q.Lon, max(q.RadiusM, 100), max(p.ID, old.ID))
		if err != nil {
			h.log.Warn("location relabel", "user", user, "err", err)
		}
		n += k
	}
	return n
}

func placeID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		apiError(w, http.StatusNotFound, "not found")
		return 0, false
	}
	return id, true
}

func (h *Hub) apiLocPlaces(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	ps, err := h.loc.store.Places(ws.User.Sub)
	if err != nil {
		locError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"places": ps})
}

func (h *Hub) apiLocPlace(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	id, ok := placeID(w, r)
	if !ok {
		return
	}
	p, err := h.loc.store.Place(ws.User.Sub, id)
	if err != nil {
		locError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

type placeInput struct {
	Name          *string  `json:"name"`
	Lat           *float64 `json:"lat"`
	Lon           *float64 `json:"lon"`
	RadiusM       *float64 `json:"radius_m"`
	Kind          *string  `json:"kind"`
	GooglePlaceID *string  `json:"google_place_id"`
}

func (in placeInput) apply(p *location.Place) {
	if in.Name != nil {
		p.Name = *in.Name
	}
	if in.Lat != nil {
		p.Lat = *in.Lat
	}
	if in.Lon != nil {
		p.Lon = *in.Lon
	}
	if in.RadiusM != nil {
		p.RadiusM = *in.RadiusM
	}
	if in.Kind != nil {
		p.Kind = *in.Kind
	}
	if in.GooglePlaceID != nil {
		p.GooglePlaceID = *in.GooglePlaceID
	}
}

func (h *Hub) apiLocCreatePlace(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	var in placeInput
	if !decodeBody(w, r, &in) {
		return
	}
	if in.Lat == nil || in.Lon == nil {
		apiError(w, http.StatusBadRequest, "lat and lon are required")
		return
	}
	var p location.Place
	in.apply(&p)
	if err := h.loc.store.SavePlace(ws.User.Sub, &p); err != nil {
		locError(w, err)
		return
	}
	n := h.relabel(ws.User.Sub, p, location.Place{})
	writeJSON(w, http.StatusCreated, map[string]any{"place": p, "relabelled": n})
}

func (h *Hub) apiLocPatchPlace(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	id, ok := placeID(w, r)
	if !ok {
		return
	}
	var in placeInput
	if !decodeBody(w, r, &in) {
		return
	}
	old, err := h.loc.store.Place(ws.User.Sub, id)
	if err != nil {
		locError(w, err)
		return
	}
	p := old
	in.apply(&p)
	if err := h.loc.store.SavePlace(ws.User.Sub, &p); err != nil {
		locError(w, err)
		return
	}
	n := h.relabel(ws.User.Sub, p, old)
	writeJSON(w, http.StatusOK, map[string]any{"place": p, "relabelled": n})
}

func (h *Hub) apiLocDeletePlace(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	id, ok := placeID(w, r)
	if !ok {
		return
	}
	old, err := h.loc.store.Place(ws.User.Sub, id)
	if err != nil {
		locError(w, err)
		return
	}
	if err := h.loc.store.DeletePlace(ws.User.Sub, id); err != nil {
		locError(w, err)
		return
	}
	n := h.relabel(ws.User.Sub, location.Place{ID: id, Lat: old.Lat, Lon: old.Lon, RadiusM: old.RadiusM}, location.Place{})
	writeJSON(w, http.StatusOK, map[string]any{"deleted": id, "relabelled": n})
}

// --- imports

const maxImportFiles = 50

// apiLocUpload takes one or more files (multipart, any field name), spools each to
// disk while hashing it and queues the import; 202 with the import rows.
func (h *Hub) apiLocUpload(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	l := h.loc
	mr, err := r.MultipartReader()
	if err != nil {
		apiError(w, http.StatusBadRequest, "expected multipart/form-data with one or more files")
		return
	}
	limit := int64(l.cfg.MaxImportMB) << 20
	var out []*location.Import
	var jobs []importJob
	cleanup := func() {
		for _, j := range jobs {
			os.Remove(j.path)
		}
	}
	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			cleanup()
			apiError(w, http.StatusBadRequest, "the upload was cut off")
			return
		}
		if part.FileName() == "" {
			part.Close()
			continue
		}
		if len(jobs)+len(out) >= maxImportFiles {
			cleanup()
			apiError(w, http.StatusBadRequest, "at most "+strconv.Itoa(maxImportFiles)+" files per upload")
			return
		}
		f, err := os.CreateTemp(l.spool, "import-*")
		if err != nil {
			cleanup()
			apiError(w, http.StatusInternalServerError, "internal error")
			return
		}
		sum := sha256.New()
		n, err := io.Copy(io.MultiWriter(f, sum), io.LimitReader(part, limit+1))
		f.Close()
		part.Close()
		if err != nil || n > limit {
			os.Remove(f.Name())
			cleanup()
			if n > limit {
				apiError(w, http.StatusRequestEntityTooLarge, filepath.Base(part.FileName())+": larger than "+strconv.Itoa(l.cfg.MaxImportMB)+" MB")
				return
			}
			apiError(w, http.StatusBadRequest, "the upload was cut off")
			return
		}
		m := &location.Import{FileName: filepath.Base(part.FileName()), SHA256: hex.EncodeToString(sum.Sum(nil)), Size: n}
		if prev := l.store.DoneImportWithHash(ws.User.Sub, m.SHA256); prev != nil {
			m.State, m.Format, m.FinishedAt = location.ImportDuplicate, prev.Format, time.Now().UnixMilli()
			m.Error = "the same file was imported already (import " + strconv.FormatInt(prev.ID, 10) + ")"
			os.Remove(f.Name())
			out = append(out, m)
			continue
		}
		jobs = append(jobs, importJob{user: ws.User.Sub, path: f.Name(), imp: m})
	}
	if len(jobs)+len(out) == 0 {
		apiError(w, http.StatusBadRequest, "no file in the upload")
		return
	}
	for _, m := range out {
		if err := l.store.CreateImport(ws.User.Sub, m); err != nil {
			cleanup()
			locError(w, err)
			return
		}
	}
	for i, j := range jobs {
		if err := l.store.CreateImport(ws.User.Sub, j.imp); err != nil {
			jobs = jobs[i:]
			cleanup()
			locError(w, err)
			return
		}
	}
	for _, j := range jobs {
		snap := *j.imp // the import loop owns j.imp once queued
		select {
		case l.queue <- j:
		default:
			snap.State, snap.Error, snap.FinishedAt = location.ImportFailed, "too many imports are waiting; upload it again later", time.Now().UnixMilli()
			_ = l.store.SaveImport(ws.User.Sub, &snap)
			os.Remove(j.path)
		}
		out = append(out, &snap)
	}
	h.store.Audit(ws.User.Sub, "loc_import", strconv.Itoa(len(out))+" file(s)")
	writeJSON(w, http.StatusAccepted, map[string]any{"imports": out})
}

func (h *Hub) apiLocImports(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	ms, err := h.loc.store.Imports(ws.User.Sub)
	if err != nil {
		locError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"imports": ms})
}

func (h *Hub) apiLocImport(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	id, ok := placeID(w, r)
	if !ok {
		return
	}
	m, err := h.loc.store.Import(ws.User.Sub, id)
	if err != nil {
		locError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, m)
}

// --- days, status, rebuild, deletion

// dayBounds is [start, end) of a local date in the user's zone, in Unix ms.
func (h *Hub) dayBounds(user, date string) (int64, int64, *time.Location, error) {
	loc, err := records.LoadZone(h.userTZ(user))
	if err != nil {
		loc = time.UTC
	}
	d, err := time.Parse("2006-01-02", date)
	if err != nil {
		return 0, 0, nil, records.Error("date " + strconv.Quote(date) + ": YYYY-MM-DD")
	}
	a := time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, loc)
	return a.UnixMilli(), a.AddDate(0, 0, 1).UnixMilli(), loc, nil
}

type bbox struct {
	MinLat float64 `json:"min_lat"`
	MinLon float64 `json:"min_lon"`
	MaxLat float64 `json:"max_lat"`
	MaxLon float64 `json:"max_lon"`
}

func (b *bbox) add(lat, lon float64) {
	b.MinLat, b.MaxLat = math.Min(b.MinLat, lat), math.Max(b.MaxLat, lat)
	b.MinLon, b.MaxLon = math.Min(b.MinLon, lon), math.Max(b.MaxLon, lon)
}

func (h *Hub) apiLocDay(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	user, date := ws.User.Sub, r.PathValue("date")
	from, to, loc, err := h.dayBounds(user, date)
	if err != nil {
		locError(w, err)
		return
	}
	l := h.loc
	pts, err := l.store.Points(user, from, to)
	if err != nil {
		locError(w, err)
		return
	}
	path := make([]location.PathPoint, 0, len(pts))
	for _, p := range pts {
		if !math.IsNaN(p.Acc) && p.Acc > l.cfg.MaxAccuracyM {
			continue
		}
		if n := len(path); n > 0 && path[n-1].TS == p.TS {
			continue
		}
		path = append(path, location.PathPoint{Lat: p.Lat, Lon: p.Lon, TS: p.TS})
	}
	path = location.Simplify(path, 5, l.cfg.PathMaxPoints)
	rs, _, err := h.records.Find(user, records.Query{Types: []string{location.TypeStay, location.TypeTrip}, FromTS: from - 14*24*3600*1000,
		ToTS: to, Asc: true, Limit: 5000})
	if err != nil {
		locError(w, err)
		return
	}
	var stays, trips []*records.Record
	box := bbox{MinLat: 90, MinLon: 180, MaxLat: -90, MaxLon: -180}
	used := map[int64]bool{}
	for _, rec := range rs {
		if _, e := location.Span(rec); e < from {
			continue
		}
		var d map[string]any
		_ = json.Unmarshal(rec.Data, &d)
		for _, k := range []string{"place_id", "from_place_id", "to_place_id"} {
			if id, ok := d[k].(float64); ok {
				used[int64(id)] = true
			}
		}
		for _, k := range [][2]string{{"lat", "lon"}, {"start_lat", "start_lon"}, {"end_lat", "end_lon"}} {
			la, ok1 := d[k[0]].(float64)
			lo, ok2 := d[k[1]].(float64)
			if ok1 && ok2 {
				box.add(la, lo)
			}
		}
		if rec.Type == location.TypeStay {
			stays = append(stays, rec)
		} else {
			trips = append(trips, rec)
		}
	}
	coords := make([][3]any, 0, len(path))
	for _, p := range path {
		coords = append(coords, [3]any{p.Lat, p.Lon, p.TS})
		box.add(p.Lat, p.Lon)
	}
	var bb *bbox
	if box.MinLat <= box.MaxLat {
		bb = &box
	}
	places, _ := l.store.Places(user)
	inv := []location.Place{}
	for _, p := range places {
		if used[p.ID] || (bb != nil && p.Lat >= bb.MinLat && p.Lat <= bb.MaxLat && p.Lon >= bb.MinLon && p.Lon <= bb.MaxLon) {
			inv = append(inv, p)
		}
	}
	prev, next := h.locNeighbours(user, date, from, to, loc)
	writeJSON(w, http.StatusOK, map[string]any{"date": date, "timezone": loc.String(), "from": from, "to": to,
		"path": coords, "points": len(pts), "stays": h.recordViews(user, stays), "trips": h.recordViews(user, trips),
		"bbox": bb, "places": inv, "prev": prev, "next": next})
}

// locNeighbours are the nearest local dates before and after with points or stays and trips.
func (h *Hub) locNeighbours(user, date string, from, to int64, loc *time.Location) (string, string) {
	rp, rn, _ := h.records.Neighbours(user, date, []string{location.TypeStay, location.TypeTrip})
	if t := h.loc.store.PrevPointTS(user, from); t != 0 {
		if d := time.UnixMilli(t).In(loc).Format("2006-01-02"); d > rp {
			rp = d
		}
	}
	if t := h.loc.store.NextPointTS(user, to); t != 0 {
		if d := time.UnixMilli(t).In(loc).Format("2006-01-02"); rn == "" || d < rn {
			rn = d
		}
	}
	return rp, rn
}

func (h *Hub) apiLocStatus(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	user := ws.User.Sub
	l := h.loc
	stats, err := l.store.Stats(user)
	if err != nil {
		locError(w, err)
		return
	}
	total, first, last := 0, int64(0), int64(0)
	for _, s := range stats {
		total += s.Points
		if first == 0 || s.FirstTS < first {
			first = s.FirstTS
		}
		last = max(last, s.LastTS)
	}
	ds, _ := l.store.Devices(user)
	places, _ := l.store.Places(user)
	ims, _ := l.store.Imports(user)
	running := 0
	for _, m := range ims {
		if m.State == location.ImportQueued || m.State == location.ImportRunning {
			running++
		}
	}
	counts, _ := h.records.TypeCounts(user)
	writeJSON(w, http.StatusOK, map[string]any{"enabled": true, "timezone": h.userTZ(user), "points": total, "first_ts": first,
		"last_ts": last, "streams": stats, "devices": h.deviceViews(user, ds), "places": len(places), "imports_running": running,
		"stays": counts[location.TypeStay], "trips": counts[location.TypeTrip], "map": h.mapView()})
}

// dateRange reads {"from","to"} local dates (inclusive) into [start, end) ms.
func (h *Hub) dateRange(user, from, to string) (int64, int64, error) {
	a, _, _, err := h.dayBounds(user, from)
	if err != nil {
		return 0, 0, err
	}
	if to == "" {
		to = from
	}
	_, b, _, err := h.dayBounds(user, to)
	if err != nil {
		return 0, 0, err
	}
	if b <= a {
		return 0, 0, records.Error("to is before from")
	}
	return a, b, nil
}

func (h *Hub) apiLocRebuild(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	var in struct {
		From string `json:"from"`
		To   string `json:"to"`
	}
	if !decodeBody(w, r, &in) {
		return
	}
	a, b, err := h.dateRange(ws.User.Sub, in.From, in.To)
	if err != nil {
		locError(w, err)
		return
	}
	if b-a > 400*24*3600*1000 {
		apiError(w, http.StatusBadRequest, "at most 400 days per rebuild")
		return
	}
	l := h.loc
	l.work.Lock()
	st, err := l.derive.Rebuild(ws.User.Sub, h.userTZ(ws.User.Sub), a, b-1)
	l.work.Unlock()
	if err != nil {
		locError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"from": in.From, "to": cmpOr(in.To, in.From), "stats": st})
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// apiLocDeleteData is DELETE /api/loc/data?from=&to= (local dates) or ?all=1: points,
// stays and trips are removed for good; all=1 also removes places and import rows.
func (h *Hub) apiLocDeleteData(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	q := r.URL.Query()
	user := ws.User.Sub
	all := q.Get("all") == "1"
	var a, b int64
	switch {
	case all:
	case q.Get("from") != "":
		var err error
		if a, b, err = h.dateRange(user, q.Get("from"), q.Get("to")); err != nil {
			locError(w, err)
			return
		}
	default:
		apiError(w, http.StatusBadRequest, "from (and to) as YYYY-MM-DD, or all=1")
		return
	}
	l := h.loc
	l.work.Lock()
	defer l.work.Unlock()
	pts, recs, err := l.derive.DeleteRange(user, a, b)
	if err != nil {
		locError(w, err)
		return
	}
	out := map[string]any{"points": pts, "records": recs}
	if all {
		if err := l.store.DeletePlaces(user); err != nil {
			locError(w, err)
			return
		}
		if err := l.store.DeleteImports(user); err != nil {
			locError(w, err)
			return
		}
		out["places"], out["imports"] = true, true
	}
	l.mu.Lock()
	delete(l.pending, user)
	l.mu.Unlock()
	detail := "all"
	if !all {
		detail = q.Get("from") + ".." + cmpOr(q.Get("to"), q.Get("from"))
	}
	h.store.Audit(user, "loc_delete", detail)
	writeJSON(w, http.StatusOK, out)
}
