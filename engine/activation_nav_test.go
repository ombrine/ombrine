package engine

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"browser/media/mediatest"
)

// TestUserActivationAcrossNavigation: navigator.userActivation reports
// the document's own activation (false, then true after a click), and,
// as Chromium's HadStickyUserActivationBeforeNavigation, the autoplay
// policy lets a document play with sound when it replaced a same-origin
// document that had sticky activation (a reload, a same-origin link),
// without that showing in navigator.userActivation; a cross-origin
// navigation drops it.
func TestUserActivationAcrossNavigation(t *testing.T) {
	mediatest.Register()
	file := mediatest.File(mediatest.Spec{Video: true, Audio: true, W: 64, H: 32, FPS: 10, Duration: 5 * time.Second})
	page := func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/m.fake":
			w.Header().Set("Content-Type", "video/x-fake")
			w.Write(file)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!doctype html><body style="margin:0"><button id=b style="width:100px;height:40px">b</button><video id=v src="/m.fake"></video><script>
const ua = () => navigator.userActivation.hasBeenActive + "/" + navigator.userActivation.isActive;
document.body.dataset.ua = ua();
document.body.dataset.same = String(navigator.userActivation === navigator.userActivation) + "/" + Object.prototype.toString.call(navigator.userActivation);
v.play().then(() => document.body.dataset.play = "ok", e => document.body.dataset.play = e.name);
b.onclick = () => { document.body.dataset.clicked = ua(); };
</script>`)
	}
	srv := httptest.NewServer(http.HandlerFunc(page))
	defer srv.Close()
	other := httptest.NewServer(http.HandlerFunc(page))
	defer other.Close()
	tp := newTestPage(t, false, func(c *Config) { c.ScriptingEnabled = true })
	attr := func(name string) string {
		var v string
		tp.do(func(d *Doc) {
			if b := d.Document().Body(); b != nil {
				v, _ = b.GetAttribute(name)
			}
		})
		return v
	}
	waitAttr := func(name string) string {
		t.Helper()
		deadline := time.Now().Add(testTimeout)
		for time.Now().Before(deadline) {
			if v := attr(name); v != "" {
				return v
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("timeout waiting for data-%s at %s", name, tp.url())
		return ""
	}
	tp.load(srv.URL + "/a")
	if got := waitAttr("data-play"); got != "NotAllowedError" {
		t.Errorf("first load: play %q, want NotAllowedError (no activation)", got)
	}
	if got := attr("data-ua"); got != "false/false" {
		t.Errorf("first load: userActivation %q", got)
	}
	if got := attr("data-same"); got != "true/[object UserActivation]" {
		t.Errorf("navigator.userActivation identity/brand %q", got)
	}
	tp.click("b")
	if got := waitAttr("data-clicked"); got != "true/true" {
		t.Errorf("in the click handler: userActivation %q, want true/true", got)
	}
	// reload: the same-origin activation carries over for autoplay only
	tp.Reload()
	tp.waitFor("reload", func(d *Doc) bool {
		b := d.Document().Body()
		if b == nil {
			return false
		}
		_, clicked := b.GetAttribute("data-clicked")
		return !clicked && b.HasAttribute("data-play")
	})
	if got := attr("data-play"); got != "ok" {
		t.Errorf("after a reload: play %q, want ok (activation carried over)", got)
	}
	if got := attr("data-ua"); got != "false/false" {
		t.Errorf("after a reload: userActivation %q, want false/false", got)
	}
	// a same-origin navigation keeps it, transitively
	tp.load(srv.URL + "/c")
	if got := waitAttr("data-play"); got != "ok" {
		t.Errorf("same-origin navigation: play %q, want ok", got)
	}
	// a cross-origin navigation drops it
	tp.load(other.URL + "/x")
	if got := waitAttr("data-play"); got != "NotAllowedError" {
		t.Errorf("cross-origin navigation: play %q, want NotAllowedError", got)
	}
	if !strings.HasPrefix(tp.url(), other.URL) {
		t.Errorf("url %s", tp.url())
	}
}
