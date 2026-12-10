package processor

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// scheme is how one processor signs its webhooks. Every scheme takes several keys, so a key can
// be rotated without a window where the processor's callbacks are refused.
type scheme interface {
	verify(header http.Header, body []byte, keys [][]byte, now time.Time) error
	sign(body []byte, key []byte, now time.Time) ([]byte, http.Header, error)
	describe() string
}

func mac(key []byte, parts ...string) string {
	h := hmac.New(sha256.New, key)
	for _, part := range parts {
		h.Write([]byte(part))
	}
	return hex.EncodeToString(h.Sum(nil))
}

func anyKeyMatches(keys [][]byte, signature string, compute func(key []byte) string) bool {
	matched := false
	for _, key := range keys {
		// Every key is tried, so the time taken doesn't say which one matched.
		if hmac.Equal([]byte(signature), []byte(compute(key))) {
			matched = true
		}
	}
	return matched
}

// bodyHMAC: hex(HMAC-SHA256(key, raw body)) in one header. No timestamp, so a replayed body is
// caught by its event ID instead.
type bodyHMAC struct{ header string }

func (s bodyHMAC) describe() string {
	return "hex HMAC-SHA256 of the raw body, in " + s.header
}

func (s bodyHMAC) verify(header http.Header, body []byte, keys [][]byte, _ time.Time) error {
	signature := header.Get(s.header)
	if signature == "" {
		return signatureError{"The " + s.header + " header is missing."}
	}
	if !anyKeyMatches(keys, signature, func(key []byte) string { return mac(key, string(body)) }) {
		return signatureError{"The signature doesn't match any key for this processor."}
	}
	return nil
}

func (s bodyHMAC) sign(body []byte, key []byte, _ time.Time) ([]byte, http.Header, error) {
	header := http.Header{}
	header.Set(s.header, mac(key, string(body)))
	header.Set("Content-Type", "application/json")
	return body, header, nil
}

// timestampedHMAC: "t=<unix seconds>,v1=<hex HMAC-SHA256(key, t + "." + body)>". A timestamp
// outside the tolerance is refused, so a captured webhook can't be replayed later.
type timestampedHMAC struct {
	header    string
	tolerance time.Duration
}

func (s timestampedHMAC) describe() string {
	return "t=<unix seconds>,v1=<hex HMAC-SHA256 of t.body> in " + s.header + ", refused outside " +
		s.tolerance.String()
}

func (s timestampedHMAC) verify(header http.Header, body []byte, keys [][]byte, now time.Time) error {
	parts := map[string]string{}
	for _, part := range strings.Split(header.Get(s.header), ",") {
		if name, value, ok := strings.Cut(strings.TrimSpace(part), "="); ok {
			parts[name] = value
		}
	}
	if parts["t"] == "" || parts["v1"] == "" {
		return signatureError{"The " + s.header + " header needs t= and v1=."}
	}
	seconds, err := strconv.ParseInt(parts["t"], 10, 64)
	if err != nil {
		return signatureError{"The signature timestamp isn't unix seconds."}
	}
	if gap := now.Sub(time.Unix(seconds, 0)); gap > s.tolerance || gap < -s.tolerance {
		return signatureError{"The signature timestamp is stale: more than " + s.tolerance.String() + " from now."}
	}
	if !anyKeyMatches(keys, parts["v1"], func(key []byte) string { return mac(key, parts["t"], ".", string(body)) }) {
		return signatureError{"The signature doesn't match any key for this processor."}
	}
	return nil
}

func (s timestampedHMAC) sign(body []byte, key []byte, now time.Time) ([]byte, http.Header, error) {
	t := strconv.FormatInt(now.Unix(), 10)
	header := http.Header{}
	header.Set(s.header, "t="+t+",v1="+mac(key, t, ".", string(body)))
	header.Set("Content-Type", "application/json")
	return body, header, nil
}

// formHMAC: the signature is itself a form parameter, the HMAC of every other parameter sorted
// by name as name=value joined with "&", with a timestamp parameter checked like timestampedHMAC.
type formHMAC struct {
	param, timestampParam string
	tolerance             time.Duration
}

func (s formHMAC) describe() string {
	return "a " + s.param + " parameter: hex HMAC-SHA256 of the other parameters sorted by name, with " +
		s.timestampParam + " refused outside " + s.tolerance.String()
}

func canonicalForm(form url.Values, skip string) string {
	names := make([]string, 0, len(form))
	for name := range form {
		if name != skip {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	pairs := make([]string, 0, len(names))
	for _, name := range names {
		pairs = append(pairs, name+"="+form.Get(name))
	}
	return strings.Join(pairs, "&")
}

func (s formHMAC) verify(_ http.Header, body []byte, keys [][]byte, now time.Time) error {
	form, err := url.ParseQuery(string(body))
	if err != nil {
		return signatureError{"The body isn't form-encoded."}
	}
	signature := form.Get(s.param)
	if signature == "" {
		return signatureError{"The " + s.param + " parameter is missing."}
	}
	seconds, err := strconv.ParseInt(form.Get(s.timestampParam), 10, 64)
	if err != nil {
		return signatureError{"The " + s.timestampParam + " parameter isn't unix seconds."}
	}
	if gap := now.Sub(time.Unix(seconds, 0)); gap > s.tolerance || gap < -s.tolerance {
		return signatureError{"The signature timestamp is stale: more than " + s.tolerance.String() + " from now."}
	}
	signed := canonicalForm(form, s.param)
	if !anyKeyMatches(keys, signature, func(key []byte) string { return mac(key, signed) }) {
		return signatureError{"The signature doesn't match any key for this processor."}
	}
	return nil
}

func (s formHMAC) sign(body []byte, key []byte, now time.Time) ([]byte, http.Header, error) {
	form, err := url.ParseQuery(string(body))
	if err != nil {
		return nil, nil, err
	}
	form.Set(s.timestampParam, strconv.FormatInt(now.Unix(), 10))
	form.Del(s.param)
	form.Set(s.param, mac(key, canonicalForm(form, s.param)))
	header := http.Header{}
	header.Set("Content-Type", "application/x-www-form-urlencoded")
	return []byte(form.Encode()), header, nil
}
