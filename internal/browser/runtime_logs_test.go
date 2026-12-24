package browser

import (
	"strings"
	"testing"
)

func TestLastLineDropsURLQueries(t *testing.T) {
	logs := "started\n[1:2:ERROR:net] failed https://shop.example/pay?card=4111111111111111&x=1#frag and http://a.test/b?c=d\n"
	got := lastLine(logs)
	if strings.Contains(got, "card=") || strings.Contains(got, "frag") || strings.Contains(got, "c=d") ||
		!strings.Contains(got, "https://shop.example/pay") || !strings.Contains(got, "http://a.test/b") {
		t.Fatal(got)
	}
}
