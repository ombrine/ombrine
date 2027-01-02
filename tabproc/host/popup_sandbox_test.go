//go:build linux || (windows && !nogpu) || (darwin && !ios && !nogpu)

package host

import (
	"image"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"browser/netload"
	"browser/platform"
	"browser/tabproc/proto"
)

// TestTabPopupEscape: a sandboxed document's window.open reaches the
// browser through the real engine and the broker's own record of the
// opener. With allow-popups-to-escape-sandbox in the sandbox the engine
// opens the popup unsandboxed, as in one process, and the broker's
// record allows it; without the token the engine sandboxes the popup and
// the broker narrows it to the opener's own tokens; without
// allow-popups nothing opens at all.
func TestTabPopupEscape(t *testing.T) {
	skipUnavailable(t)
	body := `<script>onclick=()=>{window.open('/pop')};document.title='ready'</script><body style="margin:0;height:100px"><p>x</p></body>`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/escape":
			w.Header().Set("Content-Security-Policy", "sandbox allow-scripts allow-popups allow-popups-to-escape-sandbox")
		case "/sandbox":
			w.Header().Set("Content-Security-Policy", "sandbox allow-scripts allow-popups")
		case "/nopop":
			w.Header().Set("Content-Security-Policy", "sandbox allow-scripts")
		default:
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Write([]byte(`<title>pop</title>`))
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write([]byte(body))
	}))
	defer srv.Close()

	opened := make(chan OpenTab, 4)
	w := newWatcher()
	tab, err := Start(Options{W: 200, H: 100, Scripting: true, Loader: netload.NewLoader(),
		OnFrame:   w.onFrame,
		OnState:   w.onState,
		OnOpenTab: func(r OpenTab) { opened <- r },
		Stderr:    os.Stderr})
	if err != nil {
		t.Fatal(err)
	}
	defer tab.Close()
	click := func() {
		tab.SendInput(platform.MouseEvent{X: 50, Y: 50, Kind: platform.MouseDown, Button: platform.ButtonLeft, Buttons: platform.ButtonsLeft})
		tab.SendInput(platform.MouseEvent{X: 50, Y: 50, Kind: platform.MouseUp, Button: platform.ButtonLeft})
	}
	onPage := func(path string) {
		t.Helper()
		if err := tab.Navigate(srv.URL + path); err != nil {
			t.Fatal(err)
		}
		w.until(t, path, func(s proto.State, _ *image.RGBA) bool {
			return s.URL == srv.URL+path && !s.Loading && s.Title == "ready"
		})
	}
	drain := func() {
		for {
			select {
			case <-opened:
			default:
				return
			}
		}
	}

	drain()
	onPage("/escape")
	click()
	select {
	case r := <-opened:
		if r.Sandboxed {
			t.Errorf("the popup inherited the sandbox although the opener's policy allows the escape: %+v", r)
		}
		if r.URL != srv.URL+"/pop" {
			t.Errorf("popup URL %q", r.URL)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no popup from the sandbox with the escape token")
	}

	drain()
	onPage("/sandbox")
	click()
	select {
	case r := <-opened:
		if !r.Sandboxed {
			t.Fatalf("the popup escaped a sandbox without the token: %+v", r)
		}
		if r.SandboxAllow != "allow-scripts allow-popups" {
			t.Errorf("sandboxed popup allow %q, want the opener's tokens", r.SandboxAllow)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no popup from the sandbox with allow-popups")
	}

	drain()
	onPage("/nopop")
	click()
	select {
	case r := <-opened:
		t.Fatalf("a popup escaped a sandbox without allow-popups: %+v", r)
	case <-time.After(700 * time.Millisecond):
	}
}
