package engine

import (
	"strings"
	"testing"
)

// Independent review (Neon) H3: an @import of a URL already on the import
// chain is a cycle and is not fetched again (Chromium skips it). A sheet
// importing itself k times used to cost k+k^2+...+k^5 fetches.
func TestNeonImportCycleNotRefetched(t *testing.T) {
	self := strings.Repeat(`@import "/a.css";`, 6) + `@import "/b.css"; #x { height: 10px; display: block }`
	s := newServer(t, map[string]string{
		"/p":     `<link rel=stylesheet href="/a.css"><style>@import "/c.css";</style><div id=x></div>`,
		"/a.css": self,
		"/b.css": `@import "/a.css"; @import "/b.css#frag"; #x { width: 55px }`,
		"/c.css": `@import "/p"; @import "/c.css";`,
	})
	tp := newTestPage(t, false)
	tp.load(s.URL + "/p")
	tp.do(func(d *Doc) {
		bb, _ := d.Layout().BorderBox(d.Document().GetElementByID("x"))
		if bb.W() != 55 || bb.H() != 10 {
			t.Errorf("x box %v", bb)
		}
	})
	counts := map[string]int{}
	for _, r := range s.requests() {
		counts[r]++
	}
	if counts["GET /a.css"] != 1 || counts["GET /b.css"] != 1 || counts["GET /c.css"] != 1 || counts["GET /p"] != 1 {
		t.Errorf("requests %v", counts)
	}
}
