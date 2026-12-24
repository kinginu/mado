package browser

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/jpeg"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/kinginu/mado/internal/browser/cdp"
	"github.com/kinginu/mado/internal/proto"
)

// Screencast streams the pinned tab as JPEG frames (Page.startScreencast), acking
// each frame only after onFrame returns, so the browser paces itself to the link
// (DESIGN §36.10). Owned by the cdp-view track.
type Screencast interface {
	// Start begins casting; onFrame gets each frame and its metadata. Calling Start
	// again changes the options.
	Start(ctx context.Context, opt CastOptions, onFrame func(h proto.MediaHeader, jpeg []byte)) error
	// Stop ends casting; frames in flight are dropped.
	Stop(ctx context.Context) error
}

// CastOptions are Page.startScreencast's parameters, adapted by the caller. The size
// and quality are the ceiling: the cast starts lower and steps up while the link
// keeps up (DESIGN §36.25).
type CastOptions struct {
	MaxWidth, MaxHeight int
	Quality             int // JPEG 1..100
	EveryNthFrame       int
	MaxFPS              int // frames per second at most (0 = CastFPS)
	MaxBytesPerSec      int // the frames' bytes per second at most (0 = CastKiBPerSec KiB)
}

// Cast defaults (DESIGN §36.11, §36.25) and bounds.
const (
	CastQuality   = 60
	CastMaxWidth  = 1280
	CastMaxHeight = 800
	castMinQ      = 20
	// CastFPS and CastKiBPerSec are the per-session caps for a slow link.
	CastFPS       = 10
	CastKiBPerSec = 64
	// castMinFPS: below this frame rate under the byte cap the cast steps down;
	// castUpRoom: it steps up only while the cap leaves this multiple of MaxFPS (a level
	// up roughly doubles a frame's bytes).
	castMinFPS = 4
	castUpRoom = 2
	// castStart is the ladder level a cast starts at: 640 px wide, quality 40 for the
	// default ceiling.
	castStart = 2
)

func (o CastOptions) normalized() CastOptions {
	if o.Quality <= 0 || o.Quality > 100 {
		o.Quality = CastQuality
	}
	if o.MaxWidth <= 0 || o.MaxWidth > 4096 {
		o.MaxWidth = CastMaxWidth
	}
	if o.MaxHeight <= 0 || o.MaxHeight > 4096 {
		o.MaxHeight = CastMaxHeight
	}
	o.MaxWidth, o.MaxHeight = max(o.MaxWidth, 160), max(o.MaxHeight, 120)
	if o.EveryNthFrame <= 0 || o.EveryNthFrame > 10 {
		o.EveryNthFrame = 1
	}
	if o.MaxFPS <= 0 || o.MaxFPS > 60 {
		o.MaxFPS = CastFPS
	}
	if o.MaxBytesPerSec <= 0 {
		o.MaxBytesPerSec = CastKiBPerSec << 10
	}
	return o
}

// castLevel is one step of the adaptive ladder: a share of the asked quality and of
// the asked size.
type castLevel struct{ q, scale float64 }

var castLadder = []castLevel{{1, 1}, {0.85, 0.75}, {0.67, 0.5}, {0.5, 0.5}, {0.4, 0.375}}

// Adapt tunes the adaptive quality: the time onFrame takes (the sender's write, as
// the worker waits for its slot) is smoothed; above Slow the cast steps down at most
// every DownAfter, below Fast for UpAfter it steps up again.
type Adapt struct {
	Slow, Fast         time.Duration
	DownAfter, UpAfter time.Duration
}

// DefaultAdapt is used when Cast.Adapt is zero.
var DefaultAdapt = Adapt{Slow: 150 * time.Millisecond, Fast: 40 * time.Millisecond, DownAfter: time.Second, UpAfter: 4 * time.Second}

// DefaultKeepAlive is how long a static page goes without a frame before the cast
// sends an empty one (payload of 0 bytes, Seq of the last frame): the panel tells
// "still" from "stalled" by it.
const DefaultKeepAlive = 2 * time.Second

// MaskMode is what the person's frames show while the mask is on. The model never
// gets the screencast; ModelCapture guards what it can get.
type MaskMode int

const (
	MaskNone  MaskMode = iota // frames pass unchanged (the design's choice during a fill)
	MaskBlank                 // a grey frame of the same viewport
)

// CastStats are a cast's counters.
type CastStats struct {
	Frames, KeepAlives, Bytes int64
	Level                     int
	Quality, MaxWidth         int
	EWMA                      time.Duration
}

// Cast is the Screencast over CDP.
type Cast struct {
	conn cdp.Conn
	// Adapt overrides DefaultAdapt and KeepAlive DefaultKeepAlive (tests); set them
	// before Start.
	Adapt     Adapt
	KeepAlive time.Duration

	emit sync.Mutex // serialises onFrame: frames, keep-alives and refreshes

	mu      sync.Mutex
	tab     Tab
	sid     string
	on      bool
	gen     int64 // restarts; frames of an older start are acked and dropped
	opt     CastOptions
	sentAt  time.Time // the last frame delivered (the frame-rate cap)
	capFPS  float64   // the frame rate the byte-rate cap allows at the last frame's size (0 = no cap)
	level   int
	changed time.Time
	ewma    time.Duration
	onFrame func(proto.MediaHeader, []byte)
	seq     int64
	last    proto.MediaHeader
	lastJPG []byte
	lastAt  time.Time
	url     string
	dpr     float64
	mask    MaskMode
	unsub   []func()
	stopKA  chan struct{}

	frames, keepAlives, bytes atomic.Int64
}

// NewScreencast builds the screencast for the tab.
func NewScreencast(conn cdp.Conn, tab Tab) Screencast { return NewCast(conn, tab) }

// NewCast is NewScreencast with the concrete type (SetTab, Refresh, SetMask, Stats).
func NewCast(conn cdp.Conn, tab Tab) *Cast { return &Cast{conn: conn, tab: tab} }

func (c *Cast) adapt() Adapt {
	if c.Adapt.Slow > 0 {
		return c.Adapt
	}
	return DefaultAdapt
}

// Start implements Screencast. A second Start applies new options and restarts the
// adaptation from the starting level.
func (c *Cast) Start(ctx context.Context, opt CastOptions, onFrame func(proto.MediaHeader, []byte)) error {
	sid, err := c.conn.Attach(ctx, c.tabID())
	if err != nil {
		return err
	}
	c.mu.Lock()
	first := !c.on
	c.on, c.sid, c.opt, c.onFrame, c.level = true, sid, opt.normalized(), onFrame, castStart
	c.changed, c.ewma = time.Now(), 0
	if first {
		c.subscribe()
		c.stopKA = make(chan struct{})
		ka := c.KeepAlive
		if ka <= 0 {
			ka = DefaultKeepAlive
		}
		go c.keepAlive(c.stopKA, ka)
	}
	c.mu.Unlock()
	c.refreshPage(ctx, sid)
	return c.restart(ctx)
}

func (c *Cast) tabID() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.tab.ID
}

// subscribe listens to frames (a queue of 2: Chromium sends the next only after an
// ack, so more never wait) and to the tab's URL and title. Called with c.mu held.
func (c *Cast) subscribe() {
	onFrame := func(sid string, p json.RawMessage) { c.frame(sid, p) }
	if cl, ok := c.conn.(*cdp.Client); ok {
		c.unsub = append(c.unsub, cl.SubscribeQueue("Page.screencastFrame", 2, nil, onFrame))
	} else {
		c.unsub = append(c.unsub, c.conn.Subscribe("Page.screencastFrame", onFrame))
	}
	c.unsub = append(c.unsub, c.conn.Subscribe("Target.targetInfoChanged", func(_ string, p json.RawMessage) {
		var v struct {
			TargetInfo cdp.TargetInfo `json:"targetInfo"`
		}
		if json.Unmarshal(p, &v) == nil {
			c.mu.Lock()
			if v.TargetInfo.TargetID == c.tab.ID {
				c.url = v.TargetInfo.URL
			}
			c.mu.Unlock()
		}
	}))
	c.unsub = append(c.unsub, c.conn.Subscribe("Page.frameNavigated", func(sid string, p json.RawMessage) {
		var v struct {
			Frame struct {
				ParentID string `json:"parentId"`
				URL      string `json:"url"`
			} `json:"frame"`
		}
		if json.Unmarshal(p, &v) != nil || v.Frame.ParentID != "" {
			return
		}
		c.mu.Lock()
		mine := sid == c.sid
		if mine {
			c.url = v.Frame.URL
		}
		c.mu.Unlock()
		if mine {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			c.refreshPage(ctx, sid)
			cancel()
		}
	}))
}

// refreshPage reads the tab's URL and devicePixelRatio.
func (c *Cast) refreshPage(ctx context.Context, sid string) {
	var v struct {
		URL string  `json:"url"`
		DPR float64 `json:"dpr"`
	}
	if cdp.Evaluate(ctx, c.conn, sid, `({url: location.href, dpr: window.devicePixelRatio})`, &v) == nil {
		c.mu.Lock()
		if sid == c.sid {
			c.url, c.dpr = v.URL, v.DPR
		}
		c.mu.Unlock()
	}
}

// restart (re)starts Page.startScreencast with the current level.
func (c *Cast) restart(ctx context.Context) error {
	c.mu.Lock()
	if !c.on {
		c.mu.Unlock()
		return nil
	}
	c.gen++
	sid, q, w, h, n := c.sid, c.opt.Quality, c.opt.MaxWidth, c.opt.MaxHeight, c.opt.EveryNthFrame
	lv := castLadder[c.level]
	c.mu.Unlock()
	q = max(int(float64(q)*lv.q), castMinQ)
	w, h = int(float64(w)*lv.scale), int(float64(h)*lv.scale)
	_ = c.conn.Call(ctx, sid, "Page.stopScreencast", nil, nil)
	if err := c.conn.Call(ctx, sid, "Page.enable", nil, nil); err != nil {
		return err
	}
	return c.conn.Call(ctx, sid, "Page.startScreencast", map[string]any{"format": "jpeg", "quality": q,
		"maxWidth": w, "maxHeight": h, "everyNthFrame": n}, nil)
}

type frameMeta struct {
	OffsetTop       float64 `json:"offsetTop"`
	PageScaleFactor float64 `json:"pageScaleFactor"`
	DeviceWidth     float64 `json:"deviceWidth"`
	DeviceHeight    float64 `json:"deviceHeight"`
	ScrollOffsetX   float64 `json:"scrollOffsetX"`
	ScrollOffsetY   float64 `json:"scrollOffsetY"`
	Timestamp       float64 `json:"timestamp"`
}

// frame handles one Page.screencastFrame: hand it on, then ack it.
func (c *Cast) frame(sid string, p json.RawMessage) {
	var v struct {
		Data      string    `json:"data"`
		Metadata  frameMeta `json:"metadata"`
		SessionID int64     `json:"sessionId"`
	}
	if json.Unmarshal(p, &v) != nil {
		return
	}
	c.mu.Lock()
	mine, on, gen := sid == c.sid, c.on, c.gen
	c.mu.Unlock()
	ack := func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = c.conn.Call(ctx, sid, "Page.screencastFrameAck", map[string]any{"sessionId": v.SessionID}, nil)
		cancel()
	}
	if !mine || !on {
		ack()
		return
	}
	jpg, err := base64.StdEncoding.DecodeString(v.Data)
	if err != nil {
		ack()
		return
	}
	m := v.Metadata
	h := proto.MediaHeader{DeviceWidth: m.DeviceWidth, DeviceHeight: m.DeviceHeight, OffsetTop: m.OffsetTop,
		PageScale: m.PageScaleFactor, ScrollX: m.ScrollOffsetX, ScrollY: m.ScrollOffsetY, TS: time.Now().UnixMilli()}
	if m.Timestamp > 0 {
		h.TS = int64(m.Timestamp * 1000)
	}
	if cfg, err := jpeg.DecodeConfig(bytes.NewReader(jpg)); err == nil {
		h.Width, h.Height = cfg.Width, cfg.Height
	}
	took, sent := c.deliver(gen, h, jpg, false)
	if sent {
		c.pace(len(jpg))
	}
	ack()
	if sent {
		c.observe(took)
	}
}

// pace holds the ack until the frame-rate and byte-rate caps allow the next frame:
// on a slow link the cast keeps its size and sends fewer frames (the adaptation,
// which sees only the write time, steps down when the link itself is slow).
func (c *Cast) pace(n int) {
	c.mu.Lock()
	gap := time.Second / time.Duration(max(c.opt.MaxFPS, 1))
	c.capFPS = 0
	if r := c.opt.MaxBytesPerSec; r > 0 && n > 0 {
		bytesGap := time.Duration(float64(n) / float64(r) * float64(time.Second))
		c.capFPS = float64(r) / float64(n)
		gap = max(gap, bytesGap)
	}
	wait := time.Until(c.sentAt.Add(gap))
	c.mu.Unlock()
	if wait > 0 {
		time.Sleep(wait)
	}
	c.mu.Lock()
	c.sentAt = time.Now()
	c.mu.Unlock()
}

// Same reports whether the cast runs with these options (a second viewer asks again).
func (c *Cast) Same(opt CastOptions) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.on && c.opt == opt.normalized()
}

// deliver numbers and hands one frame to onFrame under the emit lock; it returns how
// long onFrame took and whether it ran.
func (c *Cast) deliver(gen int64, h proto.MediaHeader, jpg []byte, keepAlive bool) (time.Duration, bool) {
	c.emit.Lock()
	defer c.emit.Unlock()
	c.mu.Lock()
	if !c.on || (gen >= 0 && gen != c.gen) {
		c.mu.Unlock()
		return 0, false
	}
	fn := c.onFrame
	h.DPR, h.URL = c.dpr, capURL(c.url)
	if !keepAlive {
		c.seq++
		c.last, c.lastJPG = h, jpg
	}
	h.Seq = c.seq
	c.lastAt = time.Now()
	out := jpg
	if c.mask == MaskBlank && len(jpg) > 0 {
		out = blankJPEG()
		h.Width, h.Height = blankSide, blankSide
	}
	c.mu.Unlock()
	start := time.Now()
	fn(h, out)
	if keepAlive {
		c.keepAlives.Add(1)
	} else {
		c.frames.Add(1)
		c.bytes.Add(int64(len(out)))
	}
	return time.Since(start), true
}

// maxURLJSON bounds the URL's size in the header after JSON escaping, which keeps the
// whole header under proto.MaxMediaHeader whatever the other fields hold.
const maxURLJSON = 512

// capURL is the page's URL as valid UTF-8, cut at a rune so that its JSON encoding
// (where "&" takes six bytes) stays within maxURLJSON.
func capURL(u string) string {
	u = strings.ToValidUTF8(u, "")
	n := 2 // the quotes
	for i, r := range u {
		n += jsonRuneLen(r)
		if n > maxURLJSON {
			return u[:i]
		}
	}
	return u
}

// jsonRuneLen is the bytes encoding/json writes for r inside a string.
func jsonRuneLen(r rune) int {
	switch {
	case r == '"' || r == '\\' || r == '\n' || r == '\r' || r == '\t' || r == '\b' || r == '\f':
		return 2
	case r < 0x20 || r == '<' || r == '>' || r == '&' || r == 0x2028 || r == 0x2029:
		return 6
	}
	return utf8.RuneLen(r)
}

// observe feeds one delivery time to the adaptation and changes the level when due.
func (c *Cast) observe(took time.Duration) {
	a := c.adapt()
	c.mu.Lock()
	if c.ewma == 0 {
		c.ewma = took
	} else {
		c.ewma = (c.ewma*7 + took*3) / 10
	}
	since := time.Since(c.changed)
	next := c.level
	// The byte-rate cap: frames so large that it allows fewer than castMinFPS step
	// down, though not below the starting size (text stays legible; the frame rate
	// gives); frames it would hold back at the level above do not step up.
	capped := c.capFPS > 0 && c.capFPS < castMinFPS
	roomy := c.capFPS == 0 || c.capFPS >= float64(c.opt.MaxFPS)*castUpRoom
	switch {
	case (c.ewma > a.Slow || capped && c.level < castStart) && since >= a.DownAfter && c.level < len(castLadder)-1:
		next++
	case c.ewma < a.Fast && roomy && since >= a.UpAfter && c.level > 0:
		next--
	}
	changed := next != c.level
	if changed {
		c.level, c.changed = next, time.Now()
		c.ewma = (a.Slow + a.Fast) / 2 // a fresh start at the new level, inside the band
	}
	c.mu.Unlock()
	if changed {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = c.restart(ctx)
		cancel()
	}
}

// keepAlive sends an empty frame when nothing was sent for KeepAlive.
func (c *Cast) keepAlive(stop chan struct{}, ka time.Duration) {
	t := time.NewTicker(ka / 4)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
		}
		c.mu.Lock()
		due := c.on && c.seq > 0 && time.Since(c.lastAt) >= ka
		h := c.last
		c.mu.Unlock()
		if due {
			h.TS = time.Now().UnixMilli()
			c.deliver(-1, h, nil, true)
		}
	}
}

// Refresh sends the last frame again (a new viewer of a static page).
func (c *Cast) Refresh() {
	c.mu.Lock()
	h, jpg := c.last, c.lastJPG
	c.mu.Unlock()
	if jpg != nil {
		c.emit.Lock()
		c.mu.Lock()
		on, fn := c.on, c.onFrame
		h.Seq, h.DPR, h.URL = c.seq, c.dpr, capURL(c.url)
		out := jpg
		if c.mask == MaskBlank {
			out = blankJPEG()
			h.Width, h.Height = blankSide, blankSide
		}
		c.lastAt = time.Now()
		c.mu.Unlock()
		if on {
			fn(h, out)
		}
		c.emit.Unlock()
	}
}

// SetTab moves the cast to another tab (the cast follows the active tab).
func (c *Cast) SetTab(ctx context.Context, tab Tab) error {
	c.mu.Lock()
	if c.tab.ID == tab.ID {
		c.mu.Unlock()
		return nil
	}
	old, on := c.sid, c.on
	c.tab = tab
	c.mu.Unlock()
	if !on {
		return nil
	}
	_ = c.conn.Call(ctx, old, "Page.stopScreencast", nil, nil)
	sid, err := c.conn.Attach(ctx, tab.ID)
	if err != nil {
		return err
	}
	c.mu.Lock()
	c.sid, c.url = sid, ""
	c.mu.Unlock()
	c.refreshPage(ctx, sid)
	return c.restart(ctx)
}

// SetMask sets what the person's frames show (the vault-fill track's hook).
func (c *Cast) SetMask(m MaskMode) {
	c.mu.Lock()
	c.mask = m
	c.mu.Unlock()
}

// Running reports whether the cast is on.
func (c *Cast) Running() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.on
}

// Stats returns the counters.
func (c *Cast) Stats() CastStats {
	c.mu.Lock()
	defer c.mu.Unlock()
	lv := castLadder[c.level]
	return CastStats{Frames: c.frames.Load(), KeepAlives: c.keepAlives.Load(), Bytes: c.bytes.Load(), Level: c.level,
		Quality: max(int(float64(c.opt.Quality)*lv.q), castMinQ), MaxWidth: int(float64(c.opt.MaxWidth) * lv.scale), EWMA: c.ewma}
}

// Stop implements Screencast.
func (c *Cast) Stop(ctx context.Context) error {
	c.mu.Lock()
	if !c.on {
		c.mu.Unlock()
		return nil
	}
	c.on = false
	c.gen++
	sid, unsub, stop := c.sid, c.unsub, c.stopKA
	c.unsub, c.stopKA = nil, nil
	c.mu.Unlock()
	for _, u := range unsub {
		u()
	}
	if stop != nil {
		close(stop)
	}
	return c.conn.Call(ctx, sid, "Page.stopScreencast", nil, nil)
}

const blankSide = 16

var (
	blankOnce sync.Once
	blankJPG  []byte
)

func blankJPEG() []byte {
	blankOnce.Do(func() {
		img := image.NewGray(image.Rect(0, 0, blankSide, blankSide))
		for i := range img.Pix {
			img.Pix[i] = 0x80
		}
		var b bytes.Buffer
		_ = jpeg.Encode(&b, img, &jpeg.Options{Quality: 50})
		blankJPG = b.Bytes()
	})
	return blankJPG
}

// --- what the model may capture

// ModelCapture guards the captures that reach the model (browser_look screenshots, the
// approval crop): while it is masked they are refused. The vault-fill track masks it
// for the duration of a fill; the actions track checks Masked before capturing.
type ModelCapture struct {
	mu      sync.Mutex
	holders map[int]string
	next    int
}

// Mask masks captures until release is called (reason: "credential", …).
func (m *ModelCapture) Mask(reason string) (release func()) {
	m.mu.Lock()
	if m.holders == nil {
		m.holders = map[int]string{}
	}
	m.next++
	id := m.next
	m.holders[id] = reason
	m.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			m.mu.Lock()
			delete(m.holders, id)
			m.mu.Unlock()
		})
	}
}

// Masked reports whether captures are refused now, and why.
func (m *ModelCapture) Masked() (bool, string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, r := range m.holders {
		return true, r
	}
	return false, ""
}
