package main

import (
	"fmt"
	"html"
	"io/fs"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

// The policy every page must follow.
const (
	sitePolicy  = "default-src 'none'; style-src 'self'; img-src 'self'; base-uri 'none'; form-action 'none'"
	maxPageSize = 60 << 10 // HTML plus CSS, without images
)

// forbiddenTags may never appear in the output.
var forbiddenTags = map[string]bool{
	"script": true, "iframe": true, "object": true, "embed": true, "frame": true,
	"frameset": true, "applet": true, "form": true, "base": true, "noscript": true,
}

type htmlTag struct {
	name  string
	end   bool
	attrs map[string]string
}

// scanTags is a small tag scanner for the HTML mksite writes (escaped text,
// quoted attributes). It is not a general HTML parser.
func scanTags(s string) []htmlTag {
	var tags []htmlTag
	for i := 0; i < len(s); {
		j := strings.IndexByte(s[i:], '<')
		if j < 0 {
			break
		}
		i += j
		if strings.HasPrefix(s[i:], "<!--") {
			k := strings.Index(s[i+4:], "-->")
			if k < 0 {
				break
			}
			i += 4 + k + 3
			continue
		}
		if strings.HasPrefix(s[i:], "<!") || strings.HasPrefix(s[i:], "<?") {
			k := strings.IndexByte(s[i:], '>')
			if k < 0 {
				break
			}
			i += k + 1
			continue
		}
		i++
		t := htmlTag{attrs: map[string]string{}}
		if i < len(s) && s[i] == '/' {
			t.end = true
			i++
		}
		n := i
		for i < len(s) && (isAlnumByte(s[i]) || s[i] == '-') {
			i++
		}
		t.name = strings.ToLower(s[n:i])
		if t.name == "" {
			continue // a lone '<' in text
		}
		for i < len(s) && s[i] != '>' {
			for i < len(s) && (s[i] == ' ' || s[i] == '\n' || s[i] == '\t' || s[i] == '/' || s[i] == '\r') {
				i++
			}
			a := i
			for i < len(s) && !strings.ContainsRune(" \n\t\r=>/", rune(s[i])) {
				i++
			}
			name := strings.ToLower(s[a:i])
			val := ""
			if i < len(s) && s[i] == '=' {
				i++
				if i < len(s) && (s[i] == '"' || s[i] == '\'') {
					q := s[i]
					k := strings.IndexByte(s[i+1:], q)
					if k < 0 {
						k = len(s) - i - 1
					}
					val = s[i+1 : i+1+k]
					i += k + 2
				} else {
					b := i
					for i < len(s) && !strings.ContainsRune(" \n\t\r>", rune(s[i])) {
						i++
					}
					val = s[b:i]
				}
			}
			if name != "" {
				t.attrs[name] = html.UnescapeString(val)
			}
		}
		i++
		tags = append(tags, t)
	}
	return tags
}

func isAlnumByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

type pageInfo struct {
	tags []htmlTag
	ids  map[string]bool
	size int
}

// checkSite checks every page of the site in dir: links, images and
// fragments resolve, external links go only to allowed places, and no
// page has scripts, event handlers, inline styles or a missing policy.
func checkSite(dir string) ([]string, error) {
	pages := map[string]*pageInfo{}
	files := map[string]bool{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		files[rel] = true
		if strings.HasSuffix(rel, ".html") {
			data, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			pi := &pageInfo{tags: scanTags(string(data)), ids: map[string]bool{}, size: len(data)}
			for _, t := range pi.tags {
				if id, ok := t.attrs["id"]; ok && !t.end {
					pi.ids[id] = true
				}
				if n, ok := t.attrs["name"]; ok && t.name == "a" {
					pi.ids[n] = true
				}
			}
			pages[rel] = pi
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	var problems []string
	add := func(page, format string, a ...any) {
		problems = append(problems, page+": "+fmt.Sprintf(format, a...))
	}
	cssSize := 0
	if fi, err := os.Stat(filepath.Join(dir, "style.css")); err == nil {
		cssSize = int(fi.Size())
		css, _ := os.ReadFile(filepath.Join(dir, "style.css"))
		lc := strings.ToLower(string(css))
		if strings.Contains(lc, "@import") || strings.Contains(lc, "url(") || strings.Contains(lc, "expression(") {
			add("style.css", "imports or loads resources")
		}
	} else {
		add("style.css", "missing")
	}

	names := make([]string, 0, len(pages))
	for n := range pages {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, name := range names {
		pi := pages[name]
		if pi.size+cssSize > maxPageSize {
			add(name, "%d bytes of HTML and CSS, over the %d byte budget", pi.size+cssSize, maxPageSize)
		}
		hasCSP, hasLang, hasMain, hasTitle := false, false, false, false
		for _, t := range pi.tags {
			if t.end {
				continue
			}
			if forbiddenTags[t.name] {
				add(name, "forbidden <%s>", t.name)
			}
			for a := range t.attrs {
				if strings.HasPrefix(a, "on") {
					add(name, "event handler attribute %s on <%s>", a, t.name)
				}
				if a == "style" {
					add(name, "inline style on <%s>", t.name)
				}
			}
			switch t.name {
			case "html":
				hasLang = t.attrs["lang"] != ""
			case "main":
				hasMain = true
			case "title":
				hasTitle = true
			case "meta":
				if strings.EqualFold(t.attrs["http-equiv"], "content-security-policy") {
					if t.attrs["content"] != sitePolicy {
						add(name, "unexpected Content-Security-Policy %q", t.attrs["content"])
					}
					hasCSP = true
				}
			case "img":
				if _, ok := t.attrs["alt"]; !ok {
					add(name, "<img src=%q> has no alt", t.attrs["src"])
				}
			}
			var refs []string
			for _, a := range []string{"href", "src", "action", "formaction", "poster", "data", "background", "cite"} {
				if v, ok := t.attrs[a]; ok {
					refs = append(refs, v)
				}
			}
			if v, ok := t.attrs["srcset"]; ok {
				for _, part := range strings.Split(v, ",") {
					if f := strings.Fields(part); len(f) > 0 {
						refs = append(refs, f[0])
					}
				}
			}
			for _, ref := range refs {
				if msg := checkRef(name, ref, files, pages); msg != "" {
					add(name, "<%s> %s", t.name, msg)
				}
			}
		}
		if !hasCSP {
			add(name, "no Content-Security-Policy meta tag")
		}
		if !hasLang || !hasMain || !hasTitle {
			add(name, "missing lang, <main> or <title>")
		}
	}
	return problems, nil
}

// checkRef checks one URL found on page.
func checkRef(page, ref string, files map[string]bool, pages map[string]*pageInfo) string {
	if ref == "" {
		return "empty URL"
	}
	u, err := url.Parse(ref)
	if err != nil {
		return fmt.Sprintf("bad URL %q", ref)
	}
	if u.Scheme != "" || strings.HasPrefix(ref, "//") {
		if (u.Scheme == "https") && externalAllowed(ref) {
			return ""
		}
		return fmt.Sprintf("external URL %q", ref)
	}
	var target string
	switch {
	case u.Path == "":
		target = page
	case strings.HasPrefix(u.Path, "/"):
		target = strings.TrimPrefix(path.Clean(u.Path), "/")
	default:
		target = path.Clean(path.Join(path.Dir(page), u.Path))
	}
	if strings.HasSuffix(u.Path, "/") || target == "." || target == "" {
		target = strings.TrimSuffix(target, ".") + "index.html"
		target = strings.TrimPrefix(target, "/")
	}
	if target == ".." || strings.HasPrefix(target, "../") {
		return fmt.Sprintf("%q leaves the site", ref)
	}
	if !files[target] {
		return fmt.Sprintf("%q: no file %s", ref, target)
	}
	if u.Fragment != "" {
		pi := pages[target]
		if pi == nil {
			return fmt.Sprintf("%q: fragment on a file that isn't a page", ref)
		}
		if !pi.ids[u.Fragment] {
			return fmt.Sprintf("%q: no id %q in %s", ref, u.Fragment, target)
		}
	}
	return ""
}
