package proto

import (
	"reflect"
	"strings"
	"testing"
)

// No frame type has a field that could carry a credential (DESIGN §32.5).
func TestNoFrameCarriesCredentials(t *testing.T) {
	forbidden := []string{"password", "passwd", "totp", "otp", "secret", "session_key", "bw_session", "client_id",
		"master", "credential", "cipher", "notes", "fields", "seed"}
	var walk func(path string, typ reflect.Type, seen map[reflect.Type]bool)
	walk = func(path string, typ reflect.Type, seen map[reflect.Type]bool) {
		for typ.Kind() == reflect.Pointer || typ.Kind() == reflect.Slice || typ.Kind() == reflect.Map {
			typ = typ.Elem()
		}
		if typ.Kind() != reflect.Struct || seen[typ] {
			return
		}
		seen[typ] = true
		for i := 0; i < typ.NumField(); i++ {
			f := typ.Field(i)
			name := strings.Split(f.Tag.Get("json"), ",")[0]
			if name == "" {
				name = f.Name
			}
			low := strings.ToLower(name)
			// A flag or a number cannot carry a credential; strings and bytes can.
			k := f.Type.Kind()
			textual := k == reflect.String || k == reflect.Slice || k == reflect.Map || k == reflect.Pointer || k == reflect.Struct || k == reflect.Interface
			for _, bad := range forbidden {
				if textual && strings.Contains(low, bad) {
					t.Errorf("%s.%s (json %q) looks like a credential field", path, f.Name, name)
				}
			}
			walk(path+"."+f.Name, f.Type, seen)
		}
	}
	for name, mk := range typeOf {
		walk(name, reflect.TypeOf(mk()), map[reflect.Type]bool{})
	}
	if _, ok := typeOf[TVaultFill]; !ok {
		t.Fatal("vault frames not registered")
	}
}

func TestVaultFramesRoundTrip(t *testing.T) {
	frames := []Frame{
		&VaultStatus{Users: []VaultUser{{User: "a@example.org", Filler: true}}},
		&VaultList{RequestID: "r", User: "u", Origin: "https://example.com"},
		&VaultPrepare{RequestID: "r", User: "u", SessionID: "s", Ref: "x"},
		&VaultFill{RequestID: "r", User: "u", SessionID: "s", Ref: "x", Origin: "https://example.com"},
		&VaultResult{RequestID: "r", OK: true, Code: VaultOK, Items: []VaultItem{{Ref: "x", Name: "n", Origins: []string{"https://example.com"}, HasTOTP: true}}},
	}
	for _, f := range frames {
		b, err := Encode(f)
		if err != nil {
			t.Fatal(err)
		}
		g, err := Decode(b)
		if err != nil || reflect.TypeOf(g) != reflect.TypeOf(f) {
			t.Fatalf("%s: %v", b, err)
		}
	}
}

func TestCanonicalOrigin(t *testing.T) {
	for in, want := range map[string]string{
		"https://Example.COM/login?x=1": "https://example.com",
		"https://example.com:443/":      "https://example.com",
		"http://example.com:80":         "http://example.com",
		"https://example.com:8443/a":    "https://example.com:8443",
		"https://[::1]:8443/":           "https://[::1]:8443",
		"https://user:pw@example.com/":  "",
		"javascript:alert(1)":           "",
		"ftp://example.com":             "",
		"example.com":                   "",
		"https://exa mple.com":          "",
	} {
		if got := CanonicalOrigin(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}
