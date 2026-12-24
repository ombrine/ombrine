//go:build linux

package wpt

import (
	"crypto/md5"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"fmt"
	"hash"
	"html"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// subContext is what {{...}} substitutions can see (wptserve pipes.template).
type subContext struct {
	srv    *Server
	req    *http.Request
	scheme string
	vars   map[string]string
}

var templateRe = regexp.MustCompile(`{{([^}]*)}}`)

// subToken is one token of a substitution expression.
type subToken struct {
	kind string // var, ident, index, args
	val  string
	args []string
}

var subTokRe = regexp.MustCompile(`^(?:(\$\w+:)|(\$?\w+)|(\[[^\]]*\])|(\([^)]*\)))`)

func tokenizeSub(s string) []subToken {
	var out []subToken
	for len(s) > 0 && len(out) < 32 {
		m := subTokRe.FindStringSubmatchIndex(s)
		if m == nil {
			break
		}
		tok := s[m[0]:m[1]]
		switch {
		case m[2] >= 0:
			out = append(out, subToken{kind: "var", val: tok[:len(tok)-1]})
		case m[4] >= 0:
			out = append(out, subToken{kind: "ident", val: tok})
		case m[6] >= 0:
			out = append(out, subToken{kind: "index", val: tok[1 : len(tok)-1]})
		case m[8] >= 0:
			inner := tok[1 : len(tok)-1]
			var args []string
			if inner != "" {
				args = regexp.MustCompile(`,\s*`).Split(inner, -1)
			}
			out = append(out, subToken{kind: "args", args: args})
		}
		s = s[m[1]:]
	}
	return out
}

// substitute applies the wptserve template language to content. escape
// is "html" (default) or "none". Unknown expressions are left in place.
func (sc *subContext) substitute(content []byte, escape string) []byte {
	if sc.vars == nil {
		sc.vars = map[string]string{}
	}
	return templateRe.ReplaceAllFunc(content, func(m []byte) []byte {
		expr := string(m[2 : len(m)-2])
		v, ok := sc.eval(expr)
		if !ok {
			return m
		}
		if escape != "none" {
			v = html.EscapeString(v)
		}
		return []byte(v)
	})
}

func (sc *subContext) eval(expr string) (string, bool) {
	toks := tokenizeSub(expr)
	if len(toks) == 0 {
		return "", false
	}
	variable := ""
	if toks[0].kind == "var" {
		variable = toks[0].val
		toks = toks[1:]
		if len(toks) == 0 {
			return "", false
		}
	}
	if toks[0].kind != "ident" {
		return "", false
	}
	field := toks[0].val
	rest := toks[1:]
	hc := sc.srv.hosts
	var val any
	if v, ok := sc.vars[field]; ok {
		val = v
	} else {
		switch field {
		case "host":
			val = BrowserHost
		case "domains":
			val = hc.domains("")
		case "hosts":
			val = map[string]any{"": hc.domains(""), "alt": hc.domains("alt")}
		case "ports":
			val = map[string]any{"http": intsToStrings(hc.ports.HTTP), "https": intsToStrings(hc.ports.HTTPS),
				"ws": intsToStrings(hc.ports.HTTP), "wss": intsToStrings(hc.ports.HTTPS),
				"h2":         intsToStrings(hc.ports.HTTPS[:1]),
				"http-local": intsToStrings(hc.ports.HTTP[:1]), "http-public": intsToStrings(hc.ports.HTTP[1:]),
				"https-local": intsToStrings(hc.ports.HTTPS[:1]), "https-public": intsToStrings(hc.ports.HTTPS[1:])}
		case "location":
			host := sc.req.Host
			hn, port := splitHostPort(host, sc.scheme)
			q := "?" + sc.req.URL.RawQuery
			val = map[string]string{
				"server": sc.scheme + "://" + hn + ":" + port, "scheme": sc.scheme,
				"host": hn + ":" + port, "hostname": hn, "port": port,
				"path": sc.req.URL.Path, "pathname": sc.req.URL.Path, "query": q,
			}
		case "headers":
			val = headerMap(sc.req.Header)
		case "GET":
			m := map[string]string{}
			for k, vs := range sc.req.URL.Query() {
				if len(vs) > 0 {
					m[k] = vs[0]
				}
			}
			val = m
		case "url_base":
			val = "/"
		case "uuid":
			val = func([]string) (string, bool) { return newUUID(), true }
		case "file_hash":
			val = func(a []string) (string, bool) { return sc.fileHash(a) }
		case "fs_path":
			val = func(a []string) (string, bool) {
				if len(a) != 1 {
					return "", false
				}
				p, ok := sc.fsPath(a[0])
				return p, ok
			}
		case "header_or_default":
			val = func(a []string) (string, bool) {
				if len(a) != 2 {
					return "", false
				}
				if v := sc.req.Header.Get(a[0]); v != "" || len(sc.req.Header.Values(a[0])) > 0 {
					return v, true
				}
				return a[1], true
			}
		default:
			return "", false
		}
	}
	for _, t := range rest {
		switch t.kind {
		case "index":
			switch m := val.(type) {
			case map[string]any:
				v, ok := m[t.val]
				if !ok {
					return "", false
				}
				val = v
			case map[string]string:
				v, ok := m[t.val]
				if !ok && field == "headers" {
					v, ok = m[strings.ToLower(t.val)]
				}
				if !ok && field == "GET" {
					v, ok = "", true // wptserve's FirstWrapper: a missing parameter is ""
				}
				if !ok {
					return "", false
				}
				val = v
			case []string:
				i, err := strconv.Atoi(t.val)
				if err != nil || i < 0 || i >= len(m) {
					return "", false
				}
				val = m[i]
			default:
				return "", false
			}
		case "args":
			f, ok := val.(func([]string) (string, bool))
			if !ok {
				return "", false
			}
			s, ok := f(t.args)
			if !ok {
				return "", false
			}
			val = s
		default:
			return "", false
		}
	}
	s, ok := val.(string)
	if !ok {
		return "", false
	}
	if variable != "" {
		sc.vars[variable] = s
	}
	return s, true
}

func intsToStrings(v []int) []string {
	out := make([]string, len(v))
	for i, n := range v {
		out[i] = strconv.Itoa(n)
	}
	return out
}

func headerMap(h http.Header) map[string]string {
	m := map[string]string{}
	for k, vs := range h {
		m[strings.ToLower(k)] = strings.Join(vs, ", ")
	}
	return m
}

func splitHostPort(host, scheme string) (string, string) {
	if i := strings.LastIndexByte(host, ':'); i >= 0 && !strings.Contains(host[i:], "]") {
		return host[:i], host[i+1:]
	}
	if scheme == "https" {
		return host, "443"
	}
	return host, "80"
}

func newUUID() string {
	var b [16]byte
	rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// fsPath resolves a path relative to the request's directory (or the
// root when absolute) inside the WPT tree.
func (sc *subContext) fsPath(p string) (string, bool) {
	var rel string
	if strings.HasPrefix(p, "/") {
		rel = p
	} else {
		rel = path.Join(path.Dir(sc.req.URL.Path), p)
	}
	return sc.srv.resolve(rel)
}

func (sc *subContext) fileHash(a []string) (string, bool) {
	if len(a) != 2 {
		return "", false
	}
	var h hash.Hash
	switch a[0] {
	case "md5":
		h = md5.New()
	case "sha1":
		h = sha1.New()
	case "sha224":
		h = sha256.New224()
	case "sha256":
		h = sha256.New()
	case "sha384":
		h = sha512.New384()
	case "sha512":
		h = sha512.New()
	default:
		return "", false
	}
	fp, ok := sc.srv.resolve("/" + strings.TrimPrefix(a[1], "/"))
	if !ok {
		return "", false
	}
	b, err := os.ReadFile(fp)
	if err != nil {
		return "", false
	}
	h.Write(b)
	return base64.StdEncoding.EncodeToString(h.Sum(nil)), true
}

// resolve maps a URL path to a file inside the root; false if it escapes.
func (s *Server) resolve(urlPath string) (string, bool) {
	clean := path.Clean("/" + urlPath)
	if strings.Contains(clean, "\x00") {
		return "", false
	}
	return filepath.Join(s.Root, filepath.FromSlash(clean)), true
}
