package alerts

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// SignatureHeader carries t=<unix seconds>,v1=<hex HMAC-SHA256(key, t + "." + body)>. The time is
// signed too and must be within 5 minutes, so a captured alert can't be replayed later.
const SignatureHeader = "X-Alert-Signature"

const tolerance = 5 * time.Minute

// Verify checks an alert webhook against any of the keys (newest first, so a key can rotate).
func Verify(header http.Header, body []byte, keys [][]byte, now time.Time) error {
	parts := map[string]string{}
	for _, part := range strings.Split(header.Get(SignatureHeader), ",") {
		if name, value, ok := strings.Cut(strings.TrimSpace(part), "="); ok {
			parts[name] = value
		}
	}
	if parts["t"] == "" || parts["v1"] == "" {
		return errors.New("missing " + SignatureHeader + " (t=...,v1=...)")
	}
	seconds, err := strconv.ParseInt(parts["t"], 10, 64)
	if err != nil {
		return errors.New("the signature time isn't unix seconds")
	}
	if gap := now.Sub(time.Unix(seconds, 0)); gap > tolerance || gap < -tolerance {
		return errors.New("the signature time is more than 5 minutes from now")
	}
	for _, key := range keys {
		if hmac.Equal([]byte(parts["v1"]), []byte(sign(key, parts["t"], body))) {
			return nil
		}
	}
	return errors.New("the signature doesn't match")
}

func sign(key []byte, t string, body []byte) string {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(t + "."))
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

// Sign is the header value a sender computes, for the simulator, tests and the partner guide.
func Sign(key []byte, body []byte, at time.Time) string {
	t := strconv.FormatInt(at.Unix(), 10)
	return "t=" + t + ",v1=" + sign(key, t, body)
}
