package engine

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"html"
	"math"
	"path/filepath"
	"strings"
	"time"

	"browser/dom"
	"browser/ebook"
	"browser/internal/i18n"
	"browser/internal/navmime"
	"browser/netload"
	"browser/profile"
	"browser/reader"
)

// bookType returns the e-book viewer's type of r; the rule lives in
// internal/navmime, shared with the tab-process broker.
func bookType(r *netload.Response) string { return navmime.Book(r) }

type bookViewer struct {
	key              string
	spacing, percent int
	progress         *dom.Node
	pending, changed bool
	swipe            bool
	x, y             float64
}

func (ds *docState) loadBook(resp *netload.Response) {
	ds.cbDrop()
	ds.doc.CharacterSet = "UTF-8"
	book, e := ebook.Parse(resp.Body, bookType(resp) == "fb2")
	if e != nil {
		ds.browserPage = true
		msg := html.EscapeString(i18n.T("ebook.error", "Cannot open this book. The format is unsupported or the file is damaged or too large."))
		ds.loadString("<!doctype html><title>"+msg+"</title><p>"+msg+"</p>", ds.url)
		return
	}
	if book.Title == "" {
		book.Title = lastPathSegment(ds.url)
	}
	v := &bookViewer{percent: -1}
	ds.book = v
	if p := ds.p.cfg.Profile; p != nil && !p.Private() {
		v.key = fmt.Sprintf("%x", sha256.Sum256(resp.Body))
		if ds.restoreScroll == nil && ds.url.Fragment == "" {
			for _, pos := range bookPositions(p) {
				if pos.Key == v.key && pos.Y > 0 {
					ds.restoreScroll = &[2]float64{0, pos.Y}
					break
				}
			}
		}
	}
	ds.loadString(bookPage(book, ds.p.readerOptions()), ds.url)
}

type bookPosition struct {
	Key   string
	Y     float64
	Saved time.Time
}

func bookPositions(p *profile.Profile) []bookPosition {
	var a []bookPosition
	if json.Unmarshal(p.Prefs().Extra("bookPositions"), &a) != nil {
		return nil
	}
	return a
}

func clearBookPositions(p *profile.Profile, since time.Time) {
	var kept []bookPosition
	if !since.IsZero() {
		for _, pos := range bookPositions(p) {
			if !pos.Saved.IsZero() && pos.Saved.Before(since) {
				kept = append(kept, pos)
			}
		}
	}
	var data []byte
	if len(kept) > 0 {
		data, _ = json.Marshal(kept)
	}
	_ = p.Prefs().SetExtra("bookPositions", data)
}

// Flush on departure, including entry into the back/forward cache.
func (ds *docState) saveBook() {
	v := ds.book
	if v == nil || v.key == "" || !v.changed {
		return
	}
	v.changed = false
	a := []bookPosition{{v.key, ds.scrollY, time.Now()}}
	for _, pos := range bookPositions(ds.p.cfg.Profile) {
		if pos.Key != v.key && len(a) < 64 {
			a = append(a, pos)
		}
	}
	if data, e := json.Marshal(a); e == nil {
		_ = ds.p.cfg.Profile.Prefs().SetExtra("bookPositions", data)
	}
}

func (ds *docState) bookProgress() {
	v := ds.book
	if v.progress == nil || v.pending {
		return
	}
	v.pending = true
	ds.post("rendering", func() {
		v.pending = false
		if ds.unloaded || ds.p.cur != ds {
			return
		}
		t := ds.layoutTree()
		if t == nil {
			return
		}
		_, h := t.DocumentSize()
		end := h - ds.viewport().H
		pct := 100
		if end > 0 {
			pct = int(math.Round(100 * ds.scrollY / end))
		}
		if v.percent != pct {
			v.percent = pct
			v.progress.SetTextContent(i18n.Format(i18n.Percent(pct)))
		}
	})
}

func bookPage(book ebook.Book, o reader.PageOptions) string {
	var s strings.Builder
	esc := html.EscapeString
	s.WriteString(`<!doctype html><html class="` + o.RootClass() + `"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width"><title>` + esc(book.Title) + `</title><style>` + bookCSS)
	for i, size := range reader.FontSizes {
		fmt.Fprintf(&s, ".fs-%d main{font-size:%dpx}", i, size)
	}
	for i, width := range reader.Widths {
		fmt.Fprintf(&s, ".w-%d main{max-width:%dem}", i, width)
	}
	s.WriteString("</style></head><body>")
	if !o.NoTools {
		s.WriteString(`<header>`)
		btn := func(action, label, title string) {
			s.WriteString(`<button id="book-` + action + `" title="` + esc(title) + `" aria-label="` + esc(title) + `">` + label + `</button>`)
		}
		btn("toc", "☰", i18n.T("ebook.contents", "Contents"))
		btn("prev", "‹", i18n.T("ebook.previous", "Previous page"))
		btn("next", "›", i18n.T("ebook.next", "Next page"))
		btn(reader.ActSmaller, "A−", i18n.T("ebook.smaller", "Smaller text"))
		btn(reader.ActLarger, "A+", i18n.T("ebook.larger", "Larger text"))
		btn(reader.ActFont, "Aa", i18n.T("ebook.font", "Switch font"))
		btn("lines", "↕", i18n.T("ebook.lines", "Line spacing"))
		btn("width", "↔", i18n.T("ebook.width", "Line width"))
		btn("theme", "◐", i18n.T("ebook.theme", "Change theme"))
		s.WriteString(`<span id="book-progress"></span></header><nav id="book-outline">` + book.Outline + "</nav>")
	} else {
		s.WriteString(book.Outline)
	}
	s.WriteString(`<main id="book-text"><h1>` + esc(book.Title) + "</h1><p>" + esc(book.Author) + "</p>" + book.Content + "</main></body></html>")
	return s.String()
}

const bookCSS = `
body{margin:0;background:white;color:#212121}
.t-sepia body{background:#f6ecd5;color:#483823}
.t-dark body{background:#202124;color:#eee}
@media(prefers-color-scheme:dark){.t-auto body{background:#202124;color:#eee}}
main{margin:auto;padding:1em;font-family:serif;line-height:1.55;overflow-wrap:anywhere}
.f-sans main{font-family:sans-serif}
img{max-width:100%;height:auto}
a{color:inherit}
header,nav{position:fixed;left:0;top:0;background:inherit;font:14px sans-serif;z-index:2}
header{width:100%;text-align:center;box-shadow:0 1px 5px #888}
button{color:inherit;background:transparent;border:0;min-width:28px;height:40px;padding:3px;cursor:pointer}
button:hover,nav a:hover{background:#8884}
nav{display:none;top:40px;bottom:0;width:17em;max-width:90%;overflow:auto;box-shadow:2px 2px 5px #888}
nav a{display:block;padding:10px;overflow-wrap:anywhere}
@media screen{header~main{padding-top:60px}html{scroll-padding-top:48px}}
@media print{header,nav{display:none}body{background:white!important;color:black!important}main{max-width:none!important}}
`

func (ds *docState) bookStep(direction int) {
	ds.scrollTo(0, ds.scrollY+float64(direction)*max(1, ds.viewport().H-80))
}

func (ds *docState) bookClick(n *dom.Node) bool {
	if n.IsHTMLElement("a") {
		if panel := ds.doc.GetElementByID("book-outline"); panel != nil {
			panel.RemoveAttribute("style")
		}
	}
	if !n.IsHTMLElement("button") {
		return false
	}
	o := ds.p.readerOptions()
	switch act := strings.TrimPrefix(n.GetAttr("id"), "book-"); act {
	case "toc":
		panel := ds.doc.GetElementByID("book-outline")
		if panel != nil {
			if panel.HasAttribute("style") {
				panel.RemoveAttribute("style")
			} else {
				panel.SetAttribute("style", "display:block")
			}
		}
		return true
	case "next":
		ds.bookStep(1)
		return true
	case "prev":
		ds.bookStep(-1)
		return true
	case "lines":
		v := ds.book
		v.spacing = (v.spacing + 1) % 3
		if main := ds.doc.GetElementByID("book-text"); main != nil {
			ds.bookProgress()
			main.SetAttribute("style", "line-height:"+[]string{"1.55", "1.9", "1.25"}[v.spacing])
		}
		return true
	case "width":
		o.Width = (o.Width + 1) % len(reader.Widths)
	case "theme":
		switch o.Theme {
		case reader.ThemeAuto, reader.ThemeLight:
			o.Theme = reader.ThemeSepia
		case reader.ThemeSepia:
			o.Theme = reader.ThemeDark
		default:
			o.Theme = reader.ThemeLight
		}
	default:
		o, _ = o.Apply(act)
	}
	ds.p.setReaderOptions(o)
	ds.doc.DocumentElement().SetAttribute("class", o.RootClass())
	ds.bookProgress()
	return true
}

// IsBookPath identifies completed downloads handled by the reader.
func IsBookPath(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".epub", ".fb2":
		return true
	}
	return false
}
