package kb_test

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/kinginu/mado/internal/kb"
)

// Every code the checker emits has a rule (for models) and so a place in the UI's
// Japanese table, which a hub test checks against ProblemCodes.
func TestProblemCodesComplete(t *testing.T) {
	res := []*regexp.Regexp{
		regexp.MustCompile(`\b(?:err|warn|errIn|warnIn|errAt|warnAt)\((?:[^"()]|\([^()]*\))*?"([a-z]+(?:-[a-z0-9]+)*)"`),
		regexp.MustCompile(`\b[cC]ode\s*(?::|=|:=)\s*"([a-z]+(?:-[a-z0-9]+)*)"`),
	}
	files, _ := filepath.Glob("*.go")
	known := kb.ProblemCodes()
	seen := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, re := range res {
			for _, m := range re.FindAllStringSubmatch(string(b), -1) {
				seen++
				if !slices.Contains(known, m[1]) {
					t.Errorf("%s: code %q has no rule in problemRules", f, m[1])
				}
			}
		}
	}
	if seen < 100 {
		t.Errorf("the scan found only %d codes; the patterns no longer match the checker", seen)
	}
}
