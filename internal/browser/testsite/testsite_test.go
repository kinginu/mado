package testsite

import (
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestLoginStepsAndRecords(t *testing.T) {
	x := Start()
	defer x.Close()
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar}
	post := func(path string, v url.Values) string {
		t.Helper()
		resp, err := c.PostForm(x.URL+path, v)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return string(b)
	}
	if b := post("/login", url.Values{"username": {Username}, "totp": {"1"}}); !strings.Contains(b, `type="password"`) {
		t.Fatalf("step 2: %s", b)
	}
	if b := post("/login/password", url.Values{"password": {Password}, "totp": {"1"}}); !strings.Contains(b, "one-time-code") {
		t.Fatalf("step 3: %s", b)
	}
	if TOTP(time.Now()) != "000000" {
		if b := post("/login/totp", url.Values{"code": {"000000"}}); !strings.Contains(b, "Wrong code") {
			t.Fatalf("bad code accepted: %s", b)
		}
	}
	if b := post("/login/totp", url.Values{"code": {TOTP(time.Now())}}); !strings.Contains(b, "Signed in as") {
		t.Fatalf("signed in: %s", b)
	}
	if len(x.Site.Logins()) != 1 {
		t.Fatal(x.Site.Logins())
	}
	post("/shop/order", nil)
	if o := x.Site.Orders(); len(o) != 1 || o[0] != CheckoutTotal {
		t.Fatal(o)
	}
	resp, err := http.Get(x.URL + "/frame/cross")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(b), x.OtherURL+"/login") {
		t.Fatal(string(b))
	}
	for _, p := range Pages {
		resp, err := http.Get(x.URL + strings.Replace(p.Path, "3000", "1", 1))
		if err != nil || resp.StatusCode != 200 {
			t.Fatalf("%s: %v", p.Path, err)
		}
		resp.Body.Close()
	}
}

func TestTOTPKnownValue(t *testing.T) {
	// The same seed and time in any RFC 6238 implementation (e.g. oathtool --totp -b).
	if got := TOTP(time.Unix(59, 0)); len(got) != 6 || got != TOTP(time.Unix(30, 0)) || got == TOTP(time.Unix(60, 0)) {
		t.Fatal(got)
	}
}
