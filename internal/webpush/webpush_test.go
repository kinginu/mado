package webpush

import (
	"context"
	"crypto/ecdh"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func must(t *testing.T, s string) []byte {
	t.Helper()
	b, err := Decode64(strings.ReplaceAll(s, " ", ""))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// The example of RFC 8291 §5 with the intermediate values of Appendix A.
func TestEncryptRFC8291Vector(t *testing.T) {
	plain := must(t, "V2hlbiBJIGdyb3cgdXAsIEkgd2FudCB0byBiZSBhIHdhdGVybWVsb24")
	if string(plain) != "When I grow up, I want to be a watermelon" {
		t.Fatalf("plaintext %q", plain)
	}
	asPriv, err := ecdh.P256().NewPrivateKey(must(t, "yfWPiYE-n46HLnH0KqZOF1fJJU3MYrct3AELtAQ-oRw"))
	if err != nil {
		t.Fatal(err)
	}
	if got := b64.EncodeToString(asPriv.PublicKey().Bytes()); got != "BP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27mlmlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A8" {
		t.Fatalf("as_public %s", got)
	}
	sub := Subscription{Endpoint: "https://push.example.net/push/JzLQ3raZJfFBR0aqvOMsLrt54w4rJUsV",
		P256dh: must(t, "BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4"),
		Auth:   must(t, "BTBZMqHH6r4Tts7J_aSIgg")}
	body, err := encrypt(sub, plain, must(t, "DGv6ra1nlYgDCS1FRnbzlw"), asPriv)
	if err != nil {
		t.Fatal(err)
	}
	want := "DGv6ra1nlYgDCS1FRnbzlwAAEABBBP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27ml" +
		"mlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A_yl95bQpu6cVPT" +
		"pK4Mqgkf1CXztLVBSt2Ks3oZwbuwXPXLWyouBWLVWGNWQexSgSxsj_Qulcy4a-fN"
	if got := b64.EncodeToString(body); got != want {
		t.Fatalf("body\n got %s\nwant %s", got, want)
	}
	if len(body) != 144 { // the example's "Content-Length: 145" is one more than its body
		t.Errorf("length %d", len(body))
	}
	ua, _ := ecdh.P256().NewPrivateKey(must(t, "q1dXpw3UpT5VOmu_cf_v6ih07Aems3njxI-JWgLcM94"))
	pt, err := Decrypt(ua, sub.Auth, body)
	if err != nil || string(pt) != string(plain) {
		t.Fatalf("decrypt %q %v", pt, err)
	}
}

func TestEncryptRoundTripAndLimits(t *testing.T) {
	ua, _ := ecdh.P256().GenerateKey(nil)
	sub := Subscription{P256dh: ua.PublicKey().Bytes(), Auth: make([]byte, 16)}
	a, _ := Encrypt(sub, []byte(`{"title":"x"}`))
	b, _ := Encrypt(sub, []byte(`{"title":"x"}`))
	if string(a) == string(b) {
		t.Error("two encryptions are equal: salt or key reused")
	}
	if pt, err := Decrypt(ua, sub.Auth, a); err != nil || string(pt) != `{"title":"x"}` {
		t.Fatalf("round trip %q %v", pt, err)
	}
	if _, err := Encrypt(sub, make([]byte, MaxPayload+1)); err == nil {
		t.Error("oversized payload accepted")
	}
	if _, err := Encrypt(Subscription{P256dh: []byte{4, 1, 2}, Auth: make([]byte, 16)}, nil); err == nil {
		t.Error("bad p256dh accepted")
	}
	if _, err := Encrypt(Subscription{P256dh: sub.P256dh, Auth: make([]byte, 8)}, nil); err == nil {
		t.Error("short auth accepted")
	}
}

func TestVAPIDJWT(t *testing.T) {
	k, err := GenerateKeys()
	if err != nil {
		t.Fatal(err)
	}
	pemb, _ := k.MarshalPEM()
	k2, err := ParsePEM(pemb)
	if err != nil || k2.PublicKey() != k.PublicKey() {
		t.Fatalf("PEM round trip %v", err)
	}
	if pk := must(t, k.PublicKey()); len(pk) != 65 || pk[0] != 4 {
		t.Fatalf("public key %d bytes", len(pk))
	}
	now := time.Unix(1_800_000_000, 0)
	h, err := k.Authorization("https://fcm.googleapis.com/fcm/send/abc?x=1", "https://mado.example", now)
	if err != nil {
		t.Fatal(err)
	}
	tok, key, ok := parseVapid(h)
	if !ok || key != k.PublicKey() {
		t.Fatalf("header %q", h)
	}
	claims, err := VerifyJWT(tok, key)
	if err != nil {
		t.Fatal(err)
	}
	if claims["aud"] != "https://fcm.googleapis.com" || claims["sub"] != "https://mado.example" ||
		int64(claims["exp"].(float64)) != now.Add(12*time.Hour).Unix() || len(claims) != 3 {
		t.Errorf("claims %v", claims)
	}
	// A tampered claim or another key fails.
	parts := strings.Split(tok, ".")
	c, _ := json.Marshal(map[string]any{"aud": "https://evil.example", "exp": 1, "sub": "x"})
	if _, err := VerifyJWT(parts[0]+"."+b64.EncodeToString(c)+"."+parts[2], key); err == nil {
		t.Error("tampered token verified")
	}
	other, _ := GenerateKeys()
	if _, err := VerifyJWT(tok, other.PublicKey()); err == nil {
		t.Error("verified with another key")
	}
}

func parseVapid(h string) (tok, key string, ok bool) {
	rest, ok := strings.CutPrefix(h, "vapid ")
	if !ok {
		return "", "", false
	}
	for _, p := range strings.Split(rest, ",") {
		p = strings.TrimSpace(p)
		if v, ok := strings.CutPrefix(p, "t="); ok {
			tok = v
		}
		if v, ok := strings.CutPrefix(p, "k="); ok {
			key = v
		}
	}
	return tok, key, tok != "" && key != ""
}

func TestSendStatuses(t *testing.T) {
	k, _ := GenerateKeys()
	ua, _ := ecdh.P256().GenerateKey(nil)
	auth := []byte("0123456789abcdef")
	var got []byte
	status := 201
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Content-Encoding") != "aes128gcm" || r.Header.Get("TTL") == "" {
			w.WriteHeader(400)
			return
		}
		tok, key, ok := parseVapid(r.Header.Get("Authorization"))
		if _, err := VerifyJWT(tok, key); !ok || err != nil {
			w.WriteHeader(403)
			return
		}
		got, _ = io.ReadAll(r.Body)
		if status == 429 {
			w.Header().Set("Retry-After", "7")
		}
		w.WriteHeader(status)
	}))
	defer srv.Close()
	sub := Subscription{Endpoint: srv.URL + "/push/1", P256dh: ua.PublicKey().Bytes(), Auth: auth}
	r := k.Send(context.Background(), srv.Client(), sub, "mailto:ops@example.org", Message{Payload: []byte("hi"), TTL: time.Minute})
	if r.Err != nil || r.Status != 201 {
		t.Fatalf("send %+v", r)
	}
	if pt, err := Decrypt(ua, auth, got); err != nil || string(pt) != "hi" {
		t.Fatalf("received %q %v", pt, err)
	}
	for _, c := range []struct {
		status      int
		gone, retry bool
	}{{410, true, false}, {404, true, false}, {429, false, true}, {503, false, true}, {400, false, false}} {
		status = c.status
		r := k.Send(context.Background(), srv.Client(), sub, "mailto:ops@example.org", Message{Payload: []byte("hi")})
		if r.Gone != c.gone || r.Retry != c.retry || r.Err == nil {
			t.Errorf("%d: %+v", c.status, r)
		}
		if c.status == 429 && r.RetryAfter != 7*time.Second {
			t.Errorf("retry-after %v", r.RetryAfter)
		}
	}
}

func TestValidateEndpoint(t *testing.T) {
	ok := []string{
		"https://fcm.googleapis.com/fcm/send/abc:def",
		"https://updates.push.services.mozilla.com/wpush/v2/gAAA",
		"https://web.push.apple.com/QGx",
		"https://wns2-par02p.notify.windows.com/w/?token=x",
	}
	for _, u := range ok {
		if err := ValidateEndpoint(u, DefaultHosts, false); err != nil {
			t.Errorf("%s: %v", u, err)
		}
	}
	bad := []string{
		"http://fcm.googleapis.com/fcm/send/x",          // not https
		"https://127.0.0.1/push",                        // loopback literal
		"https://10.0.0.5/push",                         // private literal
		"https://[::1]/push",                            // v6 loopback
		"https://169.254.169.254/latest/meta-data",      // link-local
		"https://localhost/push",                        // localhost
		"https://hub.tail1234.ts.net/push",              // tailnet name
		"https://evil.example.com/push",                 // not allowlisted
		"https://fcm.googleapis.com.evil.com/x",         // suffix trick
		"https://user:pw@fcm.googleapis.com/x",          // credentials
		"https://fcm.googleapis.com:8443/x",             // port
		"file:///etc/passwd",                            // scheme
		"https://notify.windows.com/x",                  // the wildcard needs a subdomain
		"https://" + strings.Repeat("a", 2100) + ".com", // too long
	}
	for _, u := range bad {
		if err := ValidateEndpoint(u, DefaultHosts, false); err == nil {
			t.Errorf("accepted %s", u)
		}
	}
	// The escape hatch drops only the allowlist.
	if err := ValidateEndpoint("https://push.selfhosted.example/x", DefaultHosts, true); err != nil {
		t.Errorf("any host: %v", err)
	}
	if err := ValidateEndpoint("https://192.168.1.2/x", nil, true); err == nil {
		t.Error("any host let an address through")
	}
}
