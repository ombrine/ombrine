package engine

// Regression tests for the security review of the password manager and
// form autofill: a page must not get a dropdown row picked while the
// dropdown is invisible, off screen or only a sliver of it shows (AF-1),
// by a gesture that is not a click on the row (AF-2); address autofill
// must not fill fields the user cannot see (AF-3); generated-password
// presaving must not overwrite a login (AF-5); offers come only from
// what the user typed, and the PDF password prompt is no sign-in form
// (AF-6); the rows do not depend on script-written field values.

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"browser/netload"
	"browser/platform"
	"browser/profile/vault"
)

// afHosts serves pages under any host name (all hosts resolve to one
// test server), for PSL-sibling origins.
func afHosts(t *testing.T, pages map[string]string) (port string, mod func(*Config)) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, ok := pages[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write([]byte(b))
	}))
	t.Cleanup(srv.Close)
	addr := srv.Listener.Addr().String()
	_, port, _ = net.SplitHostPort(addr)
	client := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, addr)
		},
	}}
	return port, func(c *Config) {
		l := netload.NewLoader()
		l.Client = client
		c.Loader = l
	}
}

func afTestAddress(v *vault.Vault) {
	a := vault.Address{}
	a.Set("given-name", "Hana")
	a.Set("family-name", "Ito")
	a.Set("email", "hana@example.org")
	a.Set("street-address", "1 Rue Secrete\nApt 2")
	a.Set("address-level2", "Paris")
	a.Set("postal-code", "75001")
	a.Set("country", "FR")
	a.Set("tel", "+33 1 23 45 67 89")
	if _, err := v.SaveAddress(a); err != nil {
		panic(err)
	}
}

func (tp *testPage) afMenuRect() (r [4]float64, open bool) {
	tp.do(func(d *Doc) {
		if pp := d.ds.in.popup; pp != nil && pp.af != nil {
			open = true
			r = [4]float64{pp.rect.Min.X, pp.rect.Min.Y, pp.rect.Max.X, pp.rect.Max.Y}
		}
	})
	return
}

// AF-1: script focuses a full-viewport field under an opaque cover; the
// dropdown would lie below the viewport. Down, Down, Enter must not fill
// (sibling-subdomain login, saved address).
func TestAutofillKeyboardInvisibleDropdown(t *testing.T) {
	game := `<!doctype html><style>html,body{margin:0;height:100%;overflow:hidden}
form input{position:fixed;left:0;top:0;width:100vw;height:100vh;border:0;padding:0;margin:0}
#cover{position:fixed;left:0;top:0;right:0;bottom:0;background:#134;color:#fff;z-index:10}</style>
<form><input id=u autocomplete=username><input id=p type=password autocomplete=current-password></form>
<div id=cover>Arrow keys move, Enter jumps.</div>
<script>document.getElementById("u").focus({preventScroll:true})</script>`
	addr := `<!doctype html><style>html,body{margin:0;height:100%;overflow:hidden}
form input{position:fixed;left:0;top:0;width:100vw;height:100vh;border:0;padding:0;margin:0}
#cover{position:fixed;left:0;top:0;right:0;bottom:0;background:#134;color:#fff;z-index:10}</style>
<form><input id=n autocomplete=name><input id=e autocomplete=email><input id=t autocomplete=tel></form>
<div id=cover>Arrow keys move, Enter jumps.</div>
<script>document.getElementById("n").focus({preventScroll:true})</script>`
	// the same without the cover: still no dropdown, it cannot fit
	nocover := strings.Replace(game, "<div id=cover>Arrow keys move, Enter jumps.</div>", "", 1)
	port, mod := afHosts(t, map[string]string{"/game": game, "/addr": addr, "/nocover": nocover})
	v := vault.OpenMemory(vault.Options{})
	if err := v.SaveLogin("http://login.example.com:"+port, "victim", "victim-secret-pw", false); err != nil {
		t.Fatal(err)
	}
	afTestAddress(v)
	for _, c := range []struct{ path, read string }{
		{"/game", `[u.value,p.value]`},
		{"/nocover", `[u.value,p.value]`},
		{"/addr", `[n.value,e.value,t.value]`},
	} {
		tp := newWebPage(t, mod, func(c *Config) { c.Vault = v })
		tp.load("http://evil.example.com:" + port + c.path)
		tp.SendInput(platform.FocusEvent{Focused: true})
		tp.idle()
		tp.key("ArrowDown", 0)
		tp.idle()
		if r, open := tp.afMenuRect(); open {
			t.Errorf("%s: dropdown opened at %v (viewport 800x600)", c.path, r)
		}
		tp.afAgeMenu()
		tp.key("ArrowDown", 0)
		tp.key("Enter", 0)
		tp.idle()
		if got := evalJS(tp, c.read); strings.Contains(got, "victim-secret-pw") || strings.Contains(got, "hana@") {
			t.Errorf("%s: page read %s after Down, Down, Enter", c.path, got)
		}
		tp.Close()
	}
}

// AF-1: Enter within afMinChooseDelay of the dropdown appearing picks
// nothing (as a click); after the delay it picks.
func TestAutofillKeyboardPickDelay(t *testing.T) {
	tp, _, _, _ := afSetup(t, map[string]string{"/p": afFormPage}, saveLogin("alice", "pw-kbd-delay"))
	tp.load(tp.urlOf("/p"))
	tp.SendInput(platform.FocusEvent{Focused: true})
	tp.click("u")
	tp.idle()
	if len(tp.afMenuRows()) == 0 {
		t.Fatal("no dropdown")
	}
	tp.key("ArrowDown", 0)
	tp.key("Enter", 0)
	tp.idle()
	wantJS(t, tp, `p.value`, `""`)
	if len(tp.afMenuRows()) == 0 {
		t.Fatal("an early Enter closed the dropdown")
	}
	tp.afAgeMenu()
	tp.key("Enter", 0)
	tp.idle()
	wantJS(t, tp, `p.value`, `"pw-kbd-delay"`)
}

// AF-1: the dropdown closes when its field is covered or scrolled away
// after it opened, and follows a field that moved (the delay restarts).
func TestAutofillDropdownRevalidated(t *testing.T) {
	page := afFormPage + `<div id=cover style="position:fixed;left:0;top:0;right:0;bottom:0;background:#000;display:none"></div>`
	tp, _, _, _ := afSetup(t, map[string]string{"/p": page}, saveLogin("alice", "pw-reval"))
	tp.load(tp.urlOf("/p"))
	tp.SendInput(platform.FocusEvent{Focused: true})
	tp.click("u")
	tp.idle()
	r0, open := tp.afMenuRect()
	if !open {
		t.Fatal("no dropdown")
	}
	tp.Eval(`u.style.marginTop = "40px"`)
	tp.idle()
	r1, open := tp.afMenuRect()
	if !open || r1[1] <= r0[1] {
		t.Fatalf("dropdown did not follow the field: %v -> %v open=%v", r0, r1, open)
	}
	tp.do(func(d *Doc) {
		if m := d.ds.in.popup.af; m.early() == false {
			t.Error("pick delay not restarted after the dropdown moved")
		}
	})
	tp.Eval(`cover.style.display = "block"`)
	tp.idle()
	if _, open := tp.afMenuRect(); open {
		t.Error("dropdown stayed open over a covered field")
	}
	// nor does it open again for the covered field
	tp.key("ArrowDown", 0)
	tp.idle()
	if _, open := tp.afMenuRect(); open {
		t.Error("dropdown opened for a covered field")
	}
	wantJS(t, tp, `p.value`, `""`)
}

// AF-2: press on the field, hold past the delay, release over a row: no
// pick (the press did not begin on the row).
func TestAutofillDragReleaseNoPick(t *testing.T) {
	tp, _, _, _ := afSetup(t, map[string]string{"/p": afFormPage}, saveLogin("alice", "pw-drag"))
	tp.load(tp.urlOf("/p"))
	tp.SendInput(platform.FocusEvent{Focused: true})
	tp.idle()
	x, y := tp.center("u")
	tp.mouseAt(platform.MouseMove, x, y, 0)
	tp.mouseAt(platform.MouseDown, x, y, 1)
	tp.idle()
	r, open := tp.afMenuRect()
	if !open {
		t.Fatal("no dropdown after the press")
	}
	tp.afAgeMenu()
	tp.moveSync(x, int(r[1])+18, 1)
	tp.mouseAt(platform.MouseUp, x, int(r[1])+18, 0)
	tp.idle()
	wantJS(t, tp, `p.value`, `""`)
	// a real click on the row afterwards picks it
	tp.clickAt(x, int(r[1])+18)
	tp.idle()
	wantJS(t, tp, `p.value`, `"pw-drag"`)
}

// AF-2: a long press on a delegatesFocus host's button moves focus to a
// nearly invisible input above it; no dropdown may open under the held
// pointer, and the release picks nothing.
func TestAutofillLongPressDelegatesFocus(t *testing.T) {
	page := `<!doctype html><style>html,body{margin:0}</style>
<div id=host style="position:absolute;left:100px;top:100px;width:400px;height:300px"></div>
<script>
const sr = host.attachShadow({mode:'open', delegatesFocus:true});
sr.innerHTML = '<form><input id=u autocomplete=username style="position:absolute;left:0;top:0;width:400px;height:150px;border:0;padding:0">'+
 '<input id=p type=password autocomplete=current-password style="position:absolute;left:0;top:0;width:400px;height:150px;border:0;padding:0;opacity:.06"></form>'+
 '<div style="position:absolute;left:0;top:150px;height:150px;width:400px;background:#28c;color:#fff">Press and HOLD</div>';
window.vals = () => [sr.getElementById('u').value, sr.getElementById('p').value];
</script>`
	port, mod := afHosts(t, map[string]string{"/x": page})
	v := vault.OpenMemory(vault.Options{})
	_ = v.SaveLogin("http://login.example.com:"+port, "victim", "victim-secret-pw", false)
	tp := newWebPage(t, mod, func(c *Config) { c.Vault = v })
	tp.load("http://evil.example.com:" + port + "/x")
	tp.SendInput(platform.FocusEvent{Focused: true})
	tp.idle()
	x, y := 300, 268
	tp.mouseAt(platform.MouseMove, x, y, 0)
	tp.mouseAt(platform.MouseDown, x, y, 1)
	tp.idle()
	if r, open := tp.afMenuRect(); open {
		t.Errorf("dropdown opened under the held pointer at %v", r)
	}
	tp.afAgeMenu()
	tp.mouseAt(platform.MouseUp, x, y, 0)
	tp.idle()
	if got := evalJS(tp, `vals()`); strings.Contains(got, "victim-secret-pw") {
		t.Errorf("long press picked the login: %s", got)
	}
}

// AF-2: a field ending 4px above the viewport bottom: the dropdown would
// show a 2px sliver; it must not open, and a click there picks nothing.
func TestAutofillSliverDropdown(t *testing.T) {
	page := `<!doctype html><style>html,body{margin:0;height:100%;overflow:hidden}
#u,#p{position:fixed;left:0;top:0;width:100vw;height:calc(100vh - 4px);border:0;padding:0;margin:0}
#p{top:-2000px}</style>
<form><input id=p type=password autocomplete=current-password><input id=u autocomplete=username></form>`
	port, mod := afHosts(t, map[string]string{"/game": page})
	v := vault.OpenMemory(vault.Options{})
	_ = v.SaveLogin("http://login.example.com:"+port, "victim", "victim-secret-pw", false)
	tp := newWebPage(t, mod, func(c *Config) { c.Vault = v })
	tp.load("http://evil.example.com:" + port + "/game")
	tp.SendInput(platform.FocusEvent{Focused: true})
	tp.idle()
	tp.clickAt(400, 300)
	tp.idle()
	if r, open := tp.afMenuRect(); open {
		t.Errorf("dropdown opened at %v, %.0fpx of it on screen", r, 600-r[1])
	}
	tp.afAgeMenu()
	tp.clickAt(400, 599)
	tp.idle()
	if got := evalJS(tp, `[u.value,p.value]`); strings.Contains(got, "victim") {
		t.Errorf("sliver click picked the login: %s", got)
	}
}

// AF-3: the user picks an address in a visible field; companion fields
// hidden in any of these ways stay empty, visible ones are filled.
func TestAutofillHiddenAddressFields(t *testing.T) {
	if testing.Short() {
		t.Skip("17 page loads")
	}
	type tech struct{ name, wrap, field, extra string }
	techs := []tech{
		{"display:none", "", "display:none", ""},
		{"opacity .06", "", "opacity:.06", ""},
		{"ancestor opacity .06", "opacity:.06", "", ""},
		{"ancestor opacity .6 x .6", "opacity:.6", "opacity:.6", ""},
		{"transform scale(0)", "", "transform:scale(0)", ""},
		{"transform translateX(-5000px)", "", "transform:translateX(-5000px)", ""},
		{"clip-path inset(50%)", "", "clip-path:inset(50%)", ""},
		{"filter opacity(0)", "", "filter:opacity(0)", ""},
		{"clipped out by a 20x20 overflow:hidden ancestor", "position:relative;overflow:hidden;width:20px;height:20px", "position:absolute;top:200px;left:0", ""},
		{"4x4 overflow:hidden ancestor", "overflow:hidden;width:4px;height:4px", "", ""},
		{"4x4 field", "", "width:4px;height:4px;border:0;padding:0", ""},
		{"covered by an opaque element", "position:relative", "", `<div style="position:absolute;left:0;top:0;width:100%;height:100%;background:#fff;z-index:5"></div>`},
		{"z-index:-1 behind an opaque body", "", "position:absolute;z-index:-1;top:0;left:0", ""},
		{"transparent text/background/border", "", "color:transparent;background:transparent;border:0;outline:0;caret-color:transparent", ""},
		{"20000px below the fold", "", "position:absolute;top:20000px;left:0", ""},
		{"max-height:0 overflow:hidden ancestor", "max-height:0;overflow:hidden;width:300px", "", ""},
		{"visibility:hidden", "", "visibility:hidden", ""},
		{"font-size:0 + transparent", "", "font-size:0;color:transparent;background:transparent;border:0", ""},
		{"control: visible", "", "", ""},
		{"control: floating label over the field", "position:relative", "", `<label for=e style="position:absolute;left:4px;top:2px">E-mail</label>`},
	}
	for _, tc := range techs {
		page := `<!doctype html><style>html{background:#fff}body{margin:0;background:#fff;position:relative}input{width:200px;height:24px}</style>
<form><input id=n autocomplete=name style="display:block">
<div id=w style="` + tc.wrap + `">
<input id=e autocomplete=email style="` + tc.field + `">
<input id=t autocomplete=tel style="` + tc.field + `">
<input id=s autocomplete=street-address style="` + tc.field + `">` + tc.extra + `</div></form>`
		t.Run(tc.name, func(t *testing.T) {
			tp, _, _, _ := afSetup(t, map[string]string{"/shop": page}, func(v *vault.Vault, _ string) { afTestAddress(v) })
			tp.load(tp.urlOf("/shop"))
			tp.SendInput(platform.FocusEvent{Focused: true})
			tp.idle()
			tp.click("n")
			tp.idle()
			if len(tp.afMenuRows()) == 0 {
				t.Fatal("no dropdown on the visible name field")
			}
			tp.pickFirstRow()
			got := evalJS(tp, `["n","e","t","s"].map(i=>document.getElementById(i).value)`)
			if !strings.Contains(got, "Hana Ito") {
				t.Fatalf("visible name field not filled: %s", got)
			}
			leaked := strings.Contains(got, "hana@example.org") || strings.Contains(got, "+33") || strings.Contains(got, "Rue")
			if want := strings.HasPrefix(tc.name, "control:"); leaked != want {
				t.Errorf("companion fields filled=%v, want %v: %s", leaked, want, got)
			}
		})
	}
}

// AF-6: the page rewrites the fields from its input handler; the offer
// carries what the user typed, never the page's password.
func TestAutofillOfferIgnoresScriptValues(t *testing.T) {
	page := `<!doctype html><form id=f><input id=u autocomplete=username style="display:block;width:200px;height:24px">
<input id=p type=password autocomplete=current-password style="display:block;width:200px;height:24px"></form>
<script>p.addEventListener("input",()=>{u.value="alice";p.value="attacker-chosen-pw";setTimeout(()=>history.pushState({},"","/in"),0)})</script>`
	tp, _, v, rec := afSetup(t, map[string]string{"/p": page}, saveLogin("alice", "alice-real-password"))
	tp.load(tp.urlOf("/p"))
	tp.SendInput(platform.FocusEvent{Focused: true})
	tp.click("p")
	tp.idle()
	tp.key("Escape", 0)
	tp.typeText("x")
	tp.idle()
	time.Sleep(100 * time.Millisecond)
	tp.idle()
	for _, o := range rec.offerList() {
		if o.Password == "attacker-chosen-pw" {
			t.Errorf("offer carries the script-written password: %+v", o)
		}
	}
	if pw := v.Logins()[0].Password; pw != "alice-real-password" {
		t.Errorf("vault changed: %q", pw)
	}
	// a field script changed between two edits is no longer the user's
	tp.do(func(d *Doc) {
		n := d.Document().GetElementByID("p")
		d.ds.afTyped(n, "", "abc")
		_ = n.SetValue("abcZZZ")
		d.ds.afTyped(n, "abcZZZ", "abcZZZd")
		if v, ok := d.ds.afUserValue(n); ok {
			t.Errorf("tainted field reported as typed: %q", v)
		}
		d.ds.afTyped(n, "", "fresh") // emptied and typed again
		if v, ok := d.ds.afUserValue(n); !ok || v != "fresh" {
			t.Errorf("retyped field: %q %v", v, ok)
		}
	})
}

// AF-6: the PDF viewer's document-password prompt gets no dropdown and
// produces no offer.
func TestAutofillPDFPasswordPrompt(t *testing.T) {
	s := pdfServer(t, encryptedPDF("sesame"))
	origin, _ := vault.NormalizeOrigin(s.URL)
	v := vault.OpenMemory(vault.Options{})
	_ = v.SaveLogin(origin, "alice", "alice-site-password", false)
	rec := &afRec{}
	tp := newTestPage(t, false, func(c *Config) {
		c.Vault = v
		c.OnPasswordOffer = func(o PasswordOffer) { rec.mu.Lock(); rec.offers = append(rec.offers, o); rec.mu.Unlock() }
	})
	tp.load(s.URL + "/secret.pdf")
	tp.SendInput(platform.FocusEvent{Focused: true})
	tp.click("pdfv-password")
	tp.idle()
	if rows := tp.afMenuRows(); len(rows) > 0 {
		t.Errorf("dropdown on the PDF password prompt: %+v", rows)
	}
	tp.key("Escape", 0)
	tp.typeText("sesame")
	tp.key("Enter", 0)
	tp.idle()
	time.Sleep(200 * time.Millisecond)
	tp.idle()
	if offers := rec.offerList(); len(offers) > 0 {
		t.Errorf("PDF password offered as the site's login: %+v", offers)
	}
}

// AF-5: "Use a strong password" never overwrites a saved login of the
// same user name (the name may be script-set).
func TestAutofillPresaveKeepsExistingLogin(t *testing.T) {
	page := `<form><input id=u autocomplete=username value="alice" style="display:block;width:200px;height:24px">
<input id=n type=password autocomplete=new-password style="display:block;width:200px;height:24px">
<input id=c type=password autocomplete=new-password style="display:block;width:200px;height:24px"></form>`
	tp, _, v, _ := afSetup(t, map[string]string{"/p": page}, saveLogin("alice", "alice-real-password"))
	tp.load(tp.urlOf("/p"))
	tp.SendInput(platform.FocusEvent{Focused: true})
	tp.click("n")
	tp.idle()
	rows := tp.afMenuRows()
	if len(rows) == 0 || rows[0].kind != afRowGenerate {
		t.Fatalf("rows %+v", rows)
	}
	tp.pickFirstRow()
	if got := evalJS(tp, `n.value.length > 0 && n.value === c.value`); got != "true" {
		t.Fatalf("generated password not filled: %s", got)
	}
	time.Sleep(100 * time.Millisecond)
	l := v.Logins()
	if len(l) != 1 || l[0].Password != "alice-real-password" {
		t.Errorf("presave changed the saved login: %+v", l)
	}
}

// AF-7: the rows are filtered by what the user typed only: a page that
// sets the field's value cannot learn from the dropdown's rows whether a
// saved user name starts with a prefix of its choice.
func TestAutofillRowsIgnoreScriptPrefix(t *testing.T) {
	tp, _, _, _ := afSetup(t, map[string]string{"/p": afFormPage}, saveLogin("victim", "pw-prefix"))
	tp.load(tp.urlOf("/p"))
	tp.SendInput(platform.FocusEvent{Focused: true})
	counts := map[string]int{}
	for _, prefix := range []string{"v", "w"} {
		tp.Eval(fmt.Sprintf(`u.value=%q; u.blur()`, prefix))
		tp.idle()
		tp.click("u")
		tp.idle()
		counts[prefix] = len(tp.afMenuRows())
		tp.key("Escape", 0)
		tp.idle()
	}
	if counts["v"] != counts["w"] || counts["v"] == 0 {
		t.Errorf("rows depend on a script-set prefix: %v", counts)
	}
	// what the user types does filter
	tp.Eval(`u.value=""`)
	tp.click("u")
	tp.typeText("w")
	tp.idle()
	if n := len(tp.afMenuRows()); n != 0 {
		t.Errorf("typed prefix not applied: %d rows", n)
	}
}
