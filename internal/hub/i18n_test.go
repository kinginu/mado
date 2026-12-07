package hub

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// The UI's message tables (DESIGN §37.1): every key a module passes to t() as a literal
// is in the English table, Japanese has exactly the English keys, and no table repeats one.

var (
	i18nKeyLine = regexp.MustCompile(`^\s*"([^"]+)"\s*:`)
	i18nUse     = regexp.MustCompile(`\bt\(\s*"([^"]+)"`)
)

func i18nTable(t *testing.T, lang string) map[string]bool {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join("ui", "locales", lang+"*.js"))
	if len(files) == 0 {
		t.Fatalf("no %s table", lang)
	}
	keys := map[string]bool{}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(b), "\n") {
			m := i18nKeyLine.FindStringSubmatch(line)
			if m == nil {
				continue
			}
			if keys[m[1]] {
				t.Errorf("%s:%d: key %q repeated", f, i+1, m[1])
			}
			keys[m[1]] = true
		}
	}
	return keys
}

func TestI18nKeys(t *testing.T) {
	en, ja := i18nTable(t, "en"), i18nTable(t, "ja")
	used := map[string][]string{}
	err := filepath.WalkDir("ui", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == "vendor" || d.Name() == "locales") {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(p, ".js") {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		for _, m := range i18nUse.FindAllStringSubmatch(string(b), -1) {
			used[m[1]] = append(used[m[1]], p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var missing []string
	for k, where := range used {
		if !en[k] {
			missing = append(missing, k+" ("+where[0]+")")
		}
	}
	sort.Strings(missing)
	for _, m := range missing {
		t.Errorf("key used but not in en: %s", m)
	}
	for k := range ja {
		if !en[k] {
			t.Errorf("ja has %q, en does not", k)
		}
	}
	var noJa []string
	for k := range en {
		if !ja[k] {
			noJa = append(noJa, k)
		}
	}
	sort.Strings(noJa)
	for _, k := range noJa {
		t.Errorf("ja lacks %q", k)
	}
	if len(used) == 0 {
		t.Error("no t() call found: the scan is broken")
	}
}
