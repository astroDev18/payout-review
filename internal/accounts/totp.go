package accounts

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1" //nolint:gosec // RFC 6238 TOTP is defined over HMAC-SHA1; authenticator apps expect it.
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"fmt"
	"net/url"
	"strings"
	"time"
)

// TOTP follows RFC 6238 with the parameters every authenticator app uses: HMAC-SHA1, six digits,
// a 30-second step, and one step of drift either way.
const (
	totpDigits = 6
	totpStep   = 30 * time.Second
	totpDrift  = 1
)

var b32 = base32.StdEncoding.WithPadding(base32.NoPadding)

// NewSecret is 20 random bytes, base32: what an authenticator app is given.
func NewSecret() (string, error) {
	raw := make([]byte, 20)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return b32.EncodeToString(raw), nil
}

// OTPAuthURI is the link an authenticator app reads (typed in, or shown as a QR code).
func OTPAuthURI(issuer, account, secret string) string {
	label := url.PathEscape(issuer + ":" + account)
	q := url.Values{"secret": {secret}, "issuer": {issuer}, "digits": {"6"}, "period": {"30"}}
	return "otpauth://totp/" + label + "?" + q.Encode()
}

// codeAt is the code for one time step.
func codeAt(secret string, step int64) (string, error) {
	key, err := b32.DecodeString(strings.ToUpper(strings.TrimSpace(secret)))
	if err != nil {
		return "", err
	}
	var counter [8]byte
	binary.BigEndian.PutUint64(counter[:], uint64(step))
	mac := hmac.New(sha1.New, key)
	mac.Write(counter[:])
	sum := mac.Sum(nil)
	offset := sum[len(sum)-1] & 0x0f
	value := binary.BigEndian.Uint32(sum[offset:offset+4]) & 0x7fffffff
	return fmt.Sprintf("%06d", value%1_000_000), nil
}

// CodeAt is the code at a moment, for tests and for showing the next one.
func CodeAt(secret string, at time.Time) (string, error) {
	return codeAt(secret, at.Unix()/int64(totpStep/time.Second))
}

// ValidCode checks a code against the steps around now, in constant time.
func ValidCode(secret, code string, now time.Time) bool {
	code = strings.TrimSpace(code)
	if len(code) != totpDigits {
		return false
	}
	step := now.Unix() / int64(totpStep/time.Second)
	ok := false
	for d := int64(-totpDrift); d <= totpDrift; d++ {
		want, err := codeAt(secret, step+d)
		if err == nil && subtle.ConstantTimeCompare([]byte(want), []byte(code)) == 1 {
			ok = true
		}
	}
	return ok
}
