package engine

import (
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"testing"

	"browser/netload"
)

// file: documents have opaque, per-document origins (Chrome's model,
// docs/security-status.md top 1): fetch()/XHR of other files fail, embedded
// files load but are cross-origin (tainted canvas, no cssRules, no
// access into file: frames), and the profile directory is never
// reachable, even through symlinks or "..".
func TestFileDocumentIsolation(t *testing.T) {
	dir := t.TempDir()
	prof := filepath.Join(dir, "profile")
	write := func(name, s string) {
		t.Helper()
		p := filepath.Join(dir, name)
		os.MkdirAll(filepath.Dir(p), 0o700)
		if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writePNG := func(name string) {
		t.Helper()
		f, err := os.Create(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		img := image.NewRGBA(image.Rect(0, 0, 1, 1))
		img.SetRGBA(0, 0, color.RGBA{R: 23, G: 45, B: 67, A: 255})
		png.Encode(f, img)
		f.Close()
	}
	write("secret.txt", "SECRET")
	write("s.css", "p { color: red }")
	write("f.html", "<p>frame</p>")
	writePNG("p.png")
	os.MkdirAll(prof, 0o700)
	writePNG("profile/p.png")
	write("profile/cookies.json", "COOKIES")
	if err := os.Symlink(prof, filepath.Join(dir, "link")); err != nil {
		t.Skip("symlinks unavailable:", err)
	}
	write("a.html", `<!DOCTYPE html><link rel=stylesheet href="s.css"><iframe src="f.html"></iframe><script>
fetch('secret.txt').then(function(r){ return r.text() }).then(function(s){ console.log('FETCH:' + s) }, function(e){ console.log('FETCH:' + e.name) });
var x = new XMLHttpRequest();
try { x.open('GET', 'secret.txt'); x.onload = function(){ console.log('XHR:' + x.responseText) }; x.onerror = function(){ console.log('XHR:error') }; x.send() } catch (e) { console.log('XHR:' + e.name) }
fetch('profile/cookies.json').then(function(){ console.log('PROFFETCH:read') }, function(e){ console.log('PROFFETCH:' + e.name) });
function img(name, src) {
  var im = new Image();
  im.onload = function(){
    var c = document.createElement('canvas'); c.width = c.height = 1;
    var g = c.getContext('2d'); g.drawImage(im, 0, 0);
    try { console.log(name + ':' + g.getImageData(0,0,1,1).data[0]) } catch (e) { console.log(name + ':' + e.name) }
  };
  im.onerror = function(){ console.log(name + ':error') };
  im.src = src;
}
img('IMG', 'p.png');
img('PROFIMG', 'profile/p.png');
img('LINKIMG', 'link/p.png');
img('DOTDOT', 'link/../profile/p.png');
img('PROC', 'file:///proc/self/environ');
window.onload = function(){
  try { document.styleSheets[0].cssRules; console.log('CSSOM:readable') } catch (e) { console.log('CSSOM:' + e.name) }
  try { var d = document.querySelector('iframe').contentDocument; console.log('FRAME:' + (d ? d.body.textContent : 'null')) } catch (e) { console.log('FRAME:' + e.name) }
  try { localStorage.setItem('k', 'v'); console.log('LS:' + localStorage.getItem('k')) } catch (e) { console.log('LS:' + e.name) }
  console.log('ORIGIN:' + location.origin);
};
</script>`)
	ld := netload.NewLoader()
	ld.ProtectedPaths = []string{prof}
	tp := newWebPage(t, func(c *Config) { c.Loader = ld })
	tp.load(netload.FilePathToURL(filepath.Join(dir, "a.html")))
	want := []string{"FETCH:TypeError", "XHR:error", "PROFFETCH:TypeError", "IMG:SecurityError",
		"PROFIMG:error", "LINKIMG:error", "DOTDOT:error", "PROC:error",
		"CSSOM:SecurityError", "FRAME:null", "LS:v", "ORIGIN:null"}
	for _, w := range want {
		if !waitLog(tp, w) {
			t.Errorf("missing %q in %v", w, tp.logs.get("log "))
		}
	}
	noLog(t, tp, "FETCH:SECRET", "file: fetch read another file")
	noLog(t, tp, "XHR:SECRET", "file: XHR read another file")
}

// A web page can never load or navigate to file: URLs.
func TestWebPageCannotLoadFiles(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "secret.txt"), []byte("SECRET"), 0o600)
	fu := netload.FilePathToURL(filepath.Join(dir, "secret.txt"))
	s := newSecSites(t, map[string]secRoute{
		"A/": {body: `<script>
fetch('` + fu + `').then(function(){ console.log('WEBFETCH:read') }, function(e){ console.log('WEBFETCH:' + e.name) });
var im = new Image(); im.onload = function(){ console.log('WEBIMG:load') }; im.onerror = function(){ console.log('WEBIMG:error') }; im.src = '` + fu + `';
</script>`},
	})
	tp := newWebPage(t)
	tp.load(s.A.URL + "/")
	for _, w := range []string{"WEBFETCH:TypeError", "WEBIMG:error"} {
		if !waitLog(tp, w) {
			t.Errorf("missing %q in %v", w, tp.logs.get("log "))
		}
	}
}
