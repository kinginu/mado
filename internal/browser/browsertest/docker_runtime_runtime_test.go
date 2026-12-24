package browsertest

import (
	"context"
	"strings"
	"testing"

	"github.com/kinginu/mado/internal/browser"
	"github.com/kinginu/mado/internal/browser/egress"
)

func TestStartBrowser(t *testing.T) {
	_, ep, _ := StartBrowser(t, egress.Rules{})
	v, err := browser.ReadDevToolsVersion(context.Background(), ep.Dial)
	if err != nil || !strings.HasPrefix(v.Browser, "Chrome/") || !strings.HasPrefix(ep.WSPath, "/devtools/browser/") {
		t.Fatalf("%+v %v %+v", v, err, ep)
	}
}
