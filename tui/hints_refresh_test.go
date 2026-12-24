package tui

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// TestTUIHintsFollowMutation: a script inserts buttons before the hinted
// links while the hints are up (a cookie banner). The label the user read
// on a link still follows that link, and the new buttons get labels of
// their own (dogfood round 2: hints kept element indices and clicked the
// inserted banner).
func TestTUIHintsFollowMutation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		switch r.URL.Path {
		case "/":
			w.Write([]byte(`<!DOCTYPE html><title>hints</title><body><div id=top></div>
<p><a href="/one">Target one</a></p><p><a href="/two">Target two</a></p>
<script>
setTimeout(() => {
  const top = document.getElementById('top');
  for (const name of ['Banner A', 'Banner B']) {
    const b = document.createElement('button');
    b.textContent = name;
    b.onclick = () => { document.title = 'clicked ' + name; document.body.append('Clicked ' + name); };
    top.append(b);
  }
}, 1200);
</script></body>`))
		case "/one":
			w.Write([]byte(`<!DOCTYPE html><title>one</title><p>This is page one.`))
		default:
			w.Write([]byte(`<!DOCTYPE html><title>two</title><p>This is page two.`))
		}
	}))
	defer srv.Close()
	r := startTUI(t, srv.URL+"/", 80, 24)
	r.waitText("Target two")
	r.ft.send("f")
	r.waitText("Hints:")
	// the label on "Target one" before the banner comes
	label := func(sc, word string) string {
		for _, l := range strings.Split(sc, "\n") {
			if i := strings.Index(l, word[1:]); i > 0 {
				return strings.TrimSpace(l[i-1 : i])
			}
		}
		return ""
	}
	sc := r.ft.emu.screen()
	before := label(sc, "Target one")
	if before == "" {
		t.Fatalf("no hint on Target one:\n%s", sc)
	}
	r.wait("banner", func(sc string) bool { return strings.Contains(sc, "anner A") && strings.Contains(sc, "anner B") })
	time.Sleep(300 * time.Millisecond)
	sc = r.ft.emu.screen()
	if got := label(sc, "Target one"); got != before {
		t.Fatalf("label of Target one changed from %q to %q:\n%s", before, got, sc)
	}
	// the buttons have labels (not the plain "B" of "Banner")
	for _, l := range strings.Split(sc, "\n") {
		if strings.Contains(l, "anner A") && strings.Contains(l, "[Banner A]") {
			t.Fatalf("no hint on the new banner:\n%s", sc)
		}
	}
	r.ft.send(before)
	r.waitText("This is page one.")
}

func TestSameDocLink(t *testing.T) {
	for _, c := range []struct {
		link, cur string
		want      bool
	}{
		{"http://a/p#x", "http://a/p", true},
		{"http://a/p#x", "http://a/p#y", true},
		{"#top", "http://a/p", true},
		{"JavaScript:void(0)", "http://a/p", true},
		{"http://a/q#x", "http://a/p", false},
		{"http://a/p", "http://a/p", false},
		{"http://a/p?x#y", "http://a/p", false},
	} {
		if got := sameDocLink(c.link, c.cur); got != c.want {
			t.Errorf("sameDocLink(%q, %q) = %v", c.link, c.cur, got)
		}
	}
}

// TestTUIHintsLayout: labels of adjacent one-cell links do not cover one
// another, a label at the right edge is whole, and links right of the
// screen get none (dogfood round 2).
func TestTUIHintsLayout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		var b strings.Builder
		b.WriteString(`<!DOCTYPE html><title>layout</title><body style="margin:0"><p>`)
		for i := 0; i < 12; i++ {
			b.WriteString(`<a href="/x">x</a>`)
		}
		b.WriteString(`</p><p style="text-align:right"><a href="/e">Edge</a></p>
<p style="margin-left:150ch;white-space:nowrap"><a href="/o">Off</a></p>`)
		w.Write([]byte(b.String()))
	}))
	defer srv.Close()
	r := startTUI(t, srv.URL+"/", 80, 16)
	r.waitText("xxxxxxxxxxxx")
	r.ft.send("f")
	sc := r.waitText("Hints:")
	if !strings.Contains(sc, "aaasadafagahajakalsasssd") {
		t.Errorf("labels of adjacent links overlap:\n%s", sc)
	}
	if !strings.Contains(sc, "sf") || strings.Contains(sc, "sg") {
		t.Errorf("want 13 labels (the link right of the screen has none, the edge label is whole):\n%s", sc)
	}
}
