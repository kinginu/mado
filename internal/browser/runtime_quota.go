package browser

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/kinginu/mado/internal/proto"
)

// Disk caps (DESIGN §36.19): the container writes the profile and downloads trees
// without a filesystem quota, so the runtime measures them with a bounded walk that
// follows no link, stops a running instance that is over a cap and refuses to start
// one. Chromium's own site-storage quota follows the host's free space.

// Walk bounds: a tree with more entries than this counts as over its cap.
var (
	quotaEntries  = 200000
	quotaDeadline = 5 * time.Second
)

// ErrOverQuota is a start refused because the profile or downloads are over a cap.
var ErrOverQuota = errors.New("browser: the profile or the downloads are over their size cap")

// RtQuota is the runtime event of an instance stopped for its disk use.
const RtQuota = "quota"

// usageOf measures an instance's profile and downloads (the browser's tree and the
// worker's quarantine together).
func (r *dockerRuntime) usageOf(key UserKey) (profile, downloads Usage) {
	deadline := time.Now().Add(quotaDeadline)
	profile, _ = TreeUsage(r.dir("profiles", key), quotaEntries, deadline)
	d1, _ := TreeUsage(r.dir("downloads", key), quotaEntries, deadline)
	d2, _ := TreeUsage(r.dir("quarantine", key), quotaEntries, deadline)
	downloads = Usage{Bytes: d1.Bytes + d2.Bytes, Entries: d1.Entries + d2.Entries, Partial: d1.Partial || d2.Partial}
	return profile, downloads
}

// overQuota measures and records the instance's use; it returns why it is over a cap
// ("" when it is not, or when no cap is set).
func (r *dockerRuntime) overQuota(in *rtInstance) string {
	if r.cfg.ProfileMaxMB <= 0 && r.cfg.DownloadsMaxMB <= 0 {
		return ""
	}
	p, d := r.usageOf(in.key)
	in.mu.Lock()
	in.profile, in.usageAt = p, time.Now()
	in.mu.Unlock()
	check := func(what string, u Usage, capMB int64) string {
		switch {
		case capMB <= 0:
			return ""
		case u.Partial && u.Entries > quotaEntries:
			return fmt.Sprintf("the %s has more than %d files", what, quotaEntries)
		case u.Bytes > capMB<<20:
			return fmt.Sprintf("the %s takes %d MB, over its cap of %d MB", what, u.Bytes>>20, capMB)
		}
		return ""
	}
	if why := check("profile", p, r.cfg.ProfileMaxMB); why != "" {
		return why
	}
	return check("downloads", d, r.cfg.DownloadsMaxMB)
}

// quotaLoop checks the running instances every QuotaEvery.
func (r *dockerRuntime) quotaLoop() {
	defer r.wg.Done()
	t := time.NewTicker(r.cfg.QuotaEvery)
	defer t.Stop()
	for {
		select {
		case <-r.stop:
			return
		case <-t.C:
		}
		r.mu.Lock()
		var running []*rtInstance
		for _, in := range r.inst {
			in.mu.Lock()
			if in.state == proto.BrowserRunning {
				running = append(running, in)
			}
			in.mu.Unlock()
		}
		r.mu.Unlock()
		for _, in := range running {
			if why := r.overQuota(in); why != "" {
				r.quotaStop(in, why)
			}
		}
	}
}

// quotaStop stops an instance over a cap and leaves it in state error.
func (r *dockerRuntime) quotaStop(in *rtInstance, why string) {
	in.op.Lock()
	defer in.op.Unlock()
	in.mu.Lock()
	running := in.state == proto.BrowserRunning
	in.mu.Unlock()
	if !running {
		return
	}
	r.log.Warn("browser: stopping an instance over its disk cap", "user", in.key, "why", why)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_ = r.stopLocked(ctx, in, false)
	in.set(proto.BrowserError, why)
	r.emit(RuntimeEvent{User: in.key, Kind: RtQuota, Error: why})
}
