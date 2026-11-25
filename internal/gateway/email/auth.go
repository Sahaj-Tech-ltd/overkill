package email

import (
	"strings"
)

// authResult is one "method=result prop=value ..." clause of an
// Authentication-Results header (RFC 8601).
type authResult struct {
	Method string            // "dmarc", "dkim", "spf", ...
	Result string            // "pass", "fail", ...
	Props  map[string]string // "header.d" -> "example.com", lower-cased values
}

// parseAuthResults parses an Authentication-Results header value into its
// authserv-id and result clauses. Comments are removed first; quoted
// strings may contain ';'.
func parseAuthResults(v string) (servID string, results []authResult) {
	segments := splitOutsideQuotes(stripComments(v), ';')
	if len(segments) == 0 {
		return "", nil
	}
	head := tokens(segments[0])
	if len(head) > 0 {
		servID = strings.ToLower(head[0])
	}
	for _, seg := range segments[1:] {
		toks := tokens(seg)
		if len(toks) == 0 {
			continue
		}
		eq := strings.IndexByte(toks[0], '=')
		if eq <= 0 {
			continue // "none" or junk
		}
		method := strings.ToLower(toks[0][:eq])
		if slash := strings.IndexByte(method, '/'); slash >= 0 {
			method = method[:slash] // method-version, e.g. "dkim/1"
		}
		r := authResult{
			Method: strings.TrimSpace(method),
			Result: strings.ToLower(unquote(toks[0][eq+1:])),
			Props:  map[string]string{},
		}
		for _, t := range toks[1:] {
			if i := strings.IndexByte(t, '='); i > 0 {
				key := strings.ToLower(t[:i])
				if _, seen := r.Props[key]; !seen {
					r.Props[key] = strings.ToLower(unquote(t[i+1:]))
				}
			}
		}
		results = append(results, r)
	}
	return servID, results
}

// checkAuth decides whether the receiving server authenticated the From
// domain. It accepts, from the topmost Authentication-Results header:
//   - dmarc=pass (when header.from is present it must equal the From domain)
//   - dkim=pass whose header.d, or the domain of header.i, equals the From domain
//   - spf=pass whose smtp.mailfrom domain equals the From domain
//
// Domains must match exactly (no subdomain or organizational alignment).
// The returned reason explains a rejection in one short phrase.
func checkAuth(header, fromDomain string) (ok bool, reason string) {
	fromDomain = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(fromDomain)), ".")
	if fromDomain == "" {
		return false, "no From domain"
	}
	if strings.TrimSpace(header) == "" {
		return false, "no Authentication-Results header"
	}
	_, results := parseAuthResults(header)
	var seen []string
	for _, r := range results {
		seen = append(seen, r.Method+"="+r.Result)
		if r.Result != "pass" {
			continue
		}
		switch r.Method {
		case "dmarc":
			if hf, ok := r.Props["header.from"]; !ok || domainOf(hf) == fromDomain {
				return true, ""
			}
		case "dkim":
			if domainOf(r.Props["header.d"]) == fromDomain || domainOf(r.Props["header.i"]) == fromDomain {
				return true, ""
			}
		case "spf":
			if domainOf(r.Props["smtp.mailfrom"]) == fromDomain {
				return true, ""
			}
		}
	}
	if len(seen) == 0 {
		return false, "Authentication-Results has no results"
	}
	return false, "no dmarc/dkim/spf pass for " + fromDomain + " (" + strings.Join(seen, " ") + ")"
}

// domainOf returns the lower-cased domain of "user@domain", "@domain" or
// "domain".
func domainOf(v string) string {
	v = strings.ToLower(strings.TrimSpace(v))
	if at := strings.LastIndexByte(v, '@'); at >= 0 {
		v = v[at+1:]
	}
	return strings.TrimSuffix(v, ".")
}

// stripComments removes RFC 5322 comments "(...)", which may nest and may
// contain quoted pairs, while leaving quoted strings intact.
func stripComments(s string) string {
	var b strings.Builder
	depth := 0
	inQuote := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\\' && (inQuote || depth > 0) && i+1 < len(s):
			if depth == 0 {
				b.WriteByte(c)
				b.WriteByte(s[i+1])
			}
			i++
		case inQuote:
			b.WriteByte(c)
			if c == '"' {
				inQuote = false
			}
		case c == '"' && depth == 0:
			inQuote = true
			b.WriteByte(c)
		case c == '(':
			depth++
			b.WriteByte(' ')
		case c == ')' && depth > 0:
			depth--
		case depth > 0:
		case c == '\r' || c == '\n' || c == '\t':
			b.WriteByte(' ')
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

func splitOutsideQuotes(s string, sep byte) []string {
	var out []string
	inQuote := false
	start := 0
	for i := 0; i < len(s); i++ {
		switch {
		case s[i] == '\\' && inQuote:
			i++
		case s[i] == '"':
			inQuote = !inQuote
		case s[i] == sep && !inQuote:
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	return append(out, s[start:])
}

// tokens splits on whitespace outside quoted strings and also separates
// "key = value" written with spaces around '='.
func tokens(s string) []string {
	var raw []string
	var cur strings.Builder
	inQuote := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '"':
			inQuote = !inQuote
			cur.WriteByte(c)
		case (c == ' ' || c == '\t') && !inQuote:
			if cur.Len() > 0 {
				raw = append(raw, cur.String())
				cur.Reset()
			}
		default:
			cur.WriteByte(c)
		}
	}
	if cur.Len() > 0 {
		raw = append(raw, cur.String())
	}
	// Re-join "a", "=", "b" and "a=", "b" / "a", "=b" forms.
	var out []string
	for i := 0; i < len(raw); i++ {
		t := raw[i]
		switch {
		case t == "=" && len(out) > 0 && i+1 < len(raw):
			out[len(out)-1] += "=" + raw[i+1]
			i++
		case strings.HasSuffix(t, "=") && i+1 < len(raw) && !strings.Contains(raw[i+1], "="):
			out = append(out, t+raw[i+1])
			i++
		case strings.HasPrefix(t, "=") && len(out) > 0:
			out[len(out)-1] += t
		default:
			out = append(out, t)
		}
	}
	return out
}

func unquote(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		s = s[1 : len(s)-1]
		s = strings.ReplaceAll(s, `\"`, `"`)
	}
	return s
}
