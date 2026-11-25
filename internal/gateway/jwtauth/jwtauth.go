// Package jwtauth verifies and signs RS256 JSON Web Tokens with the
// standard library only. Webhook gateways use it to check the bearer
// tokens Microsoft Bot Framework and Google Chat attach to inbound
// requests (keys fetched at runtime from the vendor's JWKS / X.509
// endpoint and cached), and to sign service-account assertions.
package jwtauth

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Key is one RSA verification key plus its Bot Framework endorsements
// (channel IDs the key may sign for; empty for other vendors).
type Key struct {
	ID           string
	Public       *rsa.PublicKey
	Endorsements []string
}

// KeySet fetches and caches verification keys.
//
// Format "jwks" expects {"keys":[{"kty":"RSA","kid","n","e","endorsements"}]};
// "x509" expects {"<kid>":"-----BEGIN CERTIFICATE-----..."} (Google's
// service-account metadata endpoints). With MetadataURL set, the JWKS URL
// is read from the OpenID configuration's "jwks_uri" first.
type KeySet struct {
	URL         string
	MetadataURL string
	Format      string // "jwks" (default) | "x509"
	Client      *http.Client
	// TTL is how long fetched keys are trusted (default 24h, the Bot
	// Framework maximum). An unknown kid forces a refetch at most once
	// per MinRefetch (default 1 min).
	TTL        time.Duration
	MinRefetch time.Duration

	mu        sync.Mutex
	keys      map[string]Key
	fetched   time.Time
	lastTried time.Time
}

func (ks *KeySet) client() *http.Client {
	if ks.Client != nil {
		return ks.Client
	}
	return &http.Client{Timeout: 15 * time.Second}
}

// Lookup returns the key with id kid, fetching keys when the cache is
// empty, stale, or does not know kid.
func (ks *KeySet) Lookup(ctx context.Context, kid string) (Key, error) {
	ks.mu.Lock()
	defer ks.mu.Unlock()
	ttl := ks.TTL
	if ttl <= 0 {
		ttl = 24 * time.Hour
	}
	minRe := ks.MinRefetch
	if minRe <= 0 {
		minRe = time.Minute
	}
	k, ok := ks.keys[kid]
	stale := time.Since(ks.fetched) > ttl
	if ok && !stale {
		return k, nil
	}
	if ks.keys == nil || stale || time.Since(ks.lastTried) >= minRe {
		ks.lastTried = time.Now()
		keys, err := ks.fetch(ctx)
		if err != nil {
			if ok {
				// Keep using a cached key through a transient fetch error.
				return k, nil
			}
			return Key{}, err
		}
		ks.keys, ks.fetched = keys, time.Now()
		k, ok = keys[kid]
	}
	if !ok {
		return Key{}, fmt.Errorf("jwt: unknown signing key %q", kid)
	}
	return k, nil
}

func (ks *KeySet) getJSON(ctx context.Context, url string, v any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := ks.client().Do(req)
	if err != nil {
		return fmt.Errorf("jwt: fetch keys: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("jwt: fetch %s: HTTP %d", url, resp.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(v)
}

func (ks *KeySet) fetch(ctx context.Context) (map[string]Key, error) {
	url := ks.URL
	if ks.MetadataURL != "" {
		var meta struct {
			JWKSURI string `json:"jwks_uri"`
		}
		if err := ks.getJSON(ctx, ks.MetadataURL, &meta); err != nil {
			return nil, err
		}
		if !strings.HasPrefix(meta.JWKSURI, "https://") && !strings.HasPrefix(meta.JWKSURI, "http://") {
			return nil, errors.New("jwt: OpenID metadata has no jwks_uri")
		}
		url = meta.JWKSURI
	}
	if url == "" {
		return nil, errors.New("jwt: no key URL configured")
	}
	out := map[string]Key{}
	if ks.Format == "x509" {
		var certs map[string]string
		if err := ks.getJSON(ctx, url, &certs); err != nil {
			return nil, err
		}
		for kid, p := range certs {
			block, _ := pem.Decode([]byte(p))
			if block == nil {
				continue
			}
			cert, err := x509.ParseCertificate(block.Bytes)
			if err != nil {
				continue
			}
			if pub, ok := cert.PublicKey.(*rsa.PublicKey); ok {
				out[kid] = Key{ID: kid, Public: pub}
			}
		}
	} else {
		var set struct {
			Keys []struct {
				Kty          string   `json:"kty"`
				Kid          string   `json:"kid"`
				N            string   `json:"n"`
				E            string   `json:"e"`
				Endorsements []string `json:"endorsements"`
			} `json:"keys"`
		}
		if err := ks.getJSON(ctx, url, &set); err != nil {
			return nil, err
		}
		for _, k := range set.Keys {
			if k.Kty != "RSA" || k.Kid == "" {
				continue
			}
			nb, err1 := base64.RawURLEncoding.DecodeString(strings.TrimRight(k.N, "="))
			eb, err2 := base64.RawURLEncoding.DecodeString(strings.TrimRight(k.E, "="))
			if err1 != nil || err2 != nil || len(nb) == 0 || len(eb) == 0 || len(eb) > 4 {
				continue
			}
			e := 0
			for _, b := range eb {
				e = e<<8 | int(b)
			}
			out[k.Kid] = Key{
				ID:           k.Kid,
				Public:       &rsa.PublicKey{N: new(big.Int).SetBytes(nb), E: e},
				Endorsements: k.Endorsements,
			}
		}
	}
	if len(out) == 0 {
		return nil, errors.New("jwt: key endpoint returned no usable RSA keys")
	}
	return out, nil
}

// Claims is a decoded JWT payload.
type Claims map[string]any

// String returns a string claim ("" if missing or not a string).
func (c Claims) String(name string) string {
	s, _ := c[name].(string)
	return s
}

// Bool returns a boolean claim, accepting true and "true".
func (c Claims) Bool(name string) bool {
	switch v := c[name].(type) {
	case bool:
		return v
	case string:
		return v == "true"
	}
	return false
}

// Audiences returns the aud claim as a list (it may be a string or array).
func (c Claims) Audiences() []string {
	switch v := c["aud"].(type) {
	case string:
		return []string{v}
	case []any:
		var out []string
		for _, a := range v {
			if s, ok := a.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

func (c Claims) unix(name string) (time.Time, bool) {
	switch v := c[name].(type) {
	case float64:
		return time.Unix(int64(v), 0), true
	case json.Number:
		n, err := v.Int64()
		return time.Unix(n, 0), err == nil
	}
	return time.Time{}, false
}

// Options are the checks Verify applies after the signature.
type Options struct {
	Issuers   []string // iss must equal one of these
	Audiences []string // aud must contain one of these
	// Skew is the allowed clock skew (default 5 minutes).
	Skew time.Duration
	// Now overrides the clock (tests).
	Now func() time.Time
	// CheckKey, when set, can reject a valid key (Bot Framework
	// endorsements).
	CheckKey func(Key) error
}

// Verify checks an RS256 compact JWT against ks and opts and returns its
// claims. exp is required; nbf and iat are honoured when present.
func Verify(ctx context.Context, token string, ks *KeySet, opts Options) (Claims, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, errors.New("jwt: malformed token")
	}
	hb, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return nil, errors.New("jwt: malformed header")
	}
	var hdr struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
	}
	if err := json.Unmarshal(hb, &hdr); err != nil {
		return nil, errors.New("jwt: malformed header")
	}
	if hdr.Alg != "RS256" {
		return nil, fmt.Errorf("jwt: algorithm %q not allowed", hdr.Alg)
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return nil, errors.New("jwt: malformed signature")
	}
	key, err := ks.Lookup(ctx, hdr.Kid)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(key.Public, crypto.SHA256, sum[:], sig); err != nil {
		return nil, errors.New("jwt: bad signature")
	}
	if opts.CheckKey != nil {
		if err := opts.CheckKey(key); err != nil {
			return nil, err
		}
	}
	pb, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, errors.New("jwt: malformed payload")
	}
	var claims Claims
	if err := json.Unmarshal(pb, &claims); err != nil {
		return nil, errors.New("jwt: malformed payload")
	}
	now := time.Now()
	if opts.Now != nil {
		now = opts.Now()
	}
	skew := opts.Skew
	if skew <= 0 {
		skew = 5 * time.Minute
	}
	exp, ok := claims.unix("exp")
	if !ok {
		return nil, errors.New("jwt: no exp claim")
	}
	if now.After(exp.Add(skew)) {
		return nil, errors.New("jwt: token expired")
	}
	if nbf, ok := claims.unix("nbf"); ok && now.Add(skew).Before(nbf) {
		return nil, errors.New("jwt: token not yet valid")
	}
	if iat, ok := claims.unix("iat"); ok && now.Add(skew).Before(iat) {
		return nil, errors.New("jwt: token issued in the future")
	}
	if len(opts.Issuers) > 0 && !contains(opts.Issuers, claims.String("iss")) {
		return nil, fmt.Errorf("jwt: issuer %q not accepted", claims.String("iss"))
	}
	if len(opts.Audiences) > 0 {
		match := false
		for _, a := range claims.Audiences() {
			if contains(opts.Audiences, a) {
				match = true
				break
			}
		}
		if !match {
			return nil, errors.New("jwt: audience mismatch")
		}
	}
	return claims, nil
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// BearerToken extracts the token from an "Authorization: Bearer x" header.
func BearerToken(r *http.Request) string {
	h := r.Header.Get("Authorization")
	if len(h) > 7 && strings.EqualFold(h[:7], "Bearer ") {
		return strings.TrimSpace(h[7:])
	}
	return ""
}

// SignRS256 returns a compact RS256 JWT for claims. kid may be empty.
func SignRS256(claims any, key *rsa.PrivateKey, kid string) (string, error) {
	hdr := map[string]string{"alg": "RS256", "typ": "JWT"}
	if kid != "" {
		hdr["kid"] = kid
	}
	hb, err := json.Marshal(hdr)
	if err != nil {
		return "", err
	}
	pb, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	signing := base64.RawURLEncoding.EncodeToString(hb) + "." + base64.RawURLEncoding.EncodeToString(pb)
	sum := sha256.Sum256([]byte(signing))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		return "", err
	}
	return signing + "." + base64.RawURLEncoding.EncodeToString(sig), nil
}

// ParseRSAPrivateKey reads a PEM private key (PKCS#8 or PKCS#1).
func ParseRSAPrivateKey(pemText string) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode([]byte(pemText))
	if block == nil {
		return nil, errors.New("private key is not PEM")
	}
	if k, err := x509.ParsePKCS8PrivateKey(block.Bytes); err == nil {
		if rk, ok := k.(*rsa.PrivateKey); ok {
			return rk, nil
		}
		return nil, errors.New("private key is not RSA")
	}
	k, err := x509.ParsePKCS1PrivateKey(block.Bytes)
	if err != nil {
		return nil, errors.New("private key: unsupported format")
	}
	return k, nil
}

// JWK returns the public JWKS entry for key (tests serve fake key sets).
func JWK(kid string, pub *rsa.PublicKey, endorsements ...string) map[string]any {
	e := big.NewInt(int64(pub.E)).Bytes()
	m := map[string]any{
		"kty": "RSA",
		"kid": kid,
		"use": "sig",
		"n":   base64.RawURLEncoding.EncodeToString(pub.N.Bytes()),
		"e":   base64.RawURLEncoding.EncodeToString(e),
	}
	if len(endorsements) > 0 {
		m["endorsements"] = endorsements
	}
	return m
}
