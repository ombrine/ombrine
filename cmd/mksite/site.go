package main

import (
	"bytes"
	"errors"
	"fmt"
	"html/template"
	"image"
	_ "image/png"
	"io"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

const repoURL = "https://github.com/ombrine/ombrine"

// repoBranch is the branch that links to files on GitHub point to: the
// one setting to change if the default branch is renamed (or use -branch).
var repoBranch = "main"

func blobURL() string { return repoURL + "/blob/" + repoBranch + "/" }
func treeURL() string { return repoURL + "/tree/" + repoBranch + "/" }

// allowedExternal lists the URL prefixes the site may link to. Links in
// the rendered documents to other sites are written as their text
// followed by the address, without a link.
var allowedExternal = []string{"https://github.com/ombrine/"}

func externalAllowed(u string) bool {
	for _, p := range allowedExternal {
		if strings.HasPrefix(u, p) {
			return true
		}
	}
	return false
}

// docGroup is a section of the manual's navigation, in the order of
// docs/README.md.
type docGroup struct {
	Label string
	Names []string // docs/<name>.md
}

var manual = []docGroup{
	{"Using Ombrine", []string{"getting-started", "ios-install", "browsing", "files-and-printing", "shortcuts", "command-line"}},
	{"Privacy and security", []string{"privacy-security", "javascript", "content-blocker", "passwords", "profiles-containers", "updates", "privacy"}},
	{"More features", []string{"calls", "text-mode", "assistant", "mcp"}},
	{"Help", []string{"troubleshooting", "faq", "roadmap"}},
}

// excludedDocs are neither rendered nor linked to.
var excludedDocs = map[string]bool{
	"docs/js-native-surface-review.md": true,
	"docs/ios.md":                      true, // draft: the iPhone/iPad setup needs pairing and HTTPS first
}

type navItem struct {
	Href, Label string
	Current     bool
}

type navGroup struct {
	Label string
	Items []navItem
}

type releaseInfo struct {
	AndroidCert string // SHA-256 fingerprint of the APK signing certificate
}

type pageData struct {
	Title     string
	Desc      string
	Root      string
	Section   string
	Nav       []navItem
	H1        template.HTML
	Body      template.HTML
	TOC       []mdHeading
	DocNav    []navGroup
	SourceURL string
	Release   releaseInfo
	Notices   template.HTML
	Blob      string // URL prefix of files on GitHub
}

type site struct {
	root, out string
	web       string // website/ directory
	base      *template.Template
	rendered  map[string]string // repository path -> site path
	docs      map[string]mdResult
	images    map[string]bool // site paths of images to copy from the repository
	sizes     map[string][2]int
	release   releaseInfo
	warnings  []string
	written   []string
}

func (s *site) warn(format string, a ...any) {
	s.warnings = append(s.warnings, fmt.Sprintf(format, a...))
}

func (s *site) repoFile(p string) string { return filepath.Join(s.root, filepath.FromSlash(p)) }

func (s *site) exists(p string) bool {
	fi, err := os.Stat(s.repoFile(p))
	return err == nil && fi.Mode().IsRegular()
}

// readSource reads a repository file, capped like the renderer.
func (s *site) readSource(p string) (string, error) {
	f, err := os.Open(s.repoFile(p))
	if err != nil {
		return "", err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, mdMaxInput+1))
	if err != nil {
		return "", fmt.Errorf("%s: %v", p, err)
	}
	if len(data) > mdMaxInput {
		return "", fmt.Errorf("%s: larger than %d bytes", p, mdMaxInput)
	}
	return string(data), nil
}

// relPath returns the relative URL from the page at site path from to the
// site path to.
func relPath(from, to string) string {
	var fd []string
	if d := path.Dir(from); d != "." {
		fd = strings.Split(d, "/")
	}
	td := strings.Split(to, "/")
	i := 0
	for i < len(fd) && i < len(td)-1 && fd[i] == td[i] {
		i++
	}
	return strings.Repeat("../", len(fd)-i) + strings.Join(td[i:], "/")
}

func rootOf(out string) string { return strings.Repeat("../", strings.Count(out, "/")) }

// pngSize returns the size of a PNG in the repository at site path p.
func (s *site) pngSize(p string) (int, int) {
	if sz, ok := s.sizes[p]; ok {
		return sz[0], sz[1]
	}
	w, h := 0, 0
	if f, err := os.Open(s.repoFile(p)); err == nil {
		if cfg, _, err := image.DecodeConfig(f); err == nil && cfg.Width > 0 && cfg.Height > 0 {
			w, h = cfg.Width, cfg.Height
		}
		f.Close()
	}
	s.sizes[p] = [2]int{w, h}
	return w, h
}

// linker maps link destinations in the repository file src, rendered to
// the site path out.
func (s *site) linker(src, out string) func(string, bool) (string, string) {
	return func(dest string, img bool) (string, string) {
		if strings.HasPrefix(dest, "#") {
			return dest, ""
		}
		if i := strings.IndexByte(dest, ':'); i > 0 && !strings.ContainsAny(dest[:i], "/?#") {
			if strings.HasPrefix(strings.ToLower(dest), "mailto:") {
				return "", dest[len("mailto:"):]
			}
			if !img && externalAllowed(dest) {
				return dest, ""
			}
			if u, err := url.Parse(dest); err == nil && (u.Host == "ombrine.org" || u.Host == "www.ombrine.org") {
				p := strings.TrimPrefix(u.Path, "/")
				if p == "" || strings.HasSuffix(p, "/") {
					p += "index.html"
				}
				frag := ""
				if u.Fragment != "" {
					frag = "#" + u.EscapedFragment()
				}
				return relPath(out, p) + frag, ""
			}
			if img {
				s.warn("%s: external image left out: %s", src, dest)
				return "", ""
			}
			return "", dest
		}
		p, frag := dest, ""
		if i := strings.IndexByte(p, '#'); i >= 0 {
			p, frag = p[:i], p[i:]
		}
		if i := strings.IndexByte(p, '?'); i >= 0 {
			p = p[:i]
		}
		if p == "" {
			return frag, ""
		}
		target := path.Clean(path.Join(path.Dir(src), p))
		if target == ".." || strings.HasPrefix(target, "../") || strings.HasPrefix(target, "/") {
			s.warn("%s: link outside the repository: %s", src, dest)
			return "", ""
		}
		if img {
			if strings.HasPrefix(target, "docs/images/") && s.exists(target) {
				s.images[target] = true
				return relPath(out, target), ""
			}
			s.warn("%s: missing image: %s", src, dest)
			return "", ""
		}
		if o, ok := s.rendered[target]; ok {
			return relPath(out, o) + frag, ""
		}
		if excludedDocs[target] {
			return "", ""
		}
		fi, err := os.Stat(s.repoFile(target))
		if err != nil {
			s.warn("%s: broken link: %s", src, dest)
			return "", ""
		}
		if fi.IsDir() {
			return treeURL() + target + frag, ""
		}
		return blobURL() + target + frag, ""
	}
}

func (s *site) render(src, out string) (mdResult, error) {
	text, err := s.readSource(src)
	if err != nil {
		return mdResult{}, err
	}
	return s.renderText(text, src, out), nil
}

func (s *site) renderText(text, src, out string) mdResult {
	return renderMarkdown(text, mdOptions{
		Link: s.linker(src, out),
		ImageSize: func(href string) (int, int) {
			return s.pngSize(path.Clean(path.Join(path.Dir(out), href)))
		},
	})
}

// img is the template function that writes a screenshot from docs/images.
func (s *site) img(root, p, alt string, lazy bool) (template.HTML, error) {
	if !strings.HasPrefix(p, "docs/images/") || !s.exists(p) {
		return "", fmt.Errorf("img: no image %q", p)
	}
	s.images[p] = true
	var b strings.Builder
	b.WriteString(`<img src="` + esc(root+p) + `"`)
	if w, h := s.pngSize(p); w > 0 {
		fmt.Fprintf(&b, ` width="%d" height="%d"`, w, h)
	}
	b.WriteString(` alt="` + esc(alt) + `"`)
	if lazy {
		b.WriteString(` loading="lazy"`)
	}
	b.WriteString(">")
	return template.HTML(b.String()), nil
}

func (s *site) nav(section, root string) []navItem {
	items := []navItem{
		{root + "index.html", "Home", section == "home"},
		{root + "features.html", "Features", section == "features"},
		{root + "download.html", "Download", section == "download"},
		{root + "docs/index.html", "Manual", strings.HasPrefix(section, "docs")},
		{root + "changelog.html", "Changelog", section == "changelog"},
		{root + "security.html", "Security", section == "security"},
	}
	return items
}

func (s *site) docNav(current string) []navGroup {
	var gs []navGroup
	for _, g := range manual {
		ng := navGroup{Label: g.Label}
		for _, n := range g.Names {
			o := "docs/" + n + ".html"
			ng.Items = append(ng.Items, navItem{relPath(current, o), s.docs["docs/"+n+".md"].Title, o == current})
		}
		gs = append(gs, ng)
	}
	return gs
}

// describe returns the plain text of the first paragraph, shortened.
func describe(body string) string {
	i := strings.Index(body, "<p>")
	if i < 0 {
		return ""
	}
	j := strings.Index(body[i:], "</p>")
	if j < 0 {
		return ""
	}
	t := plainText(body[i+3 : i+j])
	if len(t) > 160 {
		cut := strings.LastIndexByte(t[:157], ' ')
		if cut < 80 {
			cut = 157
		}
		t = strings.TrimRight(t[:cut], ",;:") + "..."
	}
	return t
}

func h2s(hs []mdHeading) []mdHeading {
	var out []mdHeading
	for _, h := range hs {
		if h.Level == 2 {
			out = append(out, h)
		}
	}
	return out
}

func (s *site) write(out string, data []byte) error {
	p := filepath.Join(s.out, filepath.FromSlash(out))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(p, data, 0o644); err != nil {
		return err
	}
	s.written = append(s.written, out)
	return nil
}

func (s *site) page(out, tmpl string, d pageData) error {
	t, err := s.base.Clone()
	if err != nil {
		return err
	}
	if _, err := t.ParseFiles(filepath.Join(s.web, tmpl)); err != nil {
		return err
	}
	if d.Root == "" {
		d.Root = rootOf(out)
	}
	d.Nav = s.nav(d.Section, d.Root)
	d.Release = s.release
	d.Blob = blobURL()
	var b bytes.Buffer
	if err := t.ExecuteTemplate(&b, "base.html", d); err != nil {
		return fmt.Errorf("%s: %v", out, err)
	}
	return s.write(out, b.Bytes())
}

func (s *site) copyFile(srcPath, out string) error {
	data, err := os.ReadFile(srcPath)
	if err != nil {
		return err
	}
	p := filepath.Join(s.out, filepath.FromSlash(out))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	return os.WriteFile(p, data, 0o644)
}

// writeFile writes a non-page file of the site.
func (s *site) writeFile(out string, data []byte) error {
	p := filepath.Join(s.out, filepath.FromSlash(out))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	return os.WriteFile(p, data, 0o644)
}

// securityTxt returns the RFC 9116 security.txt of ombrine.org. Reports
// go through GitHub's private vulnerability reporting. The file expires
// a year after the site is built, so a site left unbuilt for a year stops
// advertising a contact that may be stale.
func securityTxt(now time.Time) []byte {
	exp := now.UTC().AddDate(1, 0, 0).Truncate(24 * time.Hour)
	return []byte("Contact: https://github.com/ombrine/ombrine/security/advisories/new\n" +
		"Expires: " + exp.Format(time.RFC3339) + "\n" +
		"Preferred-Languages: en, fr\n" +
		"Canonical: https://ombrine.org/.well-known/security.txt\n" +
		"Policy: https://ombrine.org/security.html\n")
}

// readOptional reads a small optional text file from website/release.
func (s *site) readOptional(name string) string {
	data, err := os.ReadFile(filepath.Join(s.web, "release", name))
	if err != nil || len(data) > 16<<10 {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// section returns the part of a Markdown document from the heading line
// head up to the next heading of the same level.
func section(src, head string) string {
	i := strings.Index(src, "\n"+head+"\n")
	if i < 0 {
		return ""
	}
	rest := src[i+len(head)+2:]
	lv := head[:strings.IndexByte(head, ' ')+1]
	if j := strings.Index(rest, "\n"+lv); j >= 0 {
		rest = rest[:j]
	}
	return rest
}

func build(root, out string) (*site, error) {
	s := &site{
		root:     root,
		out:      out,
		web:      filepath.Join(root, "website"),
		rendered: map[string]string{},
		docs:     map[string]mdResult{},
		images:   map[string]bool{},
		sizes:    map[string][2]int{},
	}
	base, err := template.New("base.html").Funcs(template.FuncMap{"img": s.img}).
		ParseFiles(filepath.Join(s.web, "templates", "base.html"))
	if err != nil {
		return nil, err
	}
	s.base = base

	s.rendered["docs/README.md"] = "docs/index.html"
	for _, g := range manual {
		for _, n := range g.Names {
			s.rendered["docs/"+n+".md"] = "docs/" + n + ".html"
		}
	}
	s.rendered["CHANGELOG.md"] = "changelog.html"
	s.rendered[".github/SECURITY.md"] = "security.html"

	s.release = releaseInfo{AndroidCert: s.readOptional("android-cert-sha256.txt")}

	// Render every document first, so the navigation has their titles.
	for src, o := range s.rendered {
		r, err := s.render(src, o)
		if err != nil {
			return nil, err
		}
		if r.Title == "" {
			return nil, fmt.Errorf("%s: no title (a first-level heading)", src)
		}
		s.docs[src] = r
	}

	// The manual.
	for src, o := range s.rendered {
		if !strings.HasPrefix(src, "docs/") {
			continue
		}
		r := s.docs[src]
		sec := "docs"
		title := r.Title + " · Ombrine user manual"
		toc := h2s(r.Headings)
		if len(toc) < 3 {
			toc = nil
		}
		if src == "docs/README.md" {
			sec, title, toc = "docs-index", "Ombrine user manual", nil
		}
		err := s.page(o, "templates/doc.html", pageData{
			Title:     title,
			Desc:      describe(r.Body),
			Section:   sec,
			H1:        template.HTML(r.TitleHTML),
			Body:      template.HTML(r.Body),
			TOC:       toc,
			DocNav:    s.docNav(o),
			SourceURL: blobURL() + src,
		})
		if err != nil {
			return nil, err
		}
	}

	// Changelog and security policy.
	ch := s.docs["CHANGELOG.md"]
	chTOC := h2s(ch.Headings)
	if len(chTOC) < 2 {
		chTOC = nil // a list of one version is noise
	}
	if err := s.page("changelog.html", "pages/changelog.html", pageData{
		Title: "Changelog · Ombrine", Desc: "What changed in each version of Ombrine.", Section: "changelog",
		H1: template.HTML(ch.TitleHTML), Body: template.HTML(ch.Body), TOC: chTOC,
		SourceURL: blobURL() + "CHANGELOG.md",
	}); err != nil {
		return nil, err
	}
	sec := s.docs[".github/SECURITY.md"]
	if err := s.page("security.html", "pages/security.html", pageData{
		Title: "Security · Ombrine", Desc: "How to report a security vulnerability in Ombrine privately.", Section: "security",
		H1: template.HTML(sec.TitleHTML), Body: template.HTML(sec.Body), SourceURL: blobURL() + ".github/SECURITY.md",
	}); err != nil {
		return nil, err
	}

	// Licence page with the summary of the third-party notices.
	notices, err := s.readSource("THIRD_PARTY_NOTICES.md")
	if err != nil {
		return nil, err
	}
	sum := section(notices, "## Summary")
	if sum == "" {
		return nil, errors.New("THIRD_PARTY_NOTICES.md: no \"## Summary\" section")
	}
	nr := s.renderText(sum, "THIRD_PARTY_NOTICES.md", "licence.html")

	pages := []struct {
		out, tmpl, title, desc, section string
		extra                           func(*pageData)
	}{
		{"index.html", "pages/home.html", "Ombrine: a web browser written from scratch in Go",
			"Ombrine is a desktop web browser with its own engines, all written in Go. Private by default, with no telemetry.", "home", nil},
		{"features.html", "pages/features.html", "Features · Ombrine",
			"What Ombrine does: privacy by default, JavaScript controls, tabs, passwords, PDF, calls, text mode and more.", "features", nil},
		{"download.html", "pages/download.html", "Download · Ombrine",
			"Download Ombrine for Linux, Windows, macOS or Android from GitHub Releases, and check the SHA-256 checksums.", "download", nil},
		{"privacy.html", "pages/privacy.html", "Website privacy · Ombrine",
			"The ombrine.org website has no cookies, no analytics and no scripts.", "privacy", nil},
		{"licence.html", "pages/licence.html", "License and credits · Ombrine",
			"Ombrine is free software under the Apache License 2.0. Credits for the code it includes from other projects.", "licence",
			func(d *pageData) { d.Notices = template.HTML(nr.Body) }},
		{"404.html", "pages/notfound.html", "Page not found · Ombrine", "There is no page at this address.", "404",
			func(d *pageData) { d.Root = "/" }},
	}
	for _, p := range pages {
		d := pageData{Title: p.title, Desc: p.desc, Section: p.section}
		if p.extra != nil {
			p.extra(&d)
		}
		if err := s.page(p.out, p.tmpl, d); err != nil {
			return nil, err
		}
	}

	// Static files and the images in use.
	ents, err := os.ReadDir(filepath.Join(s.web, "static"))
	if err != nil {
		return nil, err
	}
	for _, e := range ents {
		if !e.Type().IsRegular() {
			continue
		}
		if err := s.copyFile(filepath.Join(s.web, "static", e.Name()), e.Name()); err != nil {
			return nil, err
		}
	}
	for p := range s.images {
		if err := s.copyFile(s.repoFile(p), p); err != nil {
			return nil, err
		}
	}
	if err := s.writeFile(".well-known/security.txt", securityTxt(time.Now())); err != nil {
		return nil, err
	}
	return s, nil
}
