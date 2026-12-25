package engine

// "Save page as" (Ctrl+S): the current document as a single MHTML file,
// as "Webpage, complete" (an HTML file plus a resource folder), as the
// original HTML, or as its rendered text. The DOM snapshot is taken on the
// event loop (savepage_dom.go); resources come from memory (decoded images
// keep their file) or are fetched again through the page's fetcher, so the
// netload pipeline (cookies, HTTP cache, content blocker, mixed content,
// private network checks) applies, under count, size and time caps.

import (
	"bytes"
	"context"
	"errors"
	"net/url"
	"strings"
	"sync"
	"time"

	"browser/internal/brand"
	"browser/netload"
	"browser/pagesave"
)

// SaveFormat selects what SavePage produces.
type SaveFormat int

const (
	// SaveMHTML is one .mhtml file (Chromium's "Webpage, Single File").
	SaveMHTML SaveFormat = iota
	// SaveComplete is an HTML file plus a folder of resources
	// ("Webpage, Complete").
	SaveComplete
	// SaveHTMLOnly is the document's original HTML (from the HTTP cache
	// when possible), else the serialized DOM without resources.
	SaveHTMLOnly
	// SaveText is the rendered text of the page (innerText).
	SaveText
)

// SaveOptions configure SavePage.
type SaveOptions struct {
	Format SaveFormat
	// Folder is the name of the resource folder next to the HTML file
	// (SaveComplete), e.g. "Page_files"; "" = "files".
	Folder string
	// MaxBytes caps the bytes of all saved resources (default 256 MiB).
	MaxBytes int64
	// MaskPasswords forces SaveHTMLOnly to serialize the sanitized DOM
	// (which strips <input type="password"> values) instead of returning
	// the raw original HTML response.
	MaskPasswords bool
}

// SavedFile is a resource file of a SaveComplete result.
type SavedFile struct {
	Name string // file name inside the folder (pagesave.Namer: safe)
	Data []byte
}

// SavedPage is the result of SavePage.
type SavedPage struct {
	Title, URL string
	// Data is the saved file: HTML, MHTML or UTF-8 text.
	Data []byte
	// Files are the resources to write into the folder (SaveComplete).
	Files []SavedFile
	// Saved and Skipped count the resources saved and those left as
	// links (failed, blocked or over the caps).
	Saved, Skipped int
}

// Save limits.
const (
	saveMaxResources   = 1500
	saveMaxResource    = 32 << 20
	saveMaxTotal       = 256 << 20
	saveMaxImportDepth = 4
	saveMaxText        = 32 << 20
)

// ErrNothingToSave is returned when the page has no savable document.
var ErrNothingToSave = errors.New("engine: nothing to save")

// SavePage saves the current document in the given format. It waits for
// resource fetches until ctx is done (resources not fetched by then are
// left as links).
func (p *Page) SavePage(ctx context.Context, opts SaveOptions) (*SavedPage, error) {
	var (
		snap  *saveSnap
		text  string
		reqT  netload.Request
		fctx  context.Context
		stop  func()
		docOK bool
		mem   map[string][]byte
	)
	if !p.do(ctx, "rendering", func(d *Doc) {
		ds := d.ds
		if ds == nil || ds.doc == nil || ds.unloaded || ds.viewSource || ds.ipage != nil || isInternalPage(ds.url) {
			return
		}
		docOK = true
		if opts.Format == SaveText {
			text = d.AgentText(nil, saveMaxText)
			snap = &saveSnap{title: ds.doc.Title(), url: ds.url.String()}
			return
		}
		snap = takeSaveSnapshot(ds)
		mem = ds.saveMemoryBytes(snap)
		reqT = ds.subRequest(ds.url, netload.DestImage)
		// the document's context (content blocker state, agent), cancelled
		// with the document, with a byte counter of its own: a save never
		// eats into the page's resource budget
		fctx, stop = context.WithCancel(withDocBytes(ds.ctx, &docBytes{}))
	}) {
		return nil, context.Canceled
	}
	if !docOK || snap == nil {
		return nil, ErrNothingToSave
	}
	out := &SavedPage{Title: snap.title, URL: snap.url}
	if opts.Format == SaveText {
		out.Data = []byte(text)
		return out, nil
	}
	defer stop()
	go func() {
		select {
		case <-ctx.Done():
			stop()
		case <-fctx.Done():
		}
	}()
	if opts.Format == SaveHTMLOnly {
		if !opts.MaskPasswords {
			if data, ok := p.fetchOriginalHTML(fctx, reqT, snap.url); ok {
				out.Data = data
				return out, nil
			}
		}
		out.Data = []byte(snap.render(0, renderHTMLOnly, ""))
		return out, nil
	}
	maxBytes := opts.MaxBytes
	if maxBytes <= 0 || maxBytes > saveMaxTotal {
		maxBytes = saveMaxTotal
	}
	p.fetchSaveResources(fctx, snap, reqT, mem, maxBytes)
	for _, k := range snap.order {
		if snap.res[k].ok {
			out.Saved++
		} else {
			out.Skipped++
		}
	}
	switch opts.Format {
	case SaveComplete:
		folder := opts.Folder
		if folder == "" {
			folder = "files"
		}
		out.Data, out.Files = snap.complete(folder)
	default:
		data, err := snap.mhtml()
		if err != nil {
			return nil, err
		}
		out.Data = data
	}
	return out, nil
}

// saveMemoryBytes returns the encoded files of the snapshot's images
// that are in memory (decoded raster images keep theirs).
func (ds *docState) saveMemoryBytes(s *saveSnap) map[string][]byte {
	m := map[string][]byte{}
	for _, k := range s.order {
		for _, key := range []string{k, "cors-anonymous " + k, "cors-credentials " + k} {
			if e := ds.images[key]; e != nil && e.state == imgOK && len(e.enc) > 0 {
				m[k] = e.enc
				break
			}
		}
	}
	return m
}

// fetchOriginalHTML fetches the document's URL again, from the HTTP cache
// when it has it.
func (p *Page) fetchOriginalHTML(ctx context.Context, tmpl netload.Request, raw string) ([]byte, bool) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https" && u.Scheme != "file") {
		return nil, false
	}
	u.Fragment, u.RawFragment = "", ""
	req := tmpl
	req.URL, req.Dest, req.Cache = u, netload.DestDocument, netload.CacheForceCache
	f := p.fetch.start(ctx, req, nil)
	select {
	case <-f.done:
	case <-ctx.Done():
		return nil, false
	}
	if f.err != nil || f.resp == nil || f.resp.Status < 200 || f.resp.Status > 299 || len(f.resp.Body) > saveMaxResource {
		return nil, false
	}
	return f.resp.Body, true
}

// fetchSaveResources fills in the data of the snapshot's resources: from
// mem, else fetched (style sheets are scanned for more resources, up to
// saveMaxImportDepth levels of @import). It returns when everything is
// done, the caps are reached or ctx is done.
func (p *Page) fetchSaveResources(ctx context.Context, s *saveSnap, tmpl netload.Request, mem map[string][]byte, maxBytes int64) {
	var (
		mu      sync.Mutex
		total   int64
		wg      sync.WaitGroup
		started = map[string]bool{}
	)
	take := func(r *saveRes, data []byte, ct string) {
		mu.Lock()
		defer mu.Unlock()
		if total+int64(len(data)) > maxBytes {
			return
		}
		total += int64(len(data))
		r.data, r.ctype, r.ok = data, ct, true
	}
	var startAll func()
	startOne := func(r *saveRes) {
		if r.gen != "" {
			return // made from a constructed sheet: already there
		}
		if data := mem[r.url]; data != nil && !r.css {
			take(r, data, sniffImageType(data))
			return
		}
		u, err := url.Parse(r.url)
		if err != nil {
			return
		}
		req := tmpl
		req.URL, req.Dest = u, r.dest
		f := p.fetch.start(ctx, req, nil)
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case <-f.done:
			case <-ctx.Done():
				return
			}
			resp := f.resp
			if f.err != nil || resp == nil || resp.Status < 200 || resp.Status > 299 || len(resp.Body) > saveMaxResource {
				if f.err != nil && isBlockedErr(f.err) {
					mu.Lock()
					r.blocked = true
					mu.Unlock()
				}
				if r.css && r.cssText != "" {
					// the CSSOM text of a sheet that cannot be fetched again
					take(r, []byte(r.cssText), "text/css")
				}
				return
			}
			ct := resp.ContentType
			if r.css {
				ct = "text/css"
				if text, _ := resp.Text(); text != "" {
					take(r, []byte(text), ct)
					mu.Lock()
					collectCSSResources(s, text, resp.URL.String(), r.depth)
					mu.Unlock()
					startAll()
				}
				return
			}
			if ct == "" || ct == "application/octet-stream" {
				ct = sniffImageType(resp.Body)
			}
			take(r, resp.Body, ct)
		}()
	}
	startAll = func() {
		mu.Lock()
		var todo []*saveRes
		for _, k := range s.order {
			if !started[k] {
				started[k] = true
				todo = append(todo, s.res[k])
			}
		}
		mu.Unlock()
		for _, r := range todo {
			startOne(r)
		}
	}
	startAll()
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
		// give up: resources not fetched by now stay links; wait for the
		// goroutines so nothing writes into s afterwards
		<-done
	}
}

func isBlockedErr(err error) bool {
	var be *netload.BlockedError
	return errors.As(err, &be) || errors.Is(err, netload.ErrBlockedByClient)
}

// sniffImageType names the format of an image file from its signature.
func sniffImageType(b []byte) string {
	switch {
	case bytes.HasPrefix(b, []byte("\x89PNG\r\n\x1a\n")):
		return "image/png"
	case bytes.HasPrefix(b, []byte{0xff, 0xd8, 0xff}):
		return "image/jpeg"
	case bytes.HasPrefix(b, []byte("GIF8")):
		return "image/gif"
	case len(b) > 12 && string(b[:4]) == "RIFF" && string(b[8:12]) == "WEBP":
		return "image/webp"
	case len(b) > 12 && string(b[4:8]) == "ftyp" && (string(b[8:12]) == "avif" || string(b[8:12]) == "avis"):
		return "image/avif"
	case bytes.HasPrefix(b, []byte{0, 0, 1, 0}):
		return "image/x-icon"
	case bytes.HasPrefix(b, []byte("BM")):
		return "image/bmp"
	case bytes.HasPrefix(b, []byte("wOF2")):
		return "font/woff2"
	case bytes.HasPrefix(b, []byte("wOFF")):
		return "font/woff"
	}
	head := b[:min(len(b), 512)]
	if bytes.Contains(head, []byte("<svg")) {
		return "image/svg+xml"
	}
	return ""
}

// ---------------------------------------------------------------------------
// Rendering the saved files

type renderMode int

const (
	renderMHTML renderMode = iota
	renderComplete
	renderHTMLOnly
)

// render joins the pieces of document i for mode. folder is the
// resource folder as seen from the document ("" for a document inside
// the folder, SaveComplete).
func (s *saveSnap) render(i int, mode renderMode, folder string) string {
	d := s.docs[i]
	var b strings.Builder
	if i == 0 && mode == renderComplete && s.url != "" {
		// the "saved from" comment of saved pages (as Chromium writes)
		u := s.url
		if len(u) > 2000 {
			u = u[:2000]
		}
		u = strings.NewReplacer("--", "%2D%2D", ">", "%3E").Replace(u)
		b.WriteString("<!-- saved from url=(" + padNum(len(u)) + ")" + u + " -->\n")
	}
	for _, pc := range d.pieces {
		switch pc.kind {
		case pLit:
			b.WriteString(pc.s)
		case pRes:
			v := s.resURL(pc.s, mode, folder)
			b.WriteString(escapeMaybe(v, pc.attr))
		case pLink:
			b.WriteString(escapeMaybe(pc.s, pc.attr))
		case pCSS:
			css := s.rewriteCSS(pc.s, pc.base, mode, folder)
			if pc.attr {
				b.WriteString(escapeAttr(css))
			} else {
				b.WriteString(escapeRawText(css, "style"))
			}
		case pFrame:
			b.WriteString(escapeMaybe(s.frameURL(pc.frame, mode, folder), pc.attr))
		}
	}
	return b.String()
}

func padNum(n int) string {
	s := itoa(n)
	for len(s) < 4 {
		s = "0" + s
	}
	return s
}

func escapeMaybe(s string, attr bool) string {
	if attr {
		return escapeAttr(s)
	}
	return escapeText(s)
}

// resURL maps a resource URL (with its fragment) to what the saved file
// references.
func (s *saveSnap) resURL(absFrag string, mode renderMode, folder string) string {
	abs, frag := absFrag, ""
	if i := strings.IndexByte(absFrag, '#'); i >= 0 {
		abs, frag = absFrag[:i], absFrag[i:]
	}
	r := s.res[abs]
	switch mode {
	case renderComplete:
		if r != nil && r.ok && r.name != "" {
			return joinFolder(folder, r.name) + frag
		}
		if r != nil && r.blocked {
			return "about:blank" // a blocked tracker is not fetched when the file is opened
		}
	}
	return absFrag
}

func joinFolder(folder, name string) string {
	esc := (&url.URL{Path: name}).EscapedPath()
	if folder == "" {
		return esc
	}
	return (&url.URL{Path: folder}).EscapedPath() + "/" + esc
}

// frameURL is the reference of frame document i.
func (s *saveSnap) frameURL(i int, mode renderMode, folder string) string {
	switch mode {
	case renderComplete:
		return joinFolder(folder, s.frameName(i))
	case renderMHTML:
		return s.frameLocation(i)
	}
	return s.docs[i].url
}

func (s *saveSnap) frameName(i int) string { return "frame-" + itoa(i) + ".html" }

// frameLocation is the Content-Location of document i in an MHTML file:
// its URL when no other document of the archive has it, else a cid: URL.
func (s *saveSnap) frameLocation(i int) string {
	u := s.docs[i].url
	if strings.HasPrefix(u, "http:") || strings.HasPrefix(u, "https:") || strings.HasPrefix(u, "file:") {
		if _, isRes := s.res[stripFrag(u)]; !isRes {
			unique := true
			for j, d := range s.docs {
				if j != i && stripFrag(d.url) == stripFrag(u) {
					unique = false
					break
				}
			}
			if unique {
				return u
			}
		}
	}
	return "cid:frame-" + itoa(i) + "@" + brand.ID
}

func stripFrag(u string) string {
	if i := strings.IndexByte(u, '#'); i >= 0 {
		return u[:i]
	}
	return u
}

// rewriteCSS rewrites the url()s of CSS text resolved against base.
func (s *saveSnap) rewriteCSS(text, base string, mode renderMode, folder string) string {
	bu, err := url.Parse(base)
	if err != nil {
		return text
	}
	return pagesave.RewriteCSSURLs(text, func(raw string) (string, bool) {
		if raw == "" || strings.HasPrefix(raw, "#") || strings.HasPrefix(strings.ToLower(raw), "data:") {
			return "", false
		}
		u, err := netload.Resolve(bu, raw)
		if err != nil || u == nil {
			return "", false
		}
		return s.resURL(u.String(), mode, folder), true
	})
}

// complete renders the SaveComplete files.
func (s *saveSnap) complete(folder string) ([]byte, []SavedFile) {
	n := pagesave.NewNamer()
	for i := 1; i < len(s.docs); i++ {
		n.Reserve(s.frameName(i))
	}
	for _, k := range s.order {
		r := s.res[k]
		switch {
		case r.ok && r.gen != "":
			r.name = n.Name("https://x/"+r.gen, r.ctype)
		case r.ok:
			r.name = n.Name(r.url, r.ctype)
		}
	}
	var files []SavedFile
	for _, k := range s.order {
		r := s.res[k]
		if !r.ok {
			continue
		}
		data := r.data
		if r.css {
			data = []byte(s.rewriteCSS(string(r.data), r.sheetBase(), renderComplete, ""))
		}
		files = append(files, SavedFile{Name: r.name, Data: data})
	}
	for i := 1; i < len(s.docs); i++ {
		files = append(files, SavedFile{Name: s.frameName(i), Data: []byte(s.render(i, renderComplete, ""))})
	}
	return []byte(s.render(0, renderComplete, folder)), files
}

// mhtml renders the SaveMHTML file.
func (s *saveSnap) mhtml() ([]byte, error) {
	a := &pagesave.Archive{Subject: s.title, Date: time.Now(), SnapshotLocation: s.url}
	a.Parts = append(a.Parts, &pagesave.Part{ContentType: "text/html", Charset: "utf-8", Location: s.url,
		Data: []byte(s.render(0, renderMHTML, ""))})
	for _, k := range s.order {
		r := s.res[k]
		if !r.ok {
			continue
		}
		data := r.data
		if r.css {
			data = []byte(s.rewriteCSS(string(r.data), r.sheetBase(), renderMHTML, ""))
		}
		ct := r.ctype
		if ct == "" {
			ct = "application/octet-stream"
		}
		part := &pagesave.Part{ContentType: ct, Location: r.url, Data: data}
		if strings.HasPrefix(r.url, "cid:") {
			part.ContentID = r.url[4:]
		}
		a.Parts = append(a.Parts, part)
	}
	for i := 1; i < len(s.docs); i++ {
		loc := s.frameLocation(i)
		part := &pagesave.Part{ContentType: "text/html", Charset: "utf-8", Location: loc,
			Data: []byte(s.render(i, renderMHTML, ""))}
		if strings.HasPrefix(loc, "cid:") {
			part.ContentID = loc[4:]
		}
		a.Parts = append(a.Parts, part)
	}
	var buf bytes.Buffer
	if err := pagesave.WriteMHTML(&buf, a); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// sheetBase is the URL a saved style sheet's relative URLs resolve
// against: its own URL, or the base of a constructed sheet.
func (r *saveRes) sheetBase() string {
	if r.gen != "" && r.cssBase != "" {
		return r.cssBase
	}
	return r.url
}
