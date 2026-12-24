package fill

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base32"
	"encoding/binary"
	"hash"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// totpParams is a parsed TOTP field: an otpauth:// URI or a bare base32 seed, the forms
// Bitwarden stores. Steam codes are not computed here (the code bw gave is used).
type totpParams struct {
	key    []byte
	digits int
	period int64
	alg    func() hash.Hash
}

func (p *totpParams) zero() {
	for i := range p.key {
		p.key[i] = 0
	}
}

// parseTOTP reads seed; ok is false for a form it does not compute. The query of an
// otpauth URI is parsed as a string (Go offers no other way); the key bytes are fresh.
func parseTOTP(seed []byte) (p totpParams, ok bool) {
	p = totpParams{digits: 6, period: 30, alg: sha1.New}
	s := bytes.TrimSpace(seed)
	var secret []byte
	if bytes.HasPrefix(bytes.ToLower(s), []byte("otpauth://totp/")) {
		u, err := url.Parse(string(s))
		if err != nil {
			return p, false
		}
		q := u.Query()
		secret = []byte(q.Get("secret"))
		if d, err := strconv.Atoi(q.Get("digits")); err == nil && d >= 6 && d <= 10 {
			p.digits = d
		}
		if n, err := strconv.ParseInt(q.Get("period"), 10, 64); err == nil && n >= 1 && n <= 300 {
			p.period = n
		}
		switch strings.ToUpper(q.Get("algorithm")) {
		case "", "SHA1":
		case "SHA256":
			p.alg = sha256.New
		case "SHA512":
			p.alg = sha512.New
		default:
			return p, false
		}
	} else if bytes.Contains(s, []byte("://")) {
		return p, false // steam:// and anything else
	} else {
		secret = append([]byte{}, s...)
	}
	clean := make([]byte, 0, len(secret))
	for _, c := range secret {
		switch {
		case c == ' ' || c == '-' || c == '=':
		case c >= 'a' && c <= 'z':
			clean = append(clean, c-32)
		default:
			clean = append(clean, c)
		}
	}
	for i := range secret {
		secret[i] = 0
	}
	key := make([]byte, base32.StdEncoding.WithPadding(base32.NoPadding).DecodedLen(len(clean)))
	n, err := base32.StdEncoding.WithPadding(base32.NoPadding).Decode(key, clean)
	for i := range clean {
		clean[i] = 0
	}
	if err != nil || n == 0 {
		return p, false
	}
	p.key = key[:n]
	return p, true
}

// code is the RFC 6238 code at t, as fresh bytes.
func (p totpParams) code(t time.Time) []byte {
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], uint64(t.Unix()/p.period))
	m := hmac.New(p.alg, p.key)
	m.Write(msg[:])
	sum := m.Sum(nil)
	off := sum[len(sum)-1] & 0x0f
	v := uint64(binary.BigEndian.Uint32(sum[off:off+4]) & 0x7fffffff)
	mod := uint64(1)
	for i := 0; i < p.digits; i++ {
		mod *= 10
	}
	out := make([]byte, p.digits)
	v %= mod
	for i := p.digits - 1; i >= 0; i-- {
		out[i] = byte('0' + v%10)
		v /= 10
	}
	for i := range sum {
		sum[i] = 0
	}
	return out
}

// currentTOTP computes the code for seed at t; nil when the seed is not computable.
func currentTOTP(seed []byte, t time.Time) []byte {
	p, ok := parseTOTP(seed)
	if !ok {
		return nil
	}
	defer p.zero()
	return p.code(t)
}
