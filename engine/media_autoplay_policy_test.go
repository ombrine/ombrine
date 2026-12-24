package engine

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"browser/media/mediatest"
)

// framePlayState reports whether the <video id=v> of the page's first
// child frame has started playing (and whether it was found).
func framePlayState(tp *testPage) (playing, found bool) {
	tp.do(func(d *Doc) {
		for _, ch := range d.ds.childFrames() {
			if ch.doc == nil {
				continue
			}
			v := ch.doc.GetElementByID("v")
			if v == nil {
				continue
			}
			found = true
			for _, ds := range []*docState{ch, d.ds} { // (the window that made the element's media state)
				if mw := ds.mediaWin(); mw != nil {
					if st, ok := mw.MediaElementState(v); ok {
						playing = playing || !st.Paused
					}
				}
			}
		}
	})
	return
}

// TestAutoplaySandboxedFrame: the autoplay attribute of a frame with the
// sandboxed automatic features flag (an iframe sandbox or a CSP sandbox
// without allow-scripts) is not processed, even when the embedder sets
// the source later (WPT content-security-policy/sandbox/
// autoplay-disabled-by-csp) and the autoplay policy needs no gesture.
func TestAutoplaySandboxedFrame(t *testing.T) {
	mediatest.Register()
	file := mediatest.File(mediatest.Spec{Video: true, W: 64, H: 32, FPS: 10, Duration: 5 * time.Second})
	for _, c := range []struct {
		name, attr, csp string
		late            bool // the embedder sets the source after the frame loaded
		want            bool
	}{
		{"none", "", "", false, true},
		{"none-late", "", "", true, true},
		{"sandbox-attr", "sandbox", "", false, false},
		{"sandbox-attr-same-origin-late", `sandbox="allow-same-origin"`, "", true, false},
		{"sandbox-allow-scripts", `sandbox="allow-scripts"`, "", false, true},
		{"csp-sandbox", "", "sandbox", false, false},
		{"csp-sandbox-same-origin-late", "", "sandbox allow-same-origin", true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/m.fake":
					w.Header().Set("Content-Type", "video/x-fake")
					w.Write(file)
				case "/f":
					if c.csp != "" {
						w.Header().Set("Content-Security-Policy", c.csp)
					}
					w.Header().Set("Content-Type", "text/html")
					if c.late {
						fmt.Fprint(w, `<!doctype html><video id=v autoplay muted></video>`)
					} else {
						fmt.Fprint(w, `<!doctype html><video id=v autoplay muted src="/m.fake"></video>`)
					}
				default:
					w.Header().Set("Content-Type", "text/html")
					fmt.Fprintf(w, `<!doctype html><iframe id=f %s src="/f"></iframe><script>
f.onload = () => {
  try { if (%v) f.contentWindow.document.getElementById('v').src = '/m.fake?' + Math.random(); }
  catch (e) { document.body.dataset.err = e.name; }
  document.body.dataset.loaded = 1;
};
</script>`, c.attr, c.late)
				}
			}))
			defer srv.Close()
			tp := newTestPage(t, false, func(cf *Config) {
				cf.ScriptingEnabled = true
				cf.AutoplayWithoutGesture = true // as the WPT runner
			})
			tp.Navigate(srv.URL)
			tp.waitFor("frame load", func(d *Doc) bool {
				b := d.Document().Body()
				return b != nil && b.HasAttribute("data-loaded")
			})
			deadline := time.Now().Add(1500 * time.Millisecond)
			playing, found := false, false
			for time.Now().Before(deadline) && !playing {
				playing, found = framePlayState(tp)
				time.Sleep(20 * time.Millisecond)
			}
			if !found {
				t.Fatal("no video in the frame")
			}
			if playing != c.want {
				t.Errorf("autoplayed = %v, want %v", playing, c.want)
			}
		})
	}
}

// TestAutoplayPermissionsPolicyNoGesture: the "autoplay" permissions
// policy holds even when the autoplay policy needs no gesture (Chromium's
// --autoplay-policy=no-user-gesture-required, the WPT runner): a
// cross-origin frame without allow="autoplay", or any frame under
// "Permissions-Policy: autoplay=()", may not play() with sound (WPT
// autoplay-default-permissions-policy, autoplay-disabled-by-permissions-
// policy); the top-level document may.
func TestAutoplayPermissionsPolicyNoGesture(t *testing.T) {
	mediatest.Register()
	file := mediatest.File(mediatest.Spec{Video: true, Audio: true, W: 64, H: 32, FPS: 10, Duration: 5 * time.Second})
	const probe = `<!doctype html><script>
const v = document.createElement('video');
v.src = '/m.fake';
v.play().then(() => document.documentElement.dataset.out = 'allowed',
  e => document.documentElement.dataset.out = e.name);
</script>`
	serve := func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/m.fake" {
			w.Header().Set("Content-Type", "video/x-fake")
			w.Write(file)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, probe)
	}
	other := httptest.NewServer(http.HandlerFunc(serve))
	defer other.Close()
	for _, c := range []struct {
		name, header, frame, allow string
		want                       string // the frame's result ("" top-level only)
	}{
		{"top", "", "", "", ""},
		{"same-origin", "", "/f", "", "allowed"},
		{"cross-origin", "", other.URL + "/f", "", "NotAllowedError"},
		{"cross-origin-allow", "", other.URL + "/f", `allow="autoplay"`, "allowed"},
		{"header-none-same-origin", "autoplay=()", "/f", "", "NotAllowedError"},
		{"header-none-top", "autoplay=()", "", "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			top := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/" {
					serve(w, r)
					return
				}
				if c.header != "" {
					w.Header().Set("Permissions-Policy", c.header)
				}
				w.Header().Set("Content-Type", "text/html")
				if c.frame == "" {
					fmt.Fprint(w, probe)
					return
				}
				fmt.Fprintf(w, `<!doctype html><iframe %s src="%s"></iframe>`, c.allow, c.frame)
			}))
			defer top.Close()
			tp := newTestPage(t, false, func(cf *Config) {
				cf.ScriptingEnabled = true
				cf.AutoplayWithoutGesture = true
			})
			tp.Navigate(top.URL)
			got := ""
			tp.waitFor("result", func(d *Doc) bool {
				doc := d.Document()
				if c.frame != "" {
					doc = nil
					for _, ch := range d.ds.childFrames() {
						doc = ch.doc
					}
				}
				if doc == nil || doc.DocumentElement() == nil {
					return false
				}
				got, _ = doc.DocumentElement().GetAttribute("data-out")
				return got != ""
			})
			want := c.want
			if c.frame == "" {
				want = "allowed"
			}
			if got != want {
				t.Errorf("play() = %q, want %q", got, want)
			}
		})
	}
}
