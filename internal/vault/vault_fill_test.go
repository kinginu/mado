package vault

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/kinginu/mado/internal/proto"
)

// The Filler boundary the vault-fill track added (DESIGN §36.24): the release's context
// and the TOTP seed reach the filler, the broker zeroes the seed too, and a filler's own
// reason code replaces fill_failed.

type coded string

func (c coded) Error() string    { return "filler: " + string(c) }
func (c coded) FillCode() string { return string(c) }

func TestFillerGetsTheReleaseAndItsCodesCount(t *testing.T) {
	r := newRig(t, "masked")
	if res := r.fill(reqID, "https://example.com"); !res.OK {
		t.Fatalf("release %+v", res)
	}
	c := r.filler.held[0]
	rel := c.Release
	if rel.RequestID != reqID || rel.User != userA || rel.SessionID != "s" || rel.Ref != itemA || rel.Origin != "https://example.com" ||
		len(rel.URIs) != 1 || rel.URIs[0].URI != "https://example.com/login" {
		t.Fatalf("release context %+v", rel)
	}
	if len(c.TOTPSeed) != len(seedA) || strings.Trim(string(c.TOTPSeed), "\x00") != "" {
		t.Fatal("the seed was not handed over, or not zeroed after the fill")
	}
	for i, code := range []string{proto.VaultNextStep, proto.VaultSignupForm, proto.VaultFrameOrigin} {
		r.filler.fillErr = fmt.Errorf("wrapped: %w", coded(code))
		if res := r.fill(rid(10+i), "https://example.com"); res.Code != code {
			t.Fatalf("%s reported as %+v", code, res)
		}
	}
	r.filler.fillErr = errors.New("cdp: something")
	if res := r.fill(rid(20), "https://example.com"); res.Code != proto.VaultFillFailed {
		t.Fatalf("plain error %+v", res)
	}
	es, _ := r.b.ReleaseLog()
	var outs []string
	for _, e := range es {
		outs = append(outs, e.Outcome)
	}
	if !strings.Contains(strings.Join(outs, ","), proto.VaultNextStep) {
		t.Fatalf("release log %v", outs)
	}
}
