// Package vwtest brings up a throwaway Vaultwarden server in Docker and fills it the
// way the Bitwarden clients would (client-side encryption), for the integration test of
// the real bw CLI (DESIGN §32.11). Nothing here is used outside tests and tools.
package vwtest

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"strings"
)

// KDFIterations is the PBKDF2 count of the accounts created here (the clients' default).
const KDFIterations = 600000

var b64 = base64.StdEncoding

// masterKey is PBKDF2-SHA256(password, lower(email)).
func masterKey(password, email string) []byte {
	k, err := pbkdf2.Key(sha256.New, password, []byte(strings.ToLower(strings.TrimSpace(email))), KDFIterations, 32)
	if err != nil {
		panic(err)
	}
	return k
}

// passwordHash is what the server stores and the clients send for a password login.
func passwordHash(mk []byte, password string) string {
	h, err := pbkdf2.Key(sha256.New, string(mk), []byte(password), 1, 32)
	if err != nil {
		panic(err)
	}
	return b64.EncodeToString(h)
}

// stretch turns a 32-byte master key into the 64-byte enc+mac key that wraps the user key.
func stretch(mk []byte) []byte {
	enc, err := hkdf.Expand(sha256.New, mk, "enc", 32)
	if err != nil {
		panic(err)
	}
	mac, err := hkdf.Expand(sha256.New, mk, "mac", 32)
	if err != nil {
		panic(err)
	}
	return append(enc, mac...)
}

func randBytes(n int) []byte {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return b
}

// encrypt is a type 2 EncString: AES-256-CBC with HMAC-SHA256 under a 64-byte key.
func encrypt(key, plain []byte) string {
	iv := randBytes(16)
	block, err := aes.NewCipher(key[:32])
	if err != nil {
		panic(err)
	}
	pad := 16 - len(plain)%16
	buf := append(append([]byte{}, plain...), bytes.Repeat([]byte{byte(pad)}, pad)...)
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(buf, buf)
	m := hmac.New(sha256.New, key[32:])
	m.Write(iv)
	m.Write(buf)
	return "2." + b64.EncodeToString(iv) + "|" + b64.EncodeToString(buf) + "|" + b64.EncodeToString(m.Sum(nil))
}

// encStr is encrypt for a string, "" staying null.
func encStr(key []byte, s string) any {
	if s == "" {
		return nil
	}
	return encrypt(key, []byte(s))
}

// decrypt opens a type 2 EncString.
func decrypt(key []byte, s string) ([]byte, error) {
	if !strings.HasPrefix(s, "2.") {
		return nil, errors.New("not a type 2 EncString")
	}
	p := strings.Split(s[2:], "|")
	if len(p) != 3 {
		return nil, errors.New("bad EncString")
	}
	iv, _ := b64.DecodeString(p[0])
	ct, _ := b64.DecodeString(p[1])
	mac, _ := b64.DecodeString(p[2])
	m := hmac.New(sha256.New, key[32:])
	m.Write(iv)
	m.Write(ct)
	if !hmac.Equal(m.Sum(nil), mac) || len(ct)%16 != 0 || len(ct) == 0 {
		return nil, errors.New("EncString MAC mismatch")
	}
	block, _ := aes.NewCipher(key[:32])
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(ct, ct)
	pad := int(ct[len(ct)-1])
	if pad < 1 || pad > 16 {
		return nil, errors.New("bad padding")
	}
	return ct[:len(ct)-pad], nil
}

// rsaWrap is a type 4 EncString: RSA-OAEP-SHA1 of a symmetric key to a public key.
func rsaWrap(pubDER, key []byte) (string, error) {
	pk, err := x509.ParsePKIXPublicKey(pubDER)
	if err != nil {
		return "", err
	}
	rp, ok := pk.(*rsa.PublicKey)
	if !ok {
		return "", errors.New("not an RSA key")
	}
	ct, err := rsa.EncryptOAEP(sha1.New(), rand.Reader, rp, key, nil)
	if err != nil {
		return "", err
	}
	return "4." + b64.EncodeToString(ct), nil
}

// keyPair makes an RSA key pair: the public key's SPKI and the PKCS#8 private key
// encrypted under wrap.
func keyPair(wrap []byte) (pubB64, encPriv string, pubDER []byte, err error) {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return "", "", nil, err
	}
	pubDER, err = x509.MarshalPKIXPublicKey(&k.PublicKey)
	if err != nil {
		return "", "", nil, err
	}
	priv, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		return "", "", nil, err
	}
	return b64.EncodeToString(pubDER), encrypt(wrap, priv), pubDER, nil
}
