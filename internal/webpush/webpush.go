// Package webpush sends Web Push messages (DESIGN §31.9): RFC 8291 aes128gcm payload
// encryption and RFC 8292 VAPID, on the standard library.
package webpush

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// RecordSize is the aes128gcm record size of every message; one record carries the
// whole payload.
const RecordSize = 4096

// MaxPayload is the plaintext one record holds: RecordSize less the 86-byte header,
// the 16-byte tag and the delimiter (RFC 8291 §4).
const MaxPayload = 3993

var b64 = base64.RawURLEncoding

// Decode64 reads base64url with or without padding (browsers send it unpadded).
func Decode64(s string) ([]byte, error) {
	s = strings.TrimRight(strings.TrimSpace(s), "=")
	return b64.DecodeString(s)
}

// Subscription is what the browser's PushManager returned.
type Subscription struct {
	Endpoint string
	P256dh   []byte // the user agent's uncompressed P-256 public key, 65 bytes
	Auth     []byte // the authentication secret, 16 bytes
}

// Validate checks the key sizes and that p256dh is a point on the curve.
func (s Subscription) Validate() error {
	if len(s.Auth) != 16 {
		return errors.New("keys.auth must be 16 bytes")
	}
	if _, err := ecdh.P256().NewPublicKey(s.P256dh); err != nil {
		return errors.New("keys.p256dh is not a P-256 public key")
	}
	return nil
}

// Encrypt encrypts plaintext for the subscription (RFC 8291 §3.4), with a fresh salt
// and sender key.
func Encrypt(sub Subscription, plaintext []byte) ([]byte, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return nil, err
	}
	as, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	return encrypt(sub, plaintext, salt, as)
}

func encrypt(sub Subscription, plaintext, salt []byte, as *ecdh.PrivateKey) ([]byte, error) {
	if len(plaintext) > MaxPayload {
		return nil, fmt.Errorf("payload of %d bytes is over %d", len(plaintext), MaxPayload)
	}
	if err := sub.Validate(); err != nil {
		return nil, err
	}
	ua, _ := ecdh.P256().NewPublicKey(sub.P256dh)
	secret, err := as.ECDH(ua)
	if err != nil {
		return nil, err
	}
	asPub := as.PublicKey().Bytes()
	// key_info = "WebPush: info" || 0x00 || ua_public || as_public
	info := append(append([]byte("WebPush: info\x00"), sub.P256dh...), asPub...)
	ikm, err := hkdf.Key(sha256.New, secret, sub.Auth, string(info), 32)
	if err != nil {
		return nil, err
	}
	cek, err := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: aes128gcm\x00", 16)
	if err != nil {
		return nil, err
	}
	nonce, err := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: nonce\x00", 12)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(cek)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	// Header: salt(16) || rs(4) || idlen(1) || keyid (the sender's public key).
	var hdr bytes.Buffer
	hdr.Write(salt)
	_ = binary.Write(&hdr, binary.BigEndian, uint32(RecordSize))
	hdr.WriteByte(byte(len(asPub)))
	hdr.Write(asPub)
	padded := append(append([]byte{}, plaintext...), 0x02) // the last record's delimiter
	return gcm.Seal(hdr.Bytes(), nonce, padded, nil), nil
}

// Decrypt is the user agent's side, for tests and tools.
func Decrypt(ua *ecdh.PrivateKey, auth, body []byte) ([]byte, error) {
	if len(body) < 21 {
		return nil, errors.New("short body")
	}
	salt := body[:16]
	idlen := int(body[20])
	if len(body) < 21+idlen+17 {
		return nil, errors.New("short body")
	}
	asPub, err := ecdh.P256().NewPublicKey(body[21 : 21+idlen])
	if err != nil {
		return nil, err
	}
	secret, err := ua.ECDH(asPub)
	if err != nil {
		return nil, err
	}
	info := append(append([]byte("WebPush: info\x00"), ua.PublicKey().Bytes()...), asPub.Bytes()...)
	ikm, _ := hkdf.Key(sha256.New, secret, auth, string(info), 32)
	cek, _ := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: aes128gcm\x00", 16)
	nonce, _ := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: nonce\x00", 12)
	block, _ := aes.NewCipher(cek)
	gcm, _ := cipher.NewGCM(block)
	pt, err := gcm.Open(nil, nonce, body[21+idlen:], nil)
	if err != nil {
		return nil, err
	}
	i := bytes.LastIndexByte(pt, 0x02)
	if i < 0 || len(bytes.Trim(pt[i+1:], "\x00")) != 0 {
		return nil, errors.New("bad padding")
	}
	return pt[:i], nil
}

// --- VAPID (RFC 8292)

// Keys is the hub's VAPID key pair.
type Keys struct {
	Private *ecdsa.PrivateKey
}

// GenerateKeys makes a new P-256 key pair.
func GenerateKeys() (*Keys, error) {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	return &Keys{Private: k}, nil
}

// PublicKey is the uncompressed public key in base64url, the browser's
// applicationServerKey and the "k" parameter.
func (k *Keys) PublicKey() string {
	pub, _ := k.Private.PublicKey.ECDH()
	return b64.EncodeToString(pub.Bytes())
}

// MarshalPEM is the private key as a PKCS#8 PEM block.
func (k *Keys) MarshalPEM() ([]byte, error) {
	der, err := x509.MarshalPKCS8PrivateKey(k.Private)
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), nil
}

// ParsePEM reads MarshalPEM's output.
func ParsePEM(b []byte) (*Keys, error) {
	blk, _ := pem.Decode(b)
	if blk == nil {
		return nil, errors.New("no PEM block")
	}
	k, err := x509.ParsePKCS8PrivateKey(blk.Bytes)
	if err != nil {
		return nil, err
	}
	ek, ok := k.(*ecdsa.PrivateKey)
	if !ok || ek.Curve != elliptic.P256() {
		return nil, errors.New("not a P-256 key")
	}
	return &Keys{Private: ek}, nil
}

// JWTTTL is the lifetime of a VAPID token (RFC 8292 allows at most 24 hours).
const JWTTTL = 12 * time.Hour

// Audience is the origin of an endpoint, the JWT's "aud".
func Audience(endpoint string) (string, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", errors.New("bad endpoint")
	}
	return u.Scheme + "://" + u.Host, nil
}

// JWT signs the VAPID token for an endpoint's origin (ES256, raw r||s signature).
func (k *Keys) JWT(aud, subject string, now time.Time) (string, error) {
	h, _ := json.Marshal(map[string]string{"typ": "JWT", "alg": "ES256"})
	c, _ := json.Marshal(map[string]any{"aud": aud, "exp": now.Add(JWTTTL).Unix(), "sub": subject})
	signing := b64.EncodeToString(h) + "." + b64.EncodeToString(c)
	sum := sha256.Sum256([]byte(signing))
	r, s, err := ecdsa.Sign(rand.Reader, k.Private, sum[:])
	if err != nil {
		return "", err
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return signing + "." + b64.EncodeToString(sig), nil
}

// Authorization is the request's Authorization header value (RFC 8292 §3).
func (k *Keys) Authorization(endpoint, subject string, now time.Time) (string, error) {
	aud, err := Audience(endpoint)
	if err != nil {
		return "", err
	}
	t, err := k.JWT(aud, subject, now)
	if err != nil {
		return "", err
	}
	return "vapid t=" + t + ", k=" + k.PublicKey(), nil
}

// VerifyJWT checks an ES256 token against a base64url public key and returns its
// claims (for tests and the fake push service).
func VerifyJWT(token, pubKey string) (map[string]any, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, errors.New("not a JWT")
	}
	var hdr map[string]string
	hb, err := b64.DecodeString(parts[0])
	if err != nil || json.Unmarshal(hb, &hdr) != nil || hdr["alg"] != "ES256" || hdr["typ"] != "JWT" {
		return nil, errors.New("bad header")
	}
	pb, err := Decode64(pubKey)
	if err != nil {
		return nil, err
	}
	x, y := elliptic.Unmarshal(elliptic.P256(), pb) //nolint:staticcheck // the uncompressed point form is what VAPID uses
	if x == nil {
		return nil, errors.New("bad public key")
	}
	sig, err := b64.DecodeString(parts[2])
	if err != nil || len(sig) != 64 {
		return nil, errors.New("bad signature encoding")
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	pk := &ecdsa.PublicKey{Curve: elliptic.P256(), X: x, Y: y}
	if !ecdsa.Verify(pk, sum[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
		return nil, errors.New("signature does not verify")
	}
	var claims map[string]any
	cb, err := b64.DecodeString(parts[1])
	if err != nil || json.Unmarshal(cb, &claims) != nil {
		return nil, errors.New("bad claims")
	}
	return claims, nil
}

// --- sending

// Message is one push.
type Message struct {
	Payload []byte
	TTL     time.Duration // how long the push service keeps an undelivered message
	Urgency string        // very-low | low | normal | high; "" = normal
	Topic   string        // replaces an undelivered message with the same topic
}

// Result of one send.
type Result struct {
	Status int
	// Gone: the push service reports the subscription as expired (404 or 410).
	Gone bool
	// Retry: a later attempt may succeed (429, 5xx, a transport error).
	Retry      bool
	RetryAfter time.Duration
	Err        error
}

// Send encrypts and posts one message. client should refuse private addresses.
func (k *Keys) Send(ctx context.Context, client *http.Client, sub Subscription, subject string, m Message) Result {
	body, err := Encrypt(sub, m.Payload)
	if err != nil {
		return Result{Err: err}
	}
	auth, err := k.Authorization(sub.Endpoint, subject, time.Now())
	if err != nil {
		return Result{Err: err}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, sub.Endpoint, bytes.NewReader(body))
	if err != nil {
		return Result{Err: err}
	}
	ttl := int(m.TTL / time.Second)
	if ttl <= 0 {
		ttl = 3600
	}
	req.Header.Set("Content-Encoding", "aes128gcm")
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("TTL", strconv.Itoa(ttl))
	req.Header.Set("Authorization", auth)
	if m.Urgency != "" {
		req.Header.Set("Urgency", m.Urgency)
	}
	if m.Topic != "" {
		req.Header.Set("Topic", m.Topic)
	}
	resp, err := client.Do(req)
	if err != nil {
		return Result{Err: err, Retry: ctx.Err() == nil}
	}
	defer resp.Body.Close()
	msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	r := Result{Status: resp.StatusCode}
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return r
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone:
		r.Gone = true
	case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
		r.Retry = true
		if s, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && s > 0 {
			r.RetryAfter = time.Duration(s) * time.Second
		}
	}
	r.Err = fmt.Errorf("push service answered %d %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	return r
}
