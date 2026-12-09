package kb

import (
	"strings"
	"testing"
)

func TestParseRecordRefView(t *testing.T) {
	for ref, view := range map[string]string{
		"type:stay":            "",
		"type:stay?view=table": "",
		"type:stay?view=map":   "map",
		"type:trip?sort=-date&view=map&limit=500": "map",
	} {
		r, err := ParseRecordRef(ref)
		if err != nil || r.View != view || len(r.Filters) != 0 {
			t.Errorf("%s: %+v %v", ref, r, err)
		}
	}
	for ref, msg := range map[string]string{
		"type:stay?view=pins":           "view: table or map",
		"type:stay?view!=map":           "view does not take !=",
		"type:stay?view=map&view=table": `query key "view" twice`,
		"type:stay?view=":               "key=value",
	} {
		if _, err := ParseRecordRef(ref); err == nil || !strings.Contains(err.Error(), msg) {
			t.Errorf("%s: %v, want %q", ref, err, msg)
		}
	}
	if got := checkRecordRef("type:stay?view=globe"); got != "a record reference: view: table or map" {
		t.Errorf("checker: %q", got)
	}
}
