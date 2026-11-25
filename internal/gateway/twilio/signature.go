package twilio

import (
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base64"
	"net/url"
	"sort"
	"strings"
)

// Signature computes X-Twilio-Signature for a form-encoded request:
// base64(HMAC-SHA1(authToken, fullURL + every POST parameter name and
// value, sorted by name)). fullURL is the exact URL Twilio requested,
// including the query string.
func Signature(authToken, fullURL string, form url.Values) string {
	var b strings.Builder
	b.WriteString(fullURL)
	keys := make([]string, 0, len(form))
	for k := range form {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		vals := append([]string(nil), form[k]...)
		sort.Strings(vals)
		for _, v := range vals {
			b.WriteString(k)
			b.WriteString(v)
		}
	}
	mac := hmac.New(sha1.New, []byte(authToken))
	mac.Write([]byte(b.String()))
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

// ValidSignature reports whether sig matches fullURL and form. Like
// Twilio's own validators it also accepts the URL with the default https
// port added or removed, since proxies differ in how they report it.
func ValidSignature(authToken, sig, fullURL string, form url.Values) bool {
	if sig == "" || authToken == "" {
		return false
	}
	for _, u := range urlVariants(fullURL) {
		if hmac.Equal([]byte(sig), []byte(Signature(authToken, u, form))) {
			return true
		}
	}
	return false
}

func urlVariants(raw string) []string {
	out := []string{raw}
	u, err := url.Parse(raw)
	if err != nil {
		return out
	}
	switch {
	case u.Scheme == "https" && u.Port() == "":
		v := *u
		v.Host = u.Host + ":443"
		out = append(out, v.String())
	case u.Scheme == "https" && u.Port() == "443":
		v := *u
		v.Host = u.Hostname()
		out = append(out, v.String())
	}
	return out
}
