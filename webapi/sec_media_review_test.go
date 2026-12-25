package webapi_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// TestSecWebAPIMediaDefaultPlaybackRateClamped verifies that setting an
// extreme defaultPlaybackRate (e.g. 1e-9) and calling load() cannot leave
// playbackRate below 0.0625 (which would drive pipeline stretch() into a
// multi-terabyte allocation).
func TestSecWebAPIMediaDefaultPlaybackRateClamped(t *testing.T) {
	e := newEnv(t, `<audio id=a></audio>`)
	got := e.String(`
		var a = document.getElementById('a');
		a.defaultPlaybackRate = 1e-9;
		a.load();
		String(a.playbackRate);
	`)
	if got == "1e-9" {
		t.Fatalf("load() copied unclamped defaultPlaybackRate=1e-9 into playbackRate=%s", got)
	}
}

// TestSecWebAPIMediaNegativeDefaultPlaybackRate verifies that load() does not
// flip a negative defaultPlaybackRate into positive +0.0625 forward playback.
func TestSecWebAPIMediaNegativeDefaultPlaybackRate(t *testing.T) {
	e := newEnv(t, `<audio id=a></audio>`)
	got := e.String(`
		var a = document.getElementById('a');
		a.defaultPlaybackRate = -1;
		a.load();
		String(a.playbackRate);
	`)
	if got != "0" {
		t.Fatalf("load() with defaultPlaybackRate=-1 set playbackRate=%s, want 0", got)
	}
}

// TestSecWebAPICSPTrackRedirectBlocked verifies that a <track src> redirect
// to a cross-origin URL disallowed by CSP media-src is blocked by CSP.
func TestSecWebAPICSPTrackRedirectBlocked(t *testing.T) {
	var evilHits atomic.Int32
	evil := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		evilHits.Add(1)
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Content-Type", "text/vtt")
		fmt.Fprint(w, "WEBVTT\n\n00:00.000 --> 00:05.000\nredirected\n")
	}))
	defer evil.Close()

	good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, evil.URL+"/sub.vtt", http.StatusFound)
	}))
	defer good.Close()

	html := fmt.Sprintf(`<!doctype html><body>
		<video crossorigin="anonymous"><track id="tr" kind="subtitles" default src="%s/redir.vtt"></video>
	</body>`, good.URL)
	e := cspEnv(t, good.URL+"/", "media-src 'self'", "", html)
	e.Run(`
		window._res = 'pending';
		var tr = document.getElementById('tr');
		tr.addEventListener('load', () => { window._res = 'loaded'; });
		tr.addEventListener('error', () => { window._res = 'error'; });
	`)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		e.RunTasks()
		if v := e.String(`window._res`); v != "pending" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	res := e.String(`window._res`)
	if evilHits.Load() > 0 || res == "loaded" {
		t.Fatalf("CSP media-src 'self' bypassed via redirect: res=%s, evilHits=%d", res, evilHits.Load())
	}
}

// TestSecWebAPICSPWorkletRedirectBlocked verifies that audioWorklet.addModule
// redirecting to a cross-origin URL disallowed by CSP script-src-elem is
// blocked by CSP.
func TestSecWebAPICSPWorkletRedirectBlocked(t *testing.T) {
	var evilHits atomic.Int32
	evil := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		evilHits.Add(1)
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Content-Type", "application/javascript")
		fmt.Fprint(w, "registerProcessor('p', class extends AudioWorkletProcessor { process() { return false; } });")
	}))
	defer evil.Close()

	good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		http.Redirect(w, r, evil.URL+"/evil.js", http.StatusFound)
	}))
	defer good.Close()

	html := `<!doctype html><body></body>`
	e := cspEnv(t, good.URL+"/", "script-src-elem 'self' 'unsafe-inline'", "", html)
	res := await(t, e, fmt.Sprintf(`(async () => {
		const ctx = new AudioContext();
		if (!ctx.audioWorklet) return 'no-worklet';
		try {
			await ctx.audioWorklet.addModule(%q);
			return 'loaded';
		} catch (err) {
			return 'blocked:' + err.name;
		}
	})()`, good.URL+"/redir.js"))
	if res == "no-worklet" {
		t.Skip("AudioWorklet not exposed on test URL")
	}
	if evilHits.Load() > 0 || res == "loaded" {
		t.Fatalf("CSP script-src-elem 'self' bypassed via addModule redirect: res=%s, evilHits=%d", res, evilHits.Load())
	}
}
