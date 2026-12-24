package prompts

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// minProse is the size from which a literal outside this package counts as prose.
const minProse = 120

// notForModels are long English literals outside the layer that are not model text
// (errors, UI text) or are input-schema field hints, which stay beside the parser that
// reads the field; a substring of each is enough.
var notForModels = []string{
	"Permission mode; empty = auto on every profile",     // concierge schema hint
	"The first message of the session: the goal",         // concierge schema hint
	"runtime_dir %q is too long",                         // worker config error
	"link %q: no free URLs",                              // page checker problem message
	"a browser would read %s differently",                // page checker problem message
	"mado will type this login into the page open on",    // vault approval card, shown to the person
	"One approval covers the next pages of this sign-in", // same card
	"The browser's profile or downloads are over their",  // browser notice, shown to the person
}

var (
	reSQL   = regexp.MustCompile(`(?i)\b(SELECT|INSERT INTO|UPDATE \w+ SET|DELETE FROM|CREATE (TABLE|INDEX)|COALESCE|WHERE)\b`)
	reWords = regexp.MustCompile(`[A-Za-z']+`)
)

// strValue evaluates a string constant made of literals joined by +.
func strValue(e ast.Expr) (string, bool) {
	switch x := e.(type) {
	case *ast.BasicLit:
		if x.Kind == token.STRING {
			s, err := strconv.Unquote(x.Value)
			return s, err == nil
		}
	case *ast.BinaryExpr:
		if x.Op == token.ADD {
			a, ok1 := strValue(x.X)
			b, ok2 := strValue(x.Y)
			return a + b, ok1 || ok2
		}
	case *ast.ParenExpr:
		return strValue(x.X)
	}
	return "", false
}

func looksLikeProse(s string) bool {
	if len(s) < minProse || reSQL.MatchString(s) {
		return false
	}
	t := strings.TrimSpace(s)
	if t == "" || strings.ContainsAny(t[:1], "{<\\^[#") {
		return false
	}
	return len(reWords.FindAllString(s, -1)) >= 15 && (strings.Contains(s, ". ") || strings.HasSuffix(t, "."))
}

// TestModelTextLivesHere fails when a long English literal appears outside this
// package in the module's Go code: model-facing text belongs in the layer.
func TestModelTextLivesHere(t *testing.T) {
	root, _ := filepath.Abs("../..")
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if n := d.Name(); n == "prompts" || n == "ui" || n == "testdata" || strings.HasPrefix(n, ".") && p != root {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, p, nil, 0)
		if err != nil {
			return err
		}
		ast.Inspect(f, func(n ast.Node) bool {
			e, ok := n.(ast.Expr)
			if !ok {
				return true
			}
			s, ok := strValue(e)
			if !ok {
				return true
			}
			if looksLikeProse(s) && !allowed(s) {
				rel, _ := filepath.Rel(root, p)
				t.Errorf("%s:%d: %d bytes of prose outside internal/prompts: %.60q", rel, fset.Position(e.Pos()).Line, len(s), s)
			}
			return false
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func allowed(s string) bool {
	for _, k := range notForModels {
		if strings.Contains(s, k) {
			return true
		}
	}
	return false
}
