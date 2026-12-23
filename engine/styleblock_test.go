package engine

import (
	"runtime"
	"strings"
	"testing"
)

// A large inline <style> is parsed once, when the parser closes it, not
// again for every chunk the parser appends to it (700 KB of rules used
// to allocate 1.4 GB against 230 MB for the same sheet as a <link>; 2.8
// MB ran out of memory). The sheet applies once the element is closed,
// also when it is still open when parsing stops early (no end tag).
func TestInlineStyleParsedOnceWhenClosed(t *testing.T) {
	if testing.Short() {
		t.Skip("parses 1.4 MB of CSS twice")
	}
	sheet := strings.Repeat("span{top:1px} ", 50000) + "#x{color:rgb(1,2,3)}"
	alloc := func(page string) (uint64, string) {
		s := newServer(t, map[string]string{"/p": page, "/s.css": sheet})
		tp := newWebPage(t)
		var m0, m1 runtime.MemStats
		runtime.ReadMemStats(&m0)
		tp.load(s.URL + "/p")
		runtime.ReadMemStats(&m1)
		var color string
		tp.do(func(d *Doc) {
			if el := d.ds.doc.GetElementByID("x"); el != nil {
				if cs := d.ds.res.Style(el); cs != nil {
					color = cs.GetPropertyValue("color")
				}
			}
		})
		tp.Close()
		return m1.TotalAlloc - m0.TotalAlloc, color
	}
	link, lc := alloc(`<link rel=stylesheet href="/s.css"><div id=x>x</div>`)
	inline, ic := alloc("<style>" + sheet + "</style><div id=x>x</div>")
	unclosed, uc := alloc("<div id=x>x</div><style>" + sheet)
	t.Logf("allocated: link %d MiB, inline %d MiB, unclosed %d MiB; colors %q %q %q", link>>20, inline>>20, unclosed>>20, lc, ic, uc)
	if lc == "" || ic != lc || uc != lc {
		t.Errorf("colors: link %q, inline %q, unclosed %q", lc, ic, uc)
	}
	if inline > 3*link || unclosed > 3*link {
		t.Errorf("inline sheet allocated %d MiB (unclosed %d MiB), as a <link> %d MiB", inline>>20, unclosed>>20, link>>20)
	}
}
