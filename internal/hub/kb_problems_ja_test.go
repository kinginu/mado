package hub

import (
	"os"
	"regexp"
	"testing"

	"github.com/kinginu/mado/internal/kb"
)

// The UI shows checker problems in Japanese: every code has an entry.
func TestProblemCodesHaveJapanese(t *testing.T) {
	b, err := os.ReadFile("ui/kb/problems_ja.js")
	if err != nil {
		t.Fatal(err)
	}
	keys := map[string]bool{}
	for _, m := range regexp.MustCompile(`(?m)^  "([a-z0-9-]+)": "`).FindAllStringSubmatch(string(b), -1) {
		keys[m[1]] = true
	}
	for _, c := range kb.ProblemCodes() {
		if !keys[c] {
			t.Errorf("no Japanese text for checker code %q in ui/kb/problems_ja.js", c)
		}
	}
}
