package worker

import (
	"context"
	"testing"
	"time"

	"github.com/kinginu/mado/internal/browser"
	"github.com/kinginu/mado/internal/browser/browsertest"
	"github.com/kinginu/mado/internal/proto"
)

// What the worker adds to the classifier's inputs: a download's file name, a fresh
// navigation since an approval was asked for, and the filler's post-fill marker.

type exeDownloads struct{ browser.Downloads }

func (exeDownloads) List(context.Context) ([]browser.Download, error) {
	return []browser.Download{{ID: "d1", Name: "setup.exe", State: "done"}}, nil
}

func TestActionContextForTheClassifier(t *testing.T) {
	pg := &browsertest.Page{URL: "http://shop.test/files", Title: "Files",
		Elements: []browser.Target{{Ref: "e1", Role: "button", Name: "Place order"}}}
	m, in := actionManager(t, pg.Snapshotter(), pg.Actor(), exeDownloads{})
	// The real gate: a program's download needs the owner.
	r := doAction(m, in, "download", map[string]string{"id": "d1"})
	if r.Code != proto.BrowserNeedsApproval || r.Pending == nil || r.Pending.Reason != browser.ReasonExecutable || r.Pending.Label != "setup.exe" {
		t.Fatalf("download: %+v %+v", r, r.Pending)
	}
	var got browser.Action
	var pc browser.PageContext
	m.gateFn = func(_ context.Context, _ *browserInstance, a browser.Action, _ *browser.Target, p browser.PageContext,
		_ *proto.BrowserApproved, id string) *proto.BrowserResult {
		got, pc = a, p
		return result(id, proto.BrowserRefused)
	}
	doAction(m, in, "download", map[string]string{"id": "d1"})
	if got.File != "setup.exe" {
		t.Fatalf("file %q", got.File)
	}
	if pc.CredentialFill || pc.NavigatedSince {
		t.Fatalf("%+v", pc)
	}
}

func TestNavigatedSinceTheApprovalWasAsked(t *testing.T) {
	r := newCVRig(t, proto.ControlAgent)
	in := r.in
	in.mu.Lock()
	in.pendingAt = map[string]time.Time{"fp": time.Now()}
	in.mu.Unlock()
	if r.m.navigatedSince(in, "fp") || r.m.navigatedSince(in, "other") {
		t.Fatal("navigated without a navigation")
	}
	time.Sleep(5 * time.Millisecond)
	v := in.viewOf()
	r.f.Emit("Page.frameStartedLoading", v.targetSession(v.pinnedID()), map[string]string{"frameId": v.pinnedID()})
	if !r.m.navigatedSince(in, "fp") {
		t.Fatal("the main frame's load was not seen")
	}
}
