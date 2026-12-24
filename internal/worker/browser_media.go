package worker

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"time"

	"github.com/kinginu/mado/internal/browser"
	"github.com/kinginu/mado/internal/browser/media"
	"github.com/kinginu/mado/internal/proto"
)

// The live view, the person's input and downloads on the worker (DESIGN §36.10,
// §36.20). Owned by the cdp-view track: castFrame starts or stops the screencast and
// hands frames to m.media (media.Sender); inputFrame applies the events while the
// control state is human; downloadsQuery lists downloads and sends one as blob
// messages (m.media.SendBlob) before its browser_result.

const (
	// castLease: the hub repeats browser_cast on while somebody watches; a cast not
	// renewed for this long stops (a hub that went away never says off).
	castLease = 75 * time.Second
	// inputHold is how long a browser_input frame waits for a predecessor that has
	// not arrived yet (frames are handled concurrently).
	inputHold = 50 * time.Millisecond
	// inputReset: a jump this large is a new counter of the hub, not a gap.
	inputReset = 1000
)

// castFrame answers browser_cast.
func (m *browserManager) castFrame(ctx context.Context, in *browserInstance, f *proto.BrowserCast) {
	if f.On {
		m.touch(in) // somebody watches: not idle
	}
	v := in.viewOf()
	if v == nil || m.media == nil {
		return
	}
	v.mu.Lock()
	if f.Seq != 0 && f.Seq <= v.castSeq {
		v.mu.Unlock()
		return
	}
	if f.Seq != 0 {
		v.castSeq = f.Seq
	}
	if f.On {
		v.lease = time.Now()
	}
	v.mu.Unlock()
	if !f.On {
		_ = v.cast.Stop(ctx)
		return
	}
	in.mu.Lock()
	bsid := in.bsid
	in.mu.Unlock()
	opt := browser.CastOptions{MaxWidth: f.MaxWidth, MaxHeight: f.MaxHeight, Quality: f.Quality, MaxFPS: f.MaxFPS,
		MaxBytesPerSec: f.MaxBytesPerSec}
	if v.cast.Same(opt) {
		go v.cast.Refresh() // a new viewer of the same cast: the picture at once, no restart
		return
	}
	running := v.cast.Running()
	sender := m.media
	if err := v.cast.Start(ctx, opt, func(h proto.MediaHeader, jpg []byte) {
		h.BrowserSessionID = bsid
		offerAndWait(sender, h, jpg)
	}); err != nil {
		m.log.Warn("browser screencast", "err", err)
		return
	}
	if running {
		go v.cast.Refresh() // a new viewer of a static page gets the picture at once
	}
	if !running {
		go m.castWatch(v)
	}
}

// offerAndWait hands a frame to the sender and waits until it was written or
// replaced, so the screencast acks it only then.
func offerAndWait(s *media.Sender, h proto.MediaHeader, jpg []byte) {
	done := make(chan struct{})
	s.Offer(h, jpg, func() { close(done) })
	t := time.NewTimer(media.WriteTimeout + time.Second)
	defer t.Stop()
	select {
	case <-done:
	case <-t.C:
	}
}

// castWatch stops a cast whose lease ran out.
func (m *browserManager) castWatch(v *instanceView) {
	t := time.NewTicker(castLease / 5)
	defer t.Stop()
	for {
		select {
		case <-v.stop:
			return
		case <-t.C:
		}
		if !v.cast.Running() {
			return
		}
		v.mu.Lock()
		expired := time.Since(v.lease) > castLease
		v.mu.Unlock()
		if expired {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = v.cast.Stop(ctx)
			cancel()
			return
		}
	}
}

// inputFrame answers browser_input: frames are put in order by Seq and queued for
// the instance's input loop; nothing is applied unless the control state is human.
func (m *browserManager) inputFrame(ctx context.Context, in *browserInstance, f *proto.BrowserInput) {
	m.touch(in)
	v := in.viewOf()
	if v == nil || len(f.Events) > proto.MaxInputEvents {
		return
	}
	if f.Seq == 0 {
		v.enqueue(f.Events)
		return
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.inSeq == 0 || f.Seq > v.inSeq+inputReset {
		v.inSeq = f.Seq - 1 // the first frame, or a hub that started counting anew
	}
	if f.Seq <= v.inSeq {
		return
	}
	v.inHeld[f.Seq] = f
	v.flushLocked(false)
}

// flushLocked queues held frames in order; with force a gap is skipped. Called with
// v.mu held.
func (v *instanceView) flushLocked(force bool) {
	for {
		if f := v.inHeld[v.inSeq+1]; f != nil {
			delete(v.inHeld, f.Seq)
			v.inSeq = f.Seq
			v.enqueueLocked(f.Events)
			continue
		}
		if len(v.inHeld) == 0 {
			return
		}
		if !force {
			if v.inTimer == nil {
				v.inTimer = time.AfterFunc(inputHold, func() {
					v.mu.Lock()
					v.inTimer = nil
					v.flushLocked(true)
					v.mu.Unlock()
				})
			}
			return
		}
		lowest := int64(-1)
		for s := range v.inHeld {
			if lowest < 0 || s < lowest {
				lowest = s
			}
		}
		v.inSeq = lowest - 1
	}
}

func (v *instanceView) enqueue(evs []proto.InputEvent) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.enqueueLocked(evs)
}

func (v *instanceView) enqueueLocked(evs []proto.InputEvent) {
	select {
	case v.inQ <- evs:
	default: // the page is far behind: the batch is lost
	}
}

// inputLoop applies the queued events in order.
func (m *browserManager) inputLoop(in *browserInstance, v *instanceView) {
	for {
		select {
		case <-v.stop:
			return
		case evs := <-v.inQ:
			for _, ev := range evs {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				m.applyInput(ctx, in, v, ev)
				cancel()
			}
		}
	}
}

func (m *browserManager) applyInput(ctx context.Context, in *browserInstance, v *instanceView, ev proto.InputEvent) {
	if in.viewControl() != proto.ControlHuman {
		return // the hub told the viewer already; this is the second check
	}
	// A click, Enter or a tab choice may start a navigation of the person's own;
	// typing and pointer moves do not (a page redirecting while the owner types a
	// password must not be sanctioned by the keystrokes).
	if ev.Kind == proto.InPointer && (ev.Type == "down" || ev.Type == "up") || ev.Kind == proto.InTab ||
		ev.Kind == proto.InKey && strings.EqualFold(ev.Key, "Enter") {
		in.mu.Lock()
		in.personAt = time.Now()
		in.mu.Unlock()
	}
	switch ev.Kind {
	case proto.InDialog:
		m.dialogAnswer(ctx, in, v, ev)
		return
	case proto.InTab:
		if err := m.tabOp(ctx, in, v, ev); err != nil {
			m.log.Debug("browser tab", "op", ev.Type, "err", err)
		}
		return
	}
	if err := v.in.Apply(ctx, ev); err != nil {
		var r *browser.InputRefused
		if !errors.As(err, &r) {
			m.log.Debug("browser input", "err", err)
		}
	}
	m.touch(in)
}

// downloadsQuery answers browser_query downloads and download.
func (m *browserManager) downloadsQuery(ctx context.Context, f *proto.BrowserQuery) *proto.BrowserResult {
	in := m.instance(f.User)
	if in == nil {
		return result(f.RequestID, proto.BrowserNotConfigured)
	}
	v := in.viewOf()
	in.mu.Lock()
	other := f.BrowserSessionID != "" && f.BrowserSessionID != in.bsid
	in.mu.Unlock()
	if v == nil || v.dl == nil || other {
		return result(f.RequestID, proto.BrowserNotRunning)
	}
	m.ensureDownloads(ctx, in, v)
	switch f.Kind {
	case proto.QueryDownloads:
		list, err := v.dl.List(ctx)
		if err != nil {
			return result(f.RequestID, proto.BrowserInternal)
		}
		if list == nil {
			list = []browser.Download{}
		}
		r := result(f.RequestID, proto.BrowserOK)
		r.Data, _ = json.Marshal(map[string]any{"downloads": list})
		return r
	case proto.QueryDownload:
		var a struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(f.Args, &a) != nil || a.ID == "" {
			return result(f.RequestID, proto.BrowserBadRequest)
		}
		rc, d, err := v.dl.Open(ctx, a.ID)
		if errors.Is(err, os.ErrNotExist) {
			return result(f.RequestID, proto.BrowserBadRequest)
		}
		if err != nil {
			r := result(f.RequestID, proto.BrowserRefused)
			r.Message = "the download is not finished"
			return r
		}
		defer rc.Close()
		if m.media == nil {
			return result(f.RequestID, proto.BrowserInternal)
		}
		if err := m.media.SendBlob(ctx, f.RequestID, io.LimitReader(rc, int64(m.cfg.DownloadMaxMB)<<20+1)); err != nil {
			return result(f.RequestID, proto.BrowserInternal)
		}
		r := result(f.RequestID, proto.BrowserOK)
		r.Data, _ = json.Marshal(map[string]any{"download": d})
		return r
	}
	return result(f.RequestID, proto.BrowserBadRequest)
}

// ensureDownloads points the keeper at the attached browser session (a session
// attached after the instance).
func (m *browserManager) ensureDownloads(ctx context.Context, in *browserInstance, v *instanceView) {
	in.mu.Lock()
	bsid, tab, dir := in.bsid, in.tab, in.ep.DownloadsDir
	in.mu.Unlock()
	if bsid == "" || dir == "" {
		return
	}
	if cur := v.dl.Session(); cur != bsid {
		if err := v.dl.Start(ctx, bsid, tab); err != nil {
			m.log.Warn("browser downloads", "err", err)
		}
	}
}
