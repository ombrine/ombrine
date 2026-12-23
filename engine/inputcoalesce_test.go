package engine

import (
	"context"
	"strings"
	"testing"

	"browser/platform"
)

// A cookie-consent banner modelled on amazon.fr's: a POST form whose
// submit button sits inside a [data-action] wrapper; a delegated click
// handler cancels the submission, removes the banner and records the
// choice with an XHR. On the real site every pointer move also runs page
// script, so a burst of moves on the way to the button queued for many
// seconds and the click "did nothing". Moves are now coalesced; the
// click must be handled right after the burst and in order.
const consentBannerPage = `<!DOCTYPE html><html><body style="margin:0">
<div id=main style="height:300px">content</div>
<div id="sp-cc-wrapper"><form id="cos-banner" method="post" action="/cookieprefs"
  style="position:fixed;left:0;right:0;bottom:0;height:80px;background:#eee">
<input type=hidden name=csrf value=t1>
<span data-action="banner-accept-all"><input id="sp-cc-accept" name="action" type="submit" value="Accept"
  style="position:absolute;left:20px;top:20px;width:100px;height:30px"></span>
</form></div>
<script>
var ev = [];
document.addEventListener("mousemove", function (e) { ev.push("move:" + e.clientX + "," + e.clientY); });
["mousedown", "mouseup", "click"].forEach(function (t) {
  document.addEventListener(t, function (e) { ev.push(t + ":" + (e.target.id || e.target.nodeName)); }, true);
});
document.addEventListener("click", function (e) {
  if (!e.target.closest || !e.target.closest('[data-action="banner-accept-all"]')) return;
  e.preventDefault();
  var w = document.getElementById("sp-cc-wrapper");
  w.parentNode.removeChild(w);
  var x = new XMLHttpRequest();
  x.open("POST", "/privacyprefs?accept=1");
  x.setRequestHeader("Content-Type", "application/json");
  x.onloadend = function () { console.log("xhr:" + x.status + ":" + x.responseText); };
  x.send(JSON.stringify({consent: "accept"}));
});
</script></body></html>`

func TestPointerMoveBurstThenClickConsentBanner(t *testing.T) {
	s := newServer(t, map[string]string{
		"/p":            consentBannerPage,
		"/privacyprefs": "saved",
		"/cookieprefs":  "<title>form submitted</title>",
	})
	tp := newWebPage(t)
	tp.load(s.URL + "/p")
	x, y := tp.center("sp-cc-accept")

	// Hold the event loop (a long task) while the window system reports a
	// burst of moves followed by a click, then a move elsewhere.
	started, release := make(chan struct{}), make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		tp.Do(context.Background(), func(*Doc) { close(started); <-release })
	}()
	<-started
	const burst = 200
	for i := 0; i < burst; i++ {
		tp.SendInput(platform.MouseEvent{X: 400 - (400-x)*i/(burst-1), Y: 100 + (y-100)*i/(burst-1), Kind: platform.MouseMove})
	}
	tp.SendInput(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseDown, Button: platform.ButtonLeft, Buttons: 1})
	tp.SendInput(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseUp, Button: platform.ButtonLeft})
	tp.SendInput(platform.MouseEvent{X: 300, Y: 50, Kind: platform.MouseMove})
	tp.SendInput(platform.MouseEvent{X: 310, Y: 60, Kind: platform.MouseMove})
	tp.Page.mu.Lock()
	queued := tp.Page.queue.len()
	tp.Page.mu.Unlock()
	close(release)
	<-done
	if queued > 6 {
		t.Errorf("%d input tasks queued for a burst of %d moves and a click; want moves coalesced", queued, burst)
	}

	tp.waitFor("banner removed", func(d *Doc) bool { return d.Document().GetElementByID("sp-cc-wrapper") == nil })
	tp.waitFor("xhr done", func(*Doc) bool { return len(tp.logs.get("log xhr:")) > 0 })
	tp.idle()

	if got := tp.logs.get("log xhr:"); len(got) != 1 || got[0] != "200:saved" {
		t.Errorf("xhr: %v", got)
	}
	if u := tp.url(); u != s.URL+"/p" {
		t.Errorf("navigated to %q; the submission should have been cancelled", u)
	}
	reqs := strings.Join(s.requests(), " | ")
	if !strings.Contains(reqs, "POST /privacyprefs?accept=1") || strings.Contains(reqs, "/cookieprefs") {
		t.Errorf("requests: %s", reqs)
	}
	// coalesced moves report the latest position, and never move across
	// the click
	tp.Eval(`console.log("ev=" + ev.join(" "))`)
	tp.waitFor("event log", func(*Doc) bool { return len(tp.logs.get("log ev=")) > 0 })
	evs := strings.Fields(tp.logs.get("log ev=")[0])
	want := []string{"move:" + itoa(x) + "," + itoa(y), "mousedown:sp-cc-accept", "mouseup:sp-cc-accept", "click:sp-cc-accept", "move:310,60"}
	if strings.Join(evs, " ") != strings.Join(want, " ") {
		t.Errorf("events (%d moves sent before the click, 2 after)\n got %v\nwant %v", burst, evs, want)
	}
}

// Moves are not coalesced across other input: a move queued before a
// button press keeps its place, and the press sees the pointer there.
func TestPointerMoveCoalescingKeepsOrder(t *testing.T) {
	s := newServer(t, map[string]string{"/p": `<!DOCTYPE html><body style="margin:0">
<div id=a style="width:100px;height:100px">a</div><div id=b style="width:100px;height:100px">b</div>
<script>var ev = [];
["mousemove", "mousedown", "mouseup"].forEach(function (t) {
  document.addEventListener(t, function (e) { ev.push(t + ":" + e.target.id + ":" + e.clientY); });
});</script>`})
	tp := newWebPage(t)
	tp.load(s.URL + "/p")
	started, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		tp.Do(context.Background(), func(*Doc) { close(started); <-release })
	}()
	<-started
	tp.SendInput(platform.MouseEvent{X: 50, Y: 10, Kind: platform.MouseMove})
	tp.SendInput(platform.MouseEvent{X: 50, Y: 20, Kind: platform.MouseMove})
	tp.SendInput(platform.MouseEvent{X: 50, Y: 20, Kind: platform.MouseDown, Button: platform.ButtonLeft, Buttons: 1})
	tp.SendInput(platform.MouseEvent{X: 50, Y: 150, Kind: platform.MouseMove, Buttons: 1})
	tp.SendInput(platform.MouseEvent{X: 50, Y: 160, Kind: platform.MouseMove, Buttons: 1})
	tp.SendInput(platform.MouseEvent{X: 50, Y: 160, Kind: platform.MouseUp, Button: platform.ButtonLeft})
	close(release)
	<-done
	tp.idle()
	tp.Eval(`console.log("ev=" + ev.join(" "))`)
	tp.waitFor("event log", func(*Doc) bool { return len(tp.logs.get("log ev=")) > 0 })
	got := tp.logs.get("log ev=")[0]
	want := "mousemove:a:20 mousedown:a:20 mousemove:b:160 mouseup:b:160"
	if got != want {
		t.Errorf("events\n got %s\nwant %s", got, want)
	}
}
