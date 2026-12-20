package hub

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/kinginu/mado/internal/proto"
)

// A message to a code session whose process has ended is refused, not dropped; a
// /new command from it still starts a session.
func TestSendToEndedCodeSession(t *testing.T) {
	x := newM2(t)
	for _, state := range []string{proto.StateExited, proto.StateDetached} {
		sid := x.session(t, "subscription", state, "")
		st, out := x.send(t, sid, "are you there")
		if st != http.StatusConflict || !strings.Contains(out["error"], "resume it to continue") {
			t.Fatalf("%s: %d %v", state, st, out)
		}
		x.fw.quiet(100 * time.Millisecond) // nothing reached the worker
		if st, out := x.send(t, sid, "/new box /proj/a"); st != http.StatusCreated || out["id"] == "" {
			t.Fatalf("%s: /new %d %v", state, st, out)
		}
		x.fw.next(proto.TStartSession)
	}
	live := x.session(t, "subscription", proto.StateIdle, "")
	if st, _ := x.send(t, live, "hello"); st != http.StatusAccepted {
		t.Fatalf("idle: %d", st)
	}
	x.fw.next(proto.TUserMessage)
}
