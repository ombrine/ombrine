package engine

import (
	"strings"
	"sync"
	"testing"
	"time"

	"browser/platform"
	"browser/profile"
)

// fakeNotifier records what the engine shows.
type fakeNotifier struct {
	mu     sync.Mutex
	shown  []Notification
	events map[uint64]func(NotificationEvent)
	closed []uint64
}

func (f *fakeNotifier) ShowNotification(n Notification, ev func(NotificationEvent)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.shown = append(f.shown, n)
	if f.events == nil {
		f.events = map[uint64]func(NotificationEvent){}
	}
	f.events[n.ID] = ev
}

func (f *fakeNotifier) CloseNotification(id uint64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = append(f.closed, id)
}

func (f *fakeNotifier) snapshot() ([]Notification, []uint64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Notification(nil), f.shown...), append([]uint64(nil), f.closed...)
}

func (f *fakeNotifier) fire(id uint64, e NotificationEvent) {
	f.mu.Lock()
	ev := f.events[id]
	f.mu.Unlock()
	ev(e)
}

func TestNotifications(t *testing.T) {
	s := newServer(t, map[string]string{
		"/n": `<!doctype html><body style="margin:0"><button id=b style="width:200px;height:100px;display:block" onclick="ask('click')">notify</button><script>
function ask(why){ Notification.requestPermission().then(function(s){ console.log('REQ-' + why + ':' + s) }) }
function show(title, opts, name){ var n = new Notification(title, opts); ['show','click','close','error'].forEach(function(k){ n.addEventListener(k, function(){ console.log('EV-' + name + ':' + k) }) }); return n }
console.log('PERM:' + Notification.permission)
</script>`,
		"/other": `<!doctype html><p>other`,
	})
	origin := strings.TrimSuffix(s.URL, "/")
	oldRefill := notifRefill
	notifRefill = time.Hour // no refill during the test: the burst is the limit
	t.Cleanup(func() { notifRefill = oldRefill })
	var mu sync.Mutex
	var prompts []PermissionRequest
	answer := PermissionDecision{Allow: true}
	fn := &fakeNotifier{}
	prof := profile.OpenInMemory()
	tp := newWebPage(t, withProfile(prof), func(c *Config) {
		c.Notifier = fn
		c.OnPermissionRequest = func(r PermissionRequest, decide func(PermissionDecision)) {
			mu.Lock()
			prompts = append(prompts, r)
			d := answer
			mu.Unlock()
			decide(d)
		}
	})
	tp.SendInput(platform.FocusEvent{Focused: true})
	tp.load(s.URL + "/n")
	if !waitLog(tp, "PERM:default") {
		t.Fatalf("initial permission: %v", tp.logs.get(""))
	}
	// no gesture: no prompt, "default"
	tp.Eval(`ask('auto')`)
	if !waitLog(tp, "REQ-auto:default") {
		t.Fatalf("request without a gesture: %v", tp.logs.get(""))
	}
	// a notification without permission fires error
	tp.Eval(`show('nope', {}, 'nope')`)
	if !waitLog(tp, "EV-nope:error") {
		t.Fatalf("no error event: %v", tp.logs.get(""))
	}
	mu.Lock()
	np := len(prompts)
	mu.Unlock()
	if np != 0 {
		t.Fatalf("prompted without a gesture")
	}
	tp.clickAt(50, 50)
	if !waitLog(tp, "REQ-click:granted") {
		t.Fatalf("request with a gesture: %v", tp.logs.get(""))
	}
	mu.Lock()
	p0 := prompts[0]
	mu.Unlock()
	if !p0.Notifications || p0.TopOrigin != origin {
		t.Fatalf("prompt %+v", p0)
	}
	if v := NotificationPermission(prof.PermissionPrefs(), origin); v != profile.ToggleAllow {
		t.Fatalf("stored %q", v)
	}
	// show: sanitized text, events, click with activation
	tp.Eval(`var a = show('Hi\u202e there\n', {body: 'line1\nline2\u0007', tag: 't'}, 'a')`)
	tp.waitFor("shown", func(*Doc) bool { sh, _ := fn.snapshot(); return len(sh) == 1 })
	sh, _ := fn.snapshot()
	n0 := sh[0]
	if n0.Title != "Hi there" || n0.Body != "line1\nline2" || n0.Origin != origin || n0.Tag != "t" {
		t.Fatalf("notification %+v", n0)
	}
	fn.fire(n0.ID, NotificationShown)
	tp.do(func(d *Doc) { d.ds.consumeActivation() }) // the earlier click's
	fn.fire(n0.ID, NotificationClicked)
	if !waitLog(tp, "EV-a:click") || !waitLog(tp, "EV-a:show") {
		t.Fatalf("events: %v", tp.logs.get("log EV-a"))
	}
	active := false
	tp.do(func(d *Doc) { active = d.ds.hasTransientActivation() })
	if !active {
		t.Errorf("a notification click gives no transient activation")
	}
	// the same tag replaces it: closed quietly, no close event
	tp.Eval(`var b = show('second', {tag: 't'}, 'b')`)
	tp.waitFor("replaced", func(*Doc) bool { sh, cl := fn.snapshot(); return len(sh) == 2 && len(cl) == 1 })
	sh, cl := fn.snapshot()
	if cl[0] != n0.ID {
		t.Fatalf("closed %v, want %d", cl, n0.ID)
	}
	fn.fire(n0.ID, NotificationClicked) // replaced: ignored
	// close() asks the notifier and fires close
	tp.Eval(`b.close()`)
	if !waitLog(tp, "EV-b:close") {
		t.Fatalf("close(): %v", tp.logs.get("log EV-b"))
	}
	_, cl = fn.snapshot()
	if len(cl) != 2 || cl[1] != sh[1].ID {
		t.Fatalf("closed %v", cl)
	}
	// the rate limit: the burst was taken by a and b; the next two pass, then errors
	tp.Eval(`for (var i = 0; i < 4; i++) show('r' + i, {}, 'r' + i)`)
	if !waitLog(tp, "EV-r3:error") || !waitLog(tp, "EV-r2:error") {
		t.Fatalf("rate limit: %v", tp.logs.get("log EV-r"))
	}
	if len(tp.logs.get("log EV-r0:error")) != 0 {
		t.Fatalf("first within the burst refused")
	}
	if len(tp.logs.get("warn Notification was not shown")) == 0 {
		t.Errorf("no console warning for the rate limit")
	}
	if l := tp.logs.get("log EV-a:close"); len(l) != 0 {
		t.Fatalf("replaced notification fired close")
	}
	// navigating away closes the document's notifications
	sh, cl = fn.snapshot()
	nShown, nClosed := len(sh), len(cl)
	tp.load(s.URL + "/other")
	tp.waitFor("closed on unload", func(*Doc) bool { _, cl := fn.snapshot(); return len(cl) > nClosed })
	if nShown != 4 {
		t.Fatalf("shown %d", nShown)
	}
	// a remembered block: denied without a prompt
	if err := SetNotificationPermission(prof.PermissionPrefs(), origin, profile.ToggleBlock); err != nil {
		t.Fatal(err)
	}
	tp.load(s.URL + "/n")
	if !waitLog(tp, "PERM:denied") {
		t.Fatalf("blocked origin: %v", tp.logs.get("log PERM"))
	}
	sites := NotificationPermissionSites(prof.PermissionPrefs())
	if len(sites) != 1 || sites[0].Origin != origin || sites[0].Value != profile.ToggleBlock {
		t.Fatalf("sites %+v", sites)
	}
}

func TestNotificationDismissEmbargo(t *testing.T) {
	ps := profile.OpenInMemory().Prefs()
	o := "https://a.example"
	for i := 0; i < embargoDismissals; i++ {
		_ = updateNotifPerm(ps, o, func(r *notifPermRecord) {
			r.Dismissals++
			if r.Dismissals >= embargoDismissals {
				r.Until = permNow().Add(embargoDuration).Unix()
			}
		})
	}
	s := NotificationPermissionSites(ps)
	if len(s) != 1 || s[0].EmbargoUntil.IsZero() {
		t.Fatalf("embargo %+v", s)
	}
	if err := ClearNotificationPermissions(ps, o); err != nil || len(NotificationPermissionSites(ps)) != 0 {
		t.Fatalf("clear: %v %+v", err, NotificationPermissionSites(ps))
	}
	if SetNotificationPermission(ps, "file:///x", profile.ToggleAllow) == nil {
		t.Fatal("non-http origin accepted")
	}
}

func TestSanitizeNotifText(t *testing.T) {
	for _, c := range []struct {
		in, want string
		multi    bool
		max      int
	}{
		{"a\u202eb\u2066c", "abc", false, 10},
		{"  a \n\n b\t", "a b", false, 10},
		{"a\r\nb\x00", "a\nb", true, 10},
		{"abcdef", "abc…", false, 3},
		{"\xff\xfeok", "ok", false, 10},
	} {
		if got := sanitizeNotifText(c.in, c.max, c.multi); got != c.want {
			t.Errorf("sanitize(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	long := strings.Repeat("é", 100000)
	if got := sanitizeNotifText(long, maxNotifBody, true); len([]rune(got)) != maxNotifBody+1 {
		t.Errorf("long text: %d runes", len([]rune(got)))
	}
}
