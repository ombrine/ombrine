package pdfrender

import (
	"weak"

	"browser/internal/geom"
	"browser/pdffont"
	"browser/pdfread"
)

// Parsed-font cache, bounded by bytes (PDF-2 of security review 3: it was
// bounded by entry count only, every font object decoded its own copy of
// a shared font program, and the viewer's text worker filled it with no
// user input, about 120 MiB per page of a 5 KB file).
//
// Each cached font is charged an estimate of what it retains: its font
// program, CMaps, width tables and the glyph outlines cached so far. The
// least recently used fonts are evicted over maxFontCacheBytes, and the
// bytes are also charged to Options.Memory when set (the embedder's
// memory budget). Font programs are shared between the font objects that
// use one FontFile stream while any of them is alive (weak pointers), and
// TrueType programs are cut to the extent of their table directory.

// maxFontCacheBytes bounds the parsed fonts a Renderer keeps.
const maxFontCacheBytes = 64 << 20

// Memory is an external memory budget (goroutine-safe). Reserve returns
// false when n more bytes do not fit.
type Memory interface {
	Reserve(n int64) bool
	Release(n int64)
}

// fontProgram is a parsed embedded font program.
type fontProgram struct {
	t1    *pdffont.Type1
	cff   *pdffont.CFF
	tt    *pdffont.TrueType
	fmat  geom.Matrix
	bytes int64 // retained bytes (estimate)
}

type progKey struct {
	ref pdfread.Ref
	key pdfread.Name
}

// fontCost estimates the bytes a parsed font retains, its glyph cache
// excluded.
func (f *pdfFont) fontCost() int64 {
	n := int64(4096) // the struct with its 256-entry tables
	if f.prog != nil {
		n += f.prog.bytes
	}
	for _, c := range []*cmap{f.toUnicode, f.cmap} {
		if c != nil {
			n += 64 + 48*int64(c.entries+len(c.cids)) + 64*int64(len(c.bf)) + 16*int64(len(c.spaces)) + c.bytes
		}
	}
	for _, w := range f.cidWidths {
		n += 32 + 8*int64(len(w.w))
	}
	n += 32*int64(len(f.w2)) + 2*int64(len(f.cidToGID))
	return n
}

func glyphCost(g *glyph) int64 {
	n := int64(96 + len(g.uni))
	if g.path != nil {
		n += int64(len(g.path.Verbs())) + 16*int64(len(g.path.Points()))
	}
	return n
}

// cacheFont adds f under key (r.mu held), evicting the least recently used
// fonts over the budget. It reports whether f was cached.
func (r *Renderer) cacheFontLocked(key pdfread.Object, f *pdfFont) bool {
	if old, ok := r.fonts[key]; ok && old.elem != nil {
		r.evictFontLocked(old)
	}
	cost := f.fontCost()
	if cost > maxFontCacheBytes/2 {
		f.noCache = true
		return false
	}
	for r.fontBytes+cost > maxFontCacheBytes && r.fontLRU.Len() > 0 {
		r.evictFontLocked(r.fontLRU.Back().Value.(*pdfFont))
	}
	for r.opts.Memory != nil && !r.opts.Memory.Reserve(cost) {
		if r.fontLRU.Len() == 0 {
			f.noCache = true
			return false
		}
		r.evictFontLocked(r.fontLRU.Back().Value.(*pdfFont))
	}
	f.cost, f.key = cost, key
	f.elem = r.fontLRU.PushFront(f)
	r.fontBytes += cost
	r.fonts[key] = f
	return true
}

// evictFontLocked drops a cached font (r.mu held). Renders using it keep
// it until they finish; its glyph cache stops growing.
func (r *Renderer) evictFontLocked(f *pdfFont) {
	if f.elem == nil {
		return
	}
	r.fontLRU.Remove(f.elem)
	f.elem = nil
	if r.fonts[f.key] == f {
		delete(r.fonts, f.key)
	}
	n := f.cost + f.glyphBytes
	r.fontBytes -= n
	if r.opts.Memory != nil {
		r.opts.Memory.Release(n)
	}
}

// chargeGlyph accounts a glyph about to be cached in f; false: do not
// cache it (f is not cached, or the budget is full).
func (r *Renderer) chargeGlyph(f *pdfFont, g *glyph) bool {
	n := glyphCost(g)
	r.mu.Lock()
	defer r.mu.Unlock()
	if f.elem == nil {
		return !f.noCache && f.cost == 0 // uncached fonts (direct font dictionaries, the default font) keep a bounded glyph map
	}
	if r.fontBytes+n > maxFontCacheBytes {
		return false
	}
	if r.opts.Memory != nil && !r.opts.Memory.Reserve(n) {
		return false
	}
	f.glyphBytes += n
	r.fontBytes += n
	r.fontLRU.MoveToFront(f.elem)
	return true
}

// flushFontsLocked drops every cached font (r.mu held).
func (r *Renderer) flushFontsLocked() {
	for r.fontLRU.Len() > 0 {
		r.evictFontLocked(r.fontLRU.Back().Value.(*pdfFont))
	}
	r.fonts = map[pdfread.Object]*pdfFont{}
	r.progs = map[progKey]weak.Pointer[fontProgram]{}
}

// sharedProgram returns the live parsed program of k, if any.
func (r *Renderer) sharedProgram(k progKey) *fontProgram {
	r.mu.Lock()
	defer r.mu.Unlock()
	if wp, ok := r.progs[k]; ok {
		if p := wp.Value(); p != nil {
			return p
		}
		delete(r.progs, k)
	}
	return nil
}

func (r *Renderer) shareProgram(k progKey, p *fontProgram) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.progs) > 4096 {
		for k, wp := range r.progs {
			if wp.Value() == nil {
				delete(r.progs, k)
			}
		}
		if len(r.progs) > 4096 {
			return
		}
	}
	r.progs[k] = weak.Make(p)
}
