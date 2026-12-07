package hub

import (
	"go/ast"
	"go/parser"
	"go/token"
	"regexp"
	"strconv"
	"testing"

	"github.com/kinginu/mado/internal/approve"
)

// ui/toolnames.js mirrors internal/toolname: every name it exports must be a tool.
func TestUIToolNamesMatchGo(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "../toolname/toolname.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	goNames := map[string]string{}
	ast.Inspect(f, func(n ast.Node) bool {
		if vs, ok := n.(*ast.ValueSpec); ok && len(vs.Values) == 1 {
			if lit, ok := vs.Values[0].(*ast.BasicLit); ok {
				goNames[vs.Names[0].Name], _ = strconv.Unquote(lit.Value)
			}
		}
		return true
	})
	b, err := uiEmbed.ReadFile("ui/toolnames.js")
	if err != nil {
		t.Fatal(err)
	}
	ms := regexp.MustCompile(`(?m)^export const (\w+) = "([^"]*)";`).FindAllStringSubmatch(string(b), -1)
	if len(ms) == 0 {
		t.Fatal("no names in ui/toolnames.js")
	}
	for _, m := range ms {
		want, ok := goNames[m[1]]
		if m[1] == "MCPPrefix" {
			want, ok = approve.MCPToolName(""), true
		}
		if !ok || m[2] != want {
			t.Errorf("ui/toolnames.js %s = %q, Go has %q (%v)", m[1], m[2], want, ok)
		}
	}
}
