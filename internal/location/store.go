package location

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
	"unicode/utf8"
)

// Schema is the location part of the hub database (DESIGN §30.2). Points are keyed by
// (user, stream, ts) so a re-sent or re-imported fix is ignored; the stream is the
// device id for phones and "google" for every Google import.
const Schema = `
CREATE TABLE IF NOT EXISTS loc_devices(id TEXT PRIMARY KEY, user_id TEXT NOT NULL, name TEXT NOT NULL, kind TEXT NOT NULL,
  token_hash TEXT NOT NULL, created_at INTEGER NOT NULL, last_seen_at INTEGER NOT NULL DEFAULT 0,
  last_error TEXT NOT NULL DEFAULT '', last_error_at INTEGER NOT NULL DEFAULT 0, error_count INTEGER NOT NULL DEFAULT 0,
  revoked_at INTEGER NOT NULL DEFAULT 0);
CREATE INDEX IF NOT EXISTS loc_devices_user ON loc_devices(user_id);
CREATE TABLE IF NOT EXISTS loc_points(user_id TEXT NOT NULL, stream TEXT NOT NULL, ts INTEGER NOT NULL, device_id TEXT,
  lat REAL NOT NULL, lon REAL NOT NULL, acc_m REAL, alt_m REAL, speed_mps REAL, course_deg REAL, battery REAL,
  motion TEXT NOT NULL DEFAULT '', source TEXT NOT NULL, PRIMARY KEY(user_id, stream, ts)) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS loc_points_ts ON loc_points(user_id, ts);
CREATE TABLE IF NOT EXISTS places(id INTEGER PRIMARY KEY, user_id TEXT NOT NULL, name TEXT NOT NULL, lat REAL NOT NULL,
  lon REAL NOT NULL, radius_m REAL NOT NULL DEFAULT 100, kind TEXT NOT NULL DEFAULT 'other', google_place_id TEXT,
  created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS places_user ON places(user_id);
CREATE UNIQUE INDEX IF NOT EXISTS places_google ON places(user_id, google_place_id) WHERE google_place_id IS NOT NULL;
CREATE TABLE IF NOT EXISTS loc_imports(id INTEGER PRIMARY KEY, user_id TEXT NOT NULL, file_name TEXT NOT NULL,
  format TEXT NOT NULL DEFAULT '', sha256 TEXT NOT NULL DEFAULT '', size INTEGER NOT NULL DEFAULT 0,
  bytes_done INTEGER NOT NULL DEFAULT 0, state TEXT NOT NULL, points INTEGER NOT NULL DEFAULT 0,
  points_dropped INTEGER NOT NULL DEFAULT 0, visits INTEGER NOT NULL DEFAULT 0, activities INTEGER NOT NULL DEFAULT 0,
  skipped INTEGER NOT NULL DEFAULT 0, error TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL,
  started_at INTEGER NOT NULL DEFAULT 0, finished_at INTEGER NOT NULL DEFAULT 0);
CREATE INDEX IF NOT EXISTS loc_imports_user ON loc_imports(user_id);
`

// Migrate creates the location tables in the hub database.
func Migrate(db *sql.DB) error {
	_, err := db.Exec(Schema)
	return err
}

// GoogleStream is the stream of every Google import, so overlapping exports dedupe.
const GoogleStream = "google"

// Point sources.
const (
	SourceOwnTracks      = "owntracks"
	SourceOverland       = "overland"
	SourceGoogleIOS      = "google_ios"
	SourceGoogleAndroid  = "google_android"
	SourceGoogleRecords  = "google_records"
	SourceGoogleSemantic = "google_semantic"
)

// Device kinds.
var DeviceKinds = []string{"owntracks", "overland", "other"}

// Place kinds.
var PlaceKinds = []string{"home", "work", "gym", "other"}

// Error is a validation or lookup failure meant for the user as is.
type Error string

func (e Error) Error() string { return string(e) }

func errorf(format string, a ...any) Error { return Error(fmt.Sprintf(format, a...)) }

// ErrNotFound: no such row for this user.
var ErrNotFound = Error("not found")

// Store is the location view of the hub database. Every method is scoped to one user,
// except DeviceByToken, which finds the user.
type Store struct {
	DB  *sql.DB
	Now func() time.Time
}

func (s *Store) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// --- devices

// Device is a phone or app that posts points.
type Device struct {
	ID          string `json:"id"`
	UserID      string `json:"-"`
	Name        string `json:"name"`
	Kind        string `json:"kind"`
	CreatedAt   int64  `json:"created_at"`
	LastSeenAt  int64  `json:"last_seen_at"`
	LastError   string `json:"last_error"`
	LastErrorAt int64  `json:"last_error_at"`
	ErrorCount  int    `json:"error_count"`
	RevokedAt   int64  `json:"revoked_at"`
	tokenHash   string
}

const deviceCols = `id, user_id, name, kind, created_at, last_seen_at, last_error, last_error_at, error_count, revoked_at, token_hash`

func scanDevice(sc interface{ Scan(...any) error }) (*Device, error) {
	var d Device
	err := sc.Scan(&d.ID, &d.UserID, &d.Name, &d.Kind, &d.CreatedAt, &d.LastSeenAt, &d.LastError, &d.LastErrorAt, &d.ErrorCount,
		&d.RevokedAt, &d.tokenHash)
	return &d, err
}

func hashToken(t string) string {
	h := sha256.Sum256([]byte(t))
	return hex.EncodeToString(h[:])
}

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// tokenPrefix starts every device token; the device id follows, then the secret.
const tokenPrefix = "mloc_"

func checkDeviceName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > 64 {
		return "", Error("name: 1 to 64 characters")
	}
	return name, nil
}

// CreateDevice stores a device and returns it with its token, which is not kept.
func (s *Store) CreateDevice(user, name, kind string) (*Device, string, error) {
	name, err := checkDeviceName(name)
	if err != nil {
		return nil, "", err
	}
	if kind == "" {
		kind = "owntracks"
	}
	if !contains(DeviceKinds, kind) {
		return nil, "", errorf("kind: one of %s", strings.Join(DeviceKinds, ", "))
	}
	d := &Device{ID: randomHex(8), UserID: user, Name: name, Kind: kind, CreatedAt: s.now().UnixMilli()}
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return nil, "", err
	}
	tok := tokenPrefix + d.ID + "_" + base64.RawURLEncoding.EncodeToString(b)
	d.tokenHash = hashToken(tok)
	_, err = s.DB.Exec(`INSERT INTO loc_devices(id, user_id, name, kind, token_hash, created_at) VALUES(?,?,?,?,?,?)`,
		d.ID, user, d.Name, d.Kind, d.tokenHash, d.CreatedAt)
	if err != nil {
		return nil, "", err
	}
	return d, tok, nil
}

// DeviceByToken finds the live device of a token, comparing the hashes in constant time.
func (s *Store) DeviceByToken(tok string) (*Device, error) {
	rest, ok := strings.CutPrefix(tok, tokenPrefix)
	id, _, ok2 := strings.Cut(rest, "_")
	if !ok || !ok2 || len(id) != 16 {
		return nil, ErrNotFound
	}
	d, err := scanDevice(s.DB.QueryRow(`SELECT `+deviceCols+` FROM loc_devices WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	want, got := hashToken(tok), d.tokenHash
	if subtle.ConstantTimeCompare([]byte(want), []byte(got)) != 1 || d.RevokedAt != 0 {
		return nil, ErrNotFound
	}
	return d, nil
}

// Devices are the user's devices, oldest first.
func (s *Store) Devices(user string) ([]*Device, error) {
	rows, err := s.DB.Query(`SELECT `+deviceCols+` FROM loc_devices WHERE user_id=? ORDER BY created_at, id`, user)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Device{}
	for rows.Next() {
		d, err := scanDevice(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// Device is one of the user's devices.
func (s *Store) Device(user, id string) (*Device, error) {
	d, err := scanDevice(s.DB.QueryRow(`SELECT `+deviceCols+` FROM loc_devices WHERE id=? AND user_id=?`, id, user))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return d, err
}

func (s *Store) changed(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// RenameDevice changes a device's name.
func (s *Store) RenameDevice(user, id, name string) error {
	name, err := checkDeviceName(name)
	if err != nil {
		return err
	}
	return s.changed(s.DB.Exec(`UPDATE loc_devices SET name=? WHERE id=? AND user_id=?`, name, id, user))
}

// RevokeDevice makes the device's token invalid; its points stay.
func (s *Store) RevokeDevice(user, id string) error {
	return s.changed(s.DB.Exec(`UPDATE loc_devices SET revoked_at=? WHERE id=? AND user_id=? AND revoked_at=0`, s.now().UnixMilli(), id, user))
}

// DeleteDevice removes a device; its points stay, under the device's stream.
func (s *Store) DeleteDevice(user, id string) error {
	return s.changed(s.DB.Exec(`DELETE FROM loc_devices WHERE id=? AND user_id=?`, id, user))
}

// TouchDevice records a request of the device and, when msg is not empty, an error.
func (s *Store) TouchDevice(id, msg string) error {
	now := s.now().UnixMilli()
	if msg == "" {
		_, err := s.DB.Exec(`UPDATE loc_devices SET last_seen_at=? WHERE id=?`, now, id)
		return err
	}
	if len(msg) > 500 {
		msg = msg[:500]
	}
	_, err := s.DB.Exec(`UPDATE loc_devices SET last_seen_at=?, last_error=?, last_error_at=?, error_count=error_count+1 WHERE id=?`,
		now, msg, now, id)
	return err
}

// --- points

// Thinning drops a point that is both closer in time than MinInterval and closer in
// space than MinDistanceM to the previous kept point of its stream.
type Thinning struct {
	MinInterval  time.Duration
	MinDistanceM float64
}

// Insert is the outcome of InsertPoints.
type Insert struct {
	Added, Dropped int
	MinTS, MaxTS   int64 // of the added points; 0 when none
}

func nullable(x float64) any {
	if known(x) {
		return x
	}
	return nil
}

// InsertPoints thins and stores points of one stream; deviceID may be "" (imports).
// Points with invalid coordinates or times count as dropped.
func (s *Store) InsertPoints(user, deviceID, stream string, pts []Point, th Thinning) (Insert, error) {
	var res Insert
	if len(pts) == 0 {
		return res, nil
	}
	sorted := make([]Point, len(pts))
	copy(sorted, pts)
	sortPoints(sorted)
	tx, err := s.DB.Begin()
	if err != nil {
		return res, err
	}
	defer tx.Rollback()
	prev, err := tx.Prepare(`SELECT ts, lat, lon FROM loc_points WHERE user_id=? AND stream=? AND ts<=? ORDER BY ts DESC LIMIT 1`)
	if err != nil {
		return res, err
	}
	defer prev.Close()
	ins, err := tx.Prepare(`INSERT OR IGNORE INTO loc_points(user_id, stream, ts, device_id, lat, lon, acc_m, alt_m, speed_mps,
		course_deg, battery, motion, source) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		return res, err
	}
	defer ins.Close()
	var dev any
	if deviceID != "" {
		dev = deviceID
	}
	minInt := th.MinInterval.Milliseconds()
	for _, p := range sorted {
		if !ValidLatLon(p.Lat, p.Lon) || p.TS <= 0 {
			res.Dropped++
			continue
		}
		var pts int64
		var plat, plon float64
		err := prev.QueryRow(user, stream, p.TS).Scan(&pts, &plat, &plon)
		if err == nil {
			if p.TS == pts || (p.TS-pts < minInt && Distance(plat, plon, p.Lat, p.Lon) < th.MinDistanceM) {
				res.Dropped++
				continue
			}
		} else if !errors.Is(err, sql.ErrNoRows) {
			return res, err
		}
		r, err := ins.Exec(user, stream, p.TS, dev, p.Lat, p.Lon, nullable(p.Acc), nullable(p.Alt), nullable(p.Speed),
			nullable(p.Course), nullable(p.Battery), p.Motion, p.Source)
		if err != nil {
			return res, err
		}
		if n, _ := r.RowsAffected(); n == 0 {
			res.Dropped++
			continue
		}
		res.Added++
		if res.MinTS == 0 || p.TS < res.MinTS {
			res.MinTS = p.TS
		}
		res.MaxTS = max(res.MaxTS, p.TS)
	}
	return res, tx.Commit()
}

// Points are the user's points with from <= ts < to, by time, of every stream.
func (s *Store) Points(user string, from, to int64) ([]Point, error) {
	rows, err := s.DB.Query(`SELECT ts, lat, lon, acc_m, alt_m, speed_mps, course_deg, battery, motion, source FROM loc_points
		WHERE user_id=? AND ts>=? AND ts<? ORDER BY ts`, user, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Point
	for rows.Next() {
		var p Point
		var acc, alt, sp, co, bat sql.NullFloat64
		if err := rows.Scan(&p.TS, &p.Lat, &p.Lon, &acc, &alt, &sp, &co, &bat, &p.Motion, &p.Source); err != nil {
			return nil, err
		}
		p.Acc, p.Alt, p.Speed, p.Course, p.Battery = nf(acc), nf(alt), nf(sp), nf(co), nf(bat)
		out = append(out, p)
	}
	return out, rows.Err()
}

func nf(x sql.NullFloat64) float64 {
	if x.Valid {
		return x.Float64
	}
	return math.NaN()
}

// PrevPointTS and NextPointTS are the times of the nearest points before from and at
// or after to; 0 when none.
func (s *Store) PrevPointTS(user string, from int64) int64 {
	var t sql.NullInt64
	_ = s.DB.QueryRow(`SELECT MAX(ts) FROM loc_points WHERE user_id=? AND ts<?`, user, from).Scan(&t)
	return t.Int64
}

func (s *Store) NextPointTS(user string, to int64) int64 {
	var t sql.NullInt64
	_ = s.DB.QueryRow(`SELECT MIN(ts) FROM loc_points WHERE user_id=? AND ts>=?`, user, to).Scan(&t)
	return t.Int64
}

// StreamStats are the point counts and times of one stream.
type StreamStats struct {
	Stream  string `json:"stream"`
	Points  int    `json:"points"`
	FirstTS int64  `json:"first_ts"`
	LastTS  int64  `json:"last_ts"`
}

// Stats are the user's point counts per stream.
func (s *Store) Stats(user string) ([]StreamStats, error) {
	rows, err := s.DB.Query(`SELECT stream, COUNT(*), MIN(ts), MAX(ts) FROM loc_points WHERE user_id=? GROUP BY stream ORDER BY stream`, user)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []StreamStats{}
	for rows.Next() {
		var st StreamStats
		if err := rows.Scan(&st.Stream, &st.Points, &st.FirstTS, &st.LastTS); err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, rows.Err()
}

// DeletePoints removes the user's points with from <= ts < to (0 = open).
func (s *Store) DeletePoints(user string, from, to int64) (int, error) {
	if to == 0 {
		to = math.MaxInt64
	}
	res, err := s.DB.Exec(`DELETE FROM loc_points WHERE user_id=? AND ts>=? AND ts<?`, user, from, to)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// --- places

const placeCols = `id, name, lat, lon, radius_m, kind, COALESCE(google_place_id, ''), created_at, updated_at`

func scanPlace(sc interface{ Scan(...any) error }) (Place, error) {
	var p Place
	err := sc.Scan(&p.ID, &p.Name, &p.Lat, &p.Lon, &p.RadiusM, &p.Kind, &p.GooglePlaceID, &p.CreatedAt, &p.UpdatedAt)
	return p, err
}

// Places are the user's places by name.
func (s *Store) Places(user string) ([]Place, error) {
	rows, err := s.DB.Query(`SELECT `+placeCols+` FROM places WHERE user_id=? ORDER BY name, id`, user)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Place{}
	for rows.Next() {
		p, err := scanPlace(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// Place is one of the user's places.
func (s *Store) Place(user string, id int64) (Place, error) {
	p, err := scanPlace(s.DB.QueryRow(`SELECT `+placeCols+` FROM places WHERE id=? AND user_id=?`, id, user))
	if errors.Is(err, sql.ErrNoRows) {
		return p, ErrNotFound
	}
	return p, err
}

// PlaceByGoogleID is the user's place with that Google place id.
func (s *Store) PlaceByGoogleID(user, gid string) (Place, error) {
	p, err := scanPlace(s.DB.QueryRow(`SELECT `+placeCols+` FROM places WHERE user_id=? AND google_place_id=?`, user, gid))
	if errors.Is(err, sql.ErrNoRows) {
		return p, ErrNotFound
	}
	return p, err
}

// PlaceNamed reports whether the user has a place of that name (case-insensitive).
func (s *Store) PlaceNamed(user, name string) bool {
	var n int
	_ = s.DB.QueryRow(`SELECT COUNT(*) FROM places WHERE user_id=? AND name=? COLLATE NOCASE`, user, strings.TrimSpace(name)).Scan(&n)
	return n > 0
}

// CheckPlace validates a place and fills in the defaults.
func CheckPlace(p *Place) error {
	p.Name = strings.TrimSpace(p.Name)
	if p.Name == "" || utf8.RuneCountInString(p.Name) > 100 {
		return Error("name: 1 to 100 characters")
	}
	if !ValidLatLon(p.Lat, p.Lon) {
		return Error("lat, lon: degrees in range (lat -90..90, lon -180..180)")
	}
	if p.RadiusM == 0 {
		p.RadiusM = 100
	}
	if !known(p.RadiusM) || p.RadiusM < 10 || p.RadiusM > 5000 {
		return Error("radius_m: 10 to 5000")
	}
	if p.Kind == "" {
		p.Kind = "other"
	}
	if !contains(PlaceKinds, p.Kind) {
		return errorf("kind: one of %s", strings.Join(PlaceKinds, ", "))
	}
	if len(p.GooglePlaceID) > 200 {
		return Error("google_place_id: at most 200 characters")
	}
	return nil
}

func nullStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// SavePlace creates (ID 0) or replaces a place.
func (s *Store) SavePlace(user string, p *Place) error {
	if err := CheckPlace(p); err != nil {
		return err
	}
	now := s.now().UnixMilli()
	p.UpdatedAt = now
	if p.ID == 0 {
		p.CreatedAt = now
		res, err := s.DB.Exec(`INSERT INTO places(user_id, name, lat, lon, radius_m, kind, google_place_id, created_at, updated_at)
			VALUES(?,?,?,?,?,?,?,?,?)`, user, p.Name, p.Lat, p.Lon, p.RadiusM, p.Kind, nullStr(p.GooglePlaceID), now, now)
		if err != nil {
			if strings.Contains(err.Error(), "UNIQUE") {
				return Error("google_place_id: another place has it")
			}
			return err
		}
		p.ID, _ = res.LastInsertId()
		return nil
	}
	err := s.changed(s.DB.Exec(`UPDATE places SET name=?, lat=?, lon=?, radius_m=?, kind=?, google_place_id=?, updated_at=?
		WHERE id=? AND user_id=?`, p.Name, p.Lat, p.Lon, p.RadiusM, p.Kind, nullStr(p.GooglePlaceID), now, p.ID, user))
	if err != nil && strings.Contains(err.Error(), "UNIQUE") {
		return Error("google_place_id: another place has it")
	}
	return err
}

// DeletePlace removes a place.
func (s *Store) DeletePlace(user string, id int64) error {
	return s.changed(s.DB.Exec(`DELETE FROM places WHERE id=? AND user_id=?`, id, user))
}

// DeletePlaces removes every place of the user.
func (s *Store) DeletePlaces(user string) error {
	_, err := s.DB.Exec(`DELETE FROM places WHERE user_id=?`, user)
	return err
}

// --- imports

// Import states.
const (
	ImportQueued    = "queued"
	ImportRunning   = "running"
	ImportDone      = "done"
	ImportFailed    = "failed"
	ImportDuplicate = "duplicate"
)

// Import is one uploaded Google Timeline file.
type Import struct {
	ID            int64  `json:"id"`
	FileName      string `json:"file_name"`
	Format        string `json:"format"`
	SHA256        string `json:"sha256"`
	Size          int64  `json:"size"`
	BytesDone     int64  `json:"bytes_done"`
	State         string `json:"state"`
	Points        int    `json:"points"`
	PointsDropped int    `json:"points_dropped"`
	Visits        int    `json:"visits"`
	Activities    int    `json:"activities"`
	Skipped       int    `json:"skipped"`
	Error         string `json:"error"`
	CreatedAt     int64  `json:"created_at"`
	StartedAt     int64  `json:"started_at"`
	FinishedAt    int64  `json:"finished_at"`
}

const importCols = `id, file_name, format, sha256, size, bytes_done, state, points, points_dropped, visits, activities, skipped,
  error, created_at, started_at, finished_at`

func scanImport(sc interface{ Scan(...any) error }) (*Import, error) {
	var m Import
	err := sc.Scan(&m.ID, &m.FileName, &m.Format, &m.SHA256, &m.Size, &m.BytesDone, &m.State, &m.Points, &m.PointsDropped,
		&m.Visits, &m.Activities, &m.Skipped, &m.Error, &m.CreatedAt, &m.StartedAt, &m.FinishedAt)
	return &m, err
}

// CreateImport stores a queued import.
func (s *Store) CreateImport(user string, m *Import) error {
	m.CreatedAt = s.now().UnixMilli()
	if m.State == "" {
		m.State = ImportQueued
	}
	res, err := s.DB.Exec(`INSERT INTO loc_imports(user_id, file_name, format, sha256, size, state, error, created_at, finished_at)
		VALUES(?,?,?,?,?,?,?,?,?)`, user, m.FileName, m.Format, m.SHA256, m.Size, m.State, m.Error, m.CreatedAt, m.FinishedAt)
	if err != nil {
		return err
	}
	m.ID, _ = res.LastInsertId()
	return nil
}

// SaveImport writes an import's progress.
func (s *Store) SaveImport(user string, m *Import) error {
	_, err := s.DB.Exec(`UPDATE loc_imports SET format=?, bytes_done=?, state=?, points=?, points_dropped=?, visits=?, activities=?,
		skipped=?, error=?, started_at=?, finished_at=? WHERE id=? AND user_id=?`, m.Format, m.BytesDone, m.State, m.Points,
		m.PointsDropped, m.Visits, m.Activities, m.Skipped, m.Error, m.StartedAt, m.FinishedAt, m.ID, user)
	return err
}

// Imports are the user's imports, newest first.
func (s *Store) Imports(user string) ([]*Import, error) {
	rows, err := s.DB.Query(`SELECT `+importCols+` FROM loc_imports WHERE user_id=? ORDER BY id DESC LIMIT 500`, user)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Import{}
	for rows.Next() {
		m, err := scanImport(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// Import is one of the user's imports.
func (s *Store) Import(user string, id int64) (*Import, error) {
	m, err := scanImport(s.DB.QueryRow(`SELECT `+importCols+` FROM loc_imports WHERE id=? AND user_id=?`, id, user))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return m, err
}

// DoneImportWithHash is a finished import of the same content, or nil.
func (s *Store) DoneImportWithHash(user, sum string) *Import {
	m, err := scanImport(s.DB.QueryRow(`SELECT `+importCols+` FROM loc_imports WHERE user_id=? AND sha256=? AND state=?
		ORDER BY id DESC LIMIT 1`, user, sum, ImportDone))
	if err != nil {
		return nil
	}
	return m
}

// FailUnfinishedImports marks imports a hub restart interrupted.
func (s *Store) FailUnfinishedImports() error {
	_, err := s.DB.Exec(`UPDATE loc_imports SET state=?, error=?, finished_at=? WHERE state IN (?,?)`, ImportFailed,
		"interrupted by a hub restart; upload the file again", s.now().UnixMilli(), ImportQueued, ImportRunning)
	return err
}

// DeleteImports removes the user's import rows.
func (s *Store) DeleteImports(user string) error {
	_, err := s.DB.Exec(`DELETE FROM loc_imports WHERE user_id=?`, user)
	return err
}

func contains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}
