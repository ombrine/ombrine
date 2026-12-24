package engine

import (
	"net/url"
	"strconv"
	"strings"

	"browser/dom"
	"browser/gfx/pdf"
)

// PDF document outline (bookmarks from the headings) and metadata for
// printed PDFs (printpdf.go renderPDF).

// Outline collection limits.
const (
	maxOutlineNodes    = 200000 // DOM nodes visited
	maxOutlineHeadings = 5000
	maxHeadingText     = 300 // runes kept per title
)

// headingLevel returns the outline level of a heading element: h1-h6, or
// role=heading with aria-level (default 2); 0 for anything else.
func headingLevel(n *dom.Node) int {
	if n.Type != dom.ElementNode {
		return 0
	}
	if role, ok := n.GetAttribute("role"); ok && strings.EqualFold(strings.TrimSpace(role), "heading") {
		if v, ok := n.GetAttribute("aria-level"); ok {
			if l, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && l >= 1 {
				return min(l, 9)
			}
		}
		return 2
	}
	if n.Namespace != dom.NamespaceHTML || len(n.LocalName) != 2 || n.LocalName[0] != 'h' {
		return 0
	}
	if c := n.LocalName[1]; c >= '1' && c <= '6' {
		return int(c - '0')
	}
	return 0
}

// headingTitle is the text of a heading for its outline entry: its text
// content with white space collapsed, else its aria-label.
func headingTitle(n *dom.Node) string {
	var sb strings.Builder
	count := 0
	n.Walk(func(c *dom.Node) bool {
		count++
		if count > 2000 || sb.Len() > 4*maxHeadingText {
			return false
		}
		if c.Type == dom.ElementNode && c != n && c.Namespace == dom.NamespaceHTML {
			switch c.LocalName {
			case "script", "style", "template":
				return false
			case "noscript":
				if !noscriptShown(c) { // selection.go
					return false
				}
			}
		}
		if c.Type == dom.TextNode {
			sb.WriteString(c.Data)
			sb.WriteByte(' ')
		}
		return true
	})
	s := strings.Join(strings.Fields(sb.String()), " ")
	if s == "" {
		if v, ok := n.GetAttribute("aria-label"); ok {
			s = strings.Join(strings.Fields(v), " ")
		}
	}
	if r := []rune(s); len(r) > maxHeadingText {
		s = string(r[:maxHeadingText]) + "…"
	}
	return s
}

// outline returns the outline entries of the printed pages: one per
// heading with a box that starts on a printed page, in document order.
func (job *printJob) outline(ds *docState, outIdx map[int]int) []pdf.OutlineItem {
	if ds == nil || ds.doc == nil || job.t == nil || job.pg == nil {
		return nil
	}
	var out []pdf.OutlineItem
	count := 0
	ds.doc.Root().Walk(func(n *dom.Node) bool {
		count++
		if count > maxOutlineNodes || len(out) >= maxOutlineHeadings {
			return false
		}
		lvl := headingLevel(n)
		if lvl == 0 {
			return true
		}
		r, ok := job.t.BorderBox(n)
		if !ok || r.Empty() {
			return false
		}
		title := headingTitle(n)
		if title == "" {
			return false
		}
		for i, pp := range job.pg.Pages {
			if r.Min.Y >= pp.Top-0.5 && r.Min.Y < pp.Top+pp.H {
				if k, printed := outIdx[i]; printed {
					y := job.margins[i][0] + (r.Min.Y-pp.Top)*job.scale
					out = append(out, pdf.OutlineItem{Title: title, Level: lvl, Page: k, Y: y})
				}
				break
			}
		}
		return false // no headings inside headings
	})
	return out
}

// pdfTitle is the Info title of a printed PDF: the document title, else
// the URL without its scheme (as Chromium names untitled pages).
func pdfTitle(title, u string) string {
	if strings.TrimSpace(title) != "" {
		return title
	}
	pu, err := url.Parse(u)
	if err != nil || (pu.Scheme != "http" && pu.Scheme != "https" && pu.Scheme != "file") {
		return ""
	}
	s := strings.TrimPrefix(pu.Host, "www.") + pu.EscapedPath() // as Chromium
	if pu.Scheme == "file" {
		s = pu.Path
	}
	return s
}

// pdfSourceURL is the page URL recorded as the PDF's Subject: http(s)
// URLs without credentials and fragment; nothing for other schemes
// (file paths, data: URLs and internal pages stay out of the file).
func pdfSourceURL(u string) string {
	pu, err := url.Parse(u)
	if err != nil || (pu.Scheme != "http" && pu.Scheme != "https") || pu.Host == "" {
		return ""
	}
	pu.User = nil
	pu.Fragment, pu.RawFragment = "", ""
	s := pu.String()
	if len(s) > 2048 {
		return ""
	}
	return s
}

// docLang is the language of the document element (lang attribute).
func docLang(ds *docState) string {
	if ds == nil || ds.doc == nil {
		return ""
	}
	el := ds.doc.DocumentElement()
	if el == nil {
		return ""
	}
	v, _ := el.GetAttribute("lang")
	v = strings.TrimSpace(v)
	if len(v) > 35 {
		return ""
	}
	for _, c := range v {
		if !(c == '-' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z') {
			return ""
		}
	}
	return v
}
