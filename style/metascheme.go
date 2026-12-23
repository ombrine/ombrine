package style

import (
	"strings"

	"browser/css"
	"browser/dom"
)

// <meta name=color-scheme> (HTML "the page's supported color schemes"):
// it applies to the root element as if by a zero-specificity author rule
// ahead of every author sheet, so any color-scheme an author sets on the
// root wins, as in Chromium.

// metaColorScheme returns the sanitized content of the first
// <meta name=color-scheme> in the head ("" if none or invalid): only
// identifiers, at most 8 of up to 32 characters each.
func metaColorScheme(doc *dom.Document) string {
	head := doc.Head()
	if head == nil {
		return ""
	}
	for c := head.FirstChild; c != nil; c = c.NextSibling {
		if !c.IsHTMLElement("meta") {
			continue
		}
		if name, _ := c.GetAttribute("name"); !strings.EqualFold(strings.TrimSpace(name), "color-scheme") {
			continue
		}
		content, _ := c.GetAttribute("content")
		f := strings.Fields(strings.ToLower(content))
		if len(f) == 0 || len(f) > 8 {
			return ""
		}
		for _, w := range f {
			if len(w) > 32 || !isIdent(w) {
				return ""
			}
		}
		return strings.Join(f, " ")
	}
	return ""
}

func isIdent(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c == '-' || (i > 0 && c >= '0' && c <= '9')) {
			return false
		}
	}
	return s != "" && s != "-"
}

// metaSchemeSheet returns the synthetic sheet for the document's meta
// color-scheme (nil without one). It is cached per content so the
// incremental sheet diff sees the same sheet while the meta is unchanged.
func (r *Resolver) metaSchemeSheet() *css.Stylesheet {
	v := metaColorScheme(r.Doc)
	if v == "" {
		return nil
	}
	if r.metaScheme.sheet == nil || r.metaScheme.value != v {
		r.metaScheme.value = v
		r.metaScheme.sheet = css.ParseStylesheet(":where(:root){color-scheme:"+v+"}", "", css.OriginAuthor)
	}
	return r.metaScheme.sheet
}
