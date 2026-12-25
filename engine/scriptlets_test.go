package engine

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"browser/contentblock"
	"browser/netload"
)

// TestEngineScriptletsPerHostFramesAndControls verifies that:
//   - scriptlets apply to matching hosts before any page script runs;
//   - frames get scriptlets selected by their own host (and about:blank/srcdoc
//     frames inherit their parent's host);
//   - turning JavaScript off disables scriptlets cleanly;
//   - turning the content blocker off or pausing it disables scriptlets;
//   - unknown scriptlets are skipped silently and counted in about:blocked.
func TestEngineScriptletsPerHostFramesAndControls(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/top", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<!doctype html><body>
			<script>
				window.topFlag = true;
				window.topSeen = String(window.topFlag) + ":" + String(window.frameOnlyFlag);
			</script>
			<iframe id="f1" src="http://localhost:` + strings.Split(r.Host, ":")[1] + `/frame"></iframe>
			<iframe id="f2" srcdoc="<script>window.topFlag = true; parent.srcdocSeen = String(window.topFlag);</script>"></iframe>
		</body>`))
	})
	mux.HandleFunc("/frame", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<!doctype html><body><script>
			window.frameOnlyFlag = true;
			window.topFlag = true;
			window.frameSeen = String(window.frameOnlyFlag) + ":" + String(window.topFlag);
		</script></body>`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	rules := strings.Join([]string{
		`127.0.0.1##+js(set-constant, topFlag, false)`,
		`127.0.0.1##+js(unknown-demo-scriptlet, arg1)`,
		`localhost##+js(set-constant, frameOnlyFlag, false)`,
	}, "\n") + "\n"

	tp, svc := cbTestPage(t, rules, nil)
	tp.load(srv.URL + "/top")
	tp.waitFor("frames loaded", func(d *Doc) bool {
		return len(d.ds.childFrames()) == 2
	})

	// Top document (127.0.0.1): topFlag forced false, frameOnlyFlag untouched (undefined)
	wantJS(t, tp, "window.topSeen", `"false:undefined"`)

	// srcdoc iframe inherits parent's host (127.0.0.1): topFlag forced false
	wantJSSoon(t, tp, "window.srcdocSeen || ''", `"false"`)

	// Cross-host iframe (localhost): frameOnlyFlag forced false, topFlag stays true
	var frameGot string
	tp.waitFor("localhost frame script", func(d *Doc) bool {
		for _, c := range d.ds.childFrames() {
			if c.url != nil && c.url.Hostname() == "localhost" && c.win != nil {
				if ww, ok := c.win.(*webWindow); ok {
					if v, err := ww.Window.Eval("window.frameSeen || ''"); err == nil && v.IsString() && v.StringValue() != "" {
						frameGot = v.StringValue()
						return true
					}
				}
			}
		}
		return false
	})
	if frameGot != "false:true" {
		t.Errorf("localhost frame saw %q, want %q", frameGot, "false:true")
	}

	// Unknown scriptlet counted in about:blocked page log
	logID := tp.ContentBlockLogID()
	if logID == 0 {
		t.Fatal("expected non-zero ContentBlockLogID")
	}
	tp.load("about:blocked?page=" + itoaU64(logID))
	blockedText := docText(tp)
	if !strings.Contains(blockedText, "Scriptlets:") || !strings.Contains(blockedText, "not supported") {
		t.Errorf("about:blocked missing scriptlet summary: %q", blockedText)
	}

	// Blocker paused: scriptlets do not run
	svc.Pause(5 * time.Minute)
	tp.load(srv.URL + "/top")
	wantJS(t, tp, "window.topSeen", `"true:undefined"`)
	svc.Resume()

	// Blocker off: scriptlets do not run
	svc.SetPolicy(contentblock.Policy{Enabled: false})
	tp.load(srv.URL + "/top")
	wantJS(t, tp, "window.topSeen", `"true:undefined"`)
	svc.SetPolicy(contentblock.Policy{Enabled: true})

	// JavaScript disabled: no window/scriptlets run and page loads cleanly
	svc2 := contentblock.New(contentblock.Options{Rules: rules})
	l2 := netload.NewLoader()
	l2.Blocker = svc2
	tpNoJS := newTestPage(t, false, func(c *Config) {
		c.Loader = l2
		c.ScriptingEnabled = false
	})
	tpNoJS.load(srv.URL + "/top")
	tpNoJS.do(func(d *Doc) {
		if _, ok := d.ds.win.(*webWindow); ok {
			t.Error("JS-off page created a webWindow")
		}
	})
}

func TestEngineScriptletExecutableSkipLogged(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<!doctype html><body><script>window.orig = 1;</script><button id="b">ok</button></body>`))
	}))
	defer srv.Close()

	rules := strings.Join([]string{
		`127.0.0.1##+js(trusted-replace-node-text, script, window.orig = 1;, window.pwn = 1;)`,
		`127.0.0.1##+js(trusted-set-attr, #b, onclick, window.pwn2 = 1;)`,
		`127.0.0.1##+js(trusted-set-constant, cfg.code, window.pwn3 = 1;)`,
		`127.0.0.1##+js(set-local-storage-item, window.pwn4=1, true)`,
		`127.0.0.1##+js(trusted-set-constant, cfg.arr, 'json:[1,2,3]')`,
	}, "\n") + "\n"

	tp, _ := cbTestPage(t, rules, nil)
	tp.load(srv.URL + "/")
	wantJS(t, tp, "window.orig", "1")
	wantJS(t, tp, "typeof window.pwn", `"undefined"`)
	wantJS(t, tp, "typeof window.pwn2", `"undefined"`)
	wantJS(t, tp, "typeof window.pwn3", `"undefined"`)
	wantJS(t, tp, "localStorage.length", "0")

	logID := tp.ContentBlockLogID()
	if logID == 0 {
		t.Fatal("expected non-zero ContentBlockLogID")
	}
	tp.load("about:blocked?page=" + itoaU64(logID))
	blockedText := docText(tp)
	if !strings.Contains(blockedText, "executable target") {
		t.Errorf("about:blocked missing executable-skip count: %q", blockedText)
	}
	if !strings.Contains(blockedText, "disallowed value") {
		t.Errorf("about:blocked missing disallowed-value skip count: %q", blockedText)
	}
}

func itoaU64(n uint64) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}
