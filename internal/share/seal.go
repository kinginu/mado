package share

import (
	"bytes"
	"compress/gzip"
	"crypto/aes"
	"crypto/cipher"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strconv"
)

// sealScript decrypts the payload in the reader's browser (WebCrypto, DecompressionStream).
//
//go:embed seal.js
var sealScript string

// DefaultIterations is the PBKDF2-HMAC-SHA256 work factor of a password-sealed file.
const DefaultIterations = 600000

// SealOptions chooses how the reader gets the key.
type SealOptions struct {
	// Password, when set, derives the key (PBKDF2, random salt); no key goes into the URL.
	Password string
	// Iterations overrides DefaultIterations (tests).
	Iterations int
}

// payload is what the reader's script rebuilds the page from.
type payload struct {
	Title string `json:"t"`
	CSS   string `json:"c"`
	Body  string `json:"b"`
	Lang  string `json:"l,omitempty"`
}

// ScriptHash is the CSP source that allows the decrypt script and nothing else.
func ScriptHash() string {
	sum := sha256.Sum256([]byte(sealScript))
	return "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
}

// ShellCSP is the policy of a sealed file.
func ShellCSP() string {
	return "default-src 'none'; script-src " + ScriptHash() + "; style-src 'unsafe-inline'; img-src data:; base-uri 'none'; form-action 'none'"
}

const shellCSS = `.gate{font:16px/1.6 system-ui,-apple-system,"Segoe UI","Hiragino Sans","Noto Sans JP",sans-serif;color:#222;max-width:34rem;margin:15vh auto;padding:0 1.25rem}
.gate-t{font-weight:600}.gate input{font:inherit;padding:.35rem .5rem;margin:.25rem .5rem .25rem 0}.gate button{font:inherit;padding:.35rem .9rem}
#msg{color:#a1260d}`

// Seal encrypts a document from Build into the published shell. Without a password the
// returned key (base64url, 32 bytes) belongs in the reader's URL as #k=<key>.
func Seal(plain []byte, opt SealOptions) (html []byte, key string, err error) {
	title, css, body, ok := parts(plain)
	if !ok {
		return nil, "", errors.New("share: not a document from Build")
	}
	js, err := json.Marshal(payload{Title: title, CSS: css, Body: body, Lang: lang(plain)})
	if err != nil {
		return nil, "", err
	}
	var gz bytes.Buffer
	zw, _ := gzip.NewWriterLevel(&gz, gzip.BestCompression)
	if _, err := zw.Write(js); err != nil {
		return nil, "", err
	}
	if err := zw.Close(); err != nil {
		return nil, "", err
	}
	var k, salt []byte
	iter := 0
	if opt.Password == "" {
		k = make([]byte, 32)
		rand.Read(k)
		key = base64.RawURLEncoding.EncodeToString(k)
	} else {
		iter = opt.Iterations
		if iter <= 0 {
			iter = DefaultIterations
		}
		salt = make([]byte, 16)
		rand.Read(salt)
		if k, err = pbkdf2.Key(sha256.New, opt.Password, salt, iter, 32); err != nil {
			return nil, "", err
		}
	}
	blk, err := aes.NewCipher(k)
	if err != nil {
		return nil, "", err
	}
	g, err := cipher.NewGCM(blk)
	if err != nil {
		return nil, "", err
	}
	nonce := make([]byte, g.NonceSize())
	rand.Read(nonce)
	ct := g.Seal(nonce, nonce, gz.Bytes(), nil)

	var b bytes.Buffer
	b.WriteString("<!doctype html>\n<html>\n<head>\n<meta charset=\"utf-8\">\n")
	b.WriteString(`<meta name="viewport" content="width=device-width, initial-scale=1">` + "\n")
	b.WriteString(`<meta http-equiv="Content-Security-Policy" content="` + ShellCSP() + `">` + "\n")
	b.WriteString(`<meta name="robots" content="noindex,nofollow">` + "\n")
	b.WriteString(`<meta name="referrer" content="no-referrer">` + "\n")
	b.WriteString("<title>Shared snapshot</title>\n<style>\n" + shellCSS + "\n</style>\n</head>\n<body>\n")
	b.WriteString(`<div class="gate"><p class="gate-t">Encrypted snapshot / 暗号化されたスナップショット</p>` + "\n")
	b.WriteString(`<form id="pw" hidden><label>Password / パスワード <input name="password" type="password" autocomplete="current-password" required></label><button>Open / 開く</button></form>` + "\n")
	b.WriteString(`<p id="msg" role="alert" hidden></p>` + "\n")
	b.WriteString("<noscript><p>This page needs JavaScript to decrypt. / 復号に JavaScript が要ります。</p></noscript></div>\n")
	mode := "key"
	if opt.Password != "" {
		mode = "password"
	}
	b.WriteString(`<script type="application/octet-stream" id="payload" data-mode="` + mode + `"`)
	if salt != nil {
		b.WriteString(` data-salt="` + base64.RawURLEncoding.EncodeToString(salt) + `" data-iter="` + strconv.Itoa(iter) + `"`)
	}
	b.WriteString(">")
	b.WriteString(base64.StdEncoding.EncodeToString(ct))
	b.WriteString("</script>\n<script>" + sealScript + "</script>\n</body>\n</html>\n")
	return b.Bytes(), key, nil
}
