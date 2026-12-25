package engine

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/a11y"
	"browser/dom"
	"browser/gfx"
	"browser/html"
	"browser/platform"
	"browser/profile"
	"browser/profile/vault"
)

// Threat-model tests of the password manager and form autofill
// (autofill.go, internalpages_passwords.go): a page cannot read saved
// credentials before the user picks them, nothing is filled into hidden
// fields, frames, opaque origins or http pages from https logins,
// secrets do not reach the accessibility tree, and the about:passwords
// page needs reauthentication and keeps no secrets in history.

type afRec struct {
	mu     sync.Mutex
	offers []PasswordOffer
	states []PasswordState
	opened []string
}

func (r *afRec) offerList() []PasswordOffer {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]PasswordOffer(nil), r.offers...)
}

func (r *afRec) lastState() PasswordState {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.states) == 0 {
		return PasswordState{}
	}
	return r.states[len(r.states)-1]
}

const afFormPage = `<form id=f action="/next" method=post>
<input id=u name=u autocomplete=username style="display:block;width:200px;height:24px">
<input id=p name=p type=password autocomplete=current-password style="display:block;width:200px;height:24px">
<button id=go>Sign in</button></form>
<script>window.L=[];function log(s){L.push(String(s))}
for (const id of ["u","p"]) { const e=document.getElementById(id);
  e.addEventListener("input", ()=>log("input:"+id+"="+e.value));
  e.addEventListener("change", ()=>log("change:"+id)); }
window.seen=[]; setInterval(()=>{ const v=document.getElementById("u").value+"|"+document.getElementById("p").value; if (v!=="|" && seen.indexOf(v)<0) seen.push(v) }, 5);
</script>`

// afSetup serves pages, makes a vault (logins added by add, which gets
// the server origin) and a scripted page using it.
func afSetup(t *testing.T, pages map[string]string, add func(v *vault.Vault, origin string), mods ...func(*Config)) (*testPage, *server, *vault.Vault, *afRec) {
	t.Helper()
	s := newServer(t, pages)
	origin, _ := vault.NormalizeOrigin(s.URL)
	v := vault.OpenMemory(vault.Options{})
	if add != nil {
		add(v, origin)
	}
	rec := &afRec{}
	mods = append([]func(*Config){func(c *Config) {
		c.Vault = v
		c.OnPasswordOffer = func(o PasswordOffer) { rec.mu.Lock(); rec.offers = append(rec.offers, o); rec.mu.Unlock() }
		c.OnPasswordState = func(st PasswordState) { rec.mu.Lock(); rec.states = append(rec.states, st); rec.mu.Unlock() }
		c.OnOpenInternal = func(u string) { rec.mu.Lock(); rec.opened = append(rec.opened, u); rec.mu.Unlock() }
	}}, mods...)
	tp := newWebPage(t, mods...)
	afServers.Store(tp, s.URL)
	t.Cleanup(func() { afServers.Delete(tp) })
	return tp, s, v, rec
}

func (tp *testPage) afMenuRows() []afRow {
	var rows []afRow
	tp.do(func(d *Doc) {
		if pp := d.ds.in.popup; pp != nil && pp.af != nil {
			rows = append(rows, pp.af.rows...)
		}
	})
	return rows
}

func (tp *testPage) pickFirstRow() {
	tp.key("ArrowDown", 0)
	tp.idle()
	tp.afAgeMenu()
	tp.key("Enter", 0)
	tp.idle()
}

// afAgeMenu makes the open dropdown pickable at once, as if it had been
// on screen for afMinChooseDelay (picks are refused before that).
func (tp *testPage) afAgeMenu() {
	tp.do(func(d *Doc) {
		if pp := d.ds.in.popup; pp != nil && pp.af != nil && !pp.af.shown.IsZero() {
			pp.af.shown = pp.af.shown.Add(-afMinChooseDelay)
		}
	})
}

func saveLogin(user, pw string) func(v *vault.Vault, origin string) {
	return func(v *vault.Vault, origin string) {
		if err := v.SaveLogin(origin, user, pw, false); err != nil {
			panic(err)
		}
	}
}

func TestAutofillNeedsUserGesture(t *testing.T) {
	tp, _, v, rec := afSetup(t, map[string]string{"/p": afFormPage}, saveLogin("alice", "s3cret-pw!"))
	tp.load(tp.urlOf("/p"))
	tp.SendInput(platform.FocusEvent{Focused: true})
	wantJS(t, tp, `[u.value,p.value]`, `["",""]`)
	if st := rec.lastState(); !st.Form || st.Saved != 1 || st.Filled {
		t.Errorf("state after load: %+v", st)
	}
	// script focus, clicks and synthetic events open nothing
	tp.Eval(`u.focus(); u.click(); p.focus(); p.click();
u.dispatchEvent(new MouseEvent("mousedown",{bubbles:true})); u.dispatchEvent(new KeyboardEvent("keydown",{key:"ArrowDown",bubbles:true}))`)
	tp.idle()
	if rows := tp.afMenuRows(); rows != nil {
		t.Fatalf("script opened the dropdown: %+v", rows)
	}
	// a real click shows the logins but fills nothing yet
	tp.click("u")
	tp.idle()
	rows := tp.afMenuRows()
	if len(rows) != 2 || rows[0].label != "alice" || rows[0].sub == "s3cret-pw!" || rows[1].kind != afRowManage {
		t.Fatalf("rows %+v", rows)
	}
	wantJS(t, tp, `[u.value,p.value,seen]`, `["","",[]]`)
	// typing filters; Enter without a highlighted row does not fill
	tp.typeText("b")
	tp.idle()
	if rows := tp.afMenuRows(); rows != nil {
		t.Errorf("filter kept rows: %+v", rows)
	}
	tp.key("Backspace", 0)
	tp.key("ArrowDown", 0) // reopens
	tp.idle()
	if rows := tp.afMenuRows(); len(rows) != 2 {
		t.Fatalf("ArrowDown rows %+v", rows)
	}
	tp.pickFirstRow()
	wantJS(t, tp, `[u.value,p.value]`, `["alice","s3cret-pw!"]`)
	wantJS(t, tp, `L.filter(s=>s.startsWith("input:")||s.startsWith("change:")).length>=4`, `true`)
	if st := rec.lastState(); !st.Filled {
		t.Errorf("state not filled: %+v", st)
	}
	if l := v.Logins(); len(l) != 1 || l[0].TimesUsed != 1 {
		t.Errorf("use not counted: %+v", l)
	}
	if len(rec.offerList()) != 0 {
		t.Errorf("fill made an offer: %+v", rec.offerList())
	}
}

// afServers maps a test page to its afSetup server.
var afServers sync.Map

// urlOf returns the URL of path on tp's afSetup server.
func (tp *testPage) urlOf(path string) string {
	s, _ := afServers.Load(tp)
	return s.(string) + path
}

func TestAutofillNoEarlyClick(t *testing.T) {
	tp, _, _, _ := afSetup(t, map[string]string{"/p": afFormPage}, saveLogin("alice", "pw-123456"))
	tp.load(tp.urlOf("/p"))
	tp.SendInput(platform.FocusEvent{Focused: true})
	tp.click("u")
	tp.idle()
	var x, y int
	tp.do(func(d *Doc) {
		pp := d.ds.in.popup
		if pp == nil || pp.af == nil {
			t.Fatal("no dropdown")
		}
		x, y = int(pp.rect.Min.X+20), int(pp.rect.Min.Y+afRowH/2)
	})
	tp.clickAt(x, y) // immediately: ignored
	tp.idle()
	wantJS(t, tp, `p.value`, `""`)
	time.Sleep(afMinChooseDelay + 50*time.Millisecond)
	tp.clickAt(x, y)
	tp.idle()
	wantJS(t, tp, `p.value`, `"pw-123456"`)
}

func TestAutofillHiddenFields(t *testing.T) {
	for name, style := range map[string]string{
		"display":    "display:none",
		"visibility": "visibility:hidden",
		"opacity":    "opacity:0",
		"tiny":       "width:1px;height:1px;padding:0;border:0",
		"offscreen":  "position:absolute;left:-5000px",
		"clipped":    "position:absolute;clip:rect(0 0 0 0);width:1px;height:1px;overflow:hidden",
	} {
		t.Run(name, func(t *testing.T) {
			page := `<form action="/next" method=post>
<input id=u name=u autocomplete=username style="display:block;width:200px;height:24px">
<div style="` + style + `"><input id=p name=p type=password autocomplete=current-password style="` + style + `"></div>
</form>`
			tp, _, _, _ := afSetup(t, map[string]string{"/p": page}, saveLogin("alice", "hidden-pw-1"))
			tp.load(tp.urlOf("/p"))
			tp.SendInput(platform.FocusEvent{Focused: true})
			// the hidden field never gets a dropdown
			tp.do(func(d *Doc) {
				if d.ds.afOpenMenu(d.Document().GetElementByID("p")) {
					t.Error("dropdown on a hidden field")
				}
				d.ds.in.popup = nil
			})
			// picking the login for the visible username leaves it empty
			tp.click("u")
			tp.idle()
			if len(tp.afMenuRows()) == 0 {
				t.Fatal("no dropdown on the visible field")
			}
			tp.pickFirstRow()
			wantJS(t, tp, `[u.value,p.value]`, `["alice",""]`)
		})
	}
}

func TestAutofillPositionedFieldsFill(t *testing.T) {
	page := `<div style="position:relative;overflow:hidden;width:300px;height:200px">
<input id=u autocomplete=username style="position:absolute;left:10px;top:10px;width:200px;height:24px">
<input id=p type=password style="position:fixed;left:10px;top:60px;width:200px;height:24px"></div>`
	tp, _, _, _ := afSetup(t, map[string]string{"/p": page}, saveLogin("alice", "pos-pw-123"))
	tp.load(tp.urlOf("/p"))
	tp.SendInput(platform.FocusEvent{Focused: true})
	tp.click("u")
	tp.idle()
	tp.pickFirstRow()
	wantJS(t, tp, `[u.value,p.value]`, `["alice","pos-pw-123"]`)
}

func TestAutofillFieldHiddenAfterOpen(t *testing.T) {
	tp, _, _, _ := afSetup(t, map[string]string{"/p": afFormPage}, saveLogin("alice", "pw-abcdef"))
	tp.load(tp.urlOf("/p"))
	tp.SendInput(platform.FocusEvent{Focused: true})
	tp.click("u")
	tp.idle()
	if len(tp.afMenuRows()) == 0 {
		t.Fatal("no dropdown")
	}
	// the page hides the password field while the dropdown is open
	tp.Eval(`p.style.opacity = "0"`)
	tp.idle()
	tp.pickFirstRow()
	wantJS(t, tp, `[u.value,p.value]`, `["alice",""]`)
	// or replaces the document entirely: nothing is filled
	tp.load(tp.urlOf("/p"))
	tp.click("u")
	tp.idle()
	tp.Eval(`document.body.innerHTML = '<input id=u><input id=p type=password>'`)
	tp.idle()
	tp.pickFirstRow()
	wantJS(t, tp, `[document.getElementById("u").value,document.getElementById("p").value]`, `["",""]`)
}

func TestAutofillNotInFrames(t *testing.T) {
	inner := newServer(t, map[string]string{"/login": `<!doctype html><style>body{margin:0}input{display:block;width:300px;height:40px}</style>
<input id=u autocomplete=username><input id=p type=password autocomplete=current-password>`})
	innerOrigin, _ := vault.NormalizeOrigin(inner.URL)
	page := `<!doctype html><style>body{margin:0}iframe{border:0;width:320px;height:100px;display:block}</style>
<iframe id=x src="` + inner.URL + `/login"></iframe><iframe id=y src="/login"></iframe>`
	tp, _, _, _ := afSetup(t, map[string]string{"/p": page, "/login": `<!doctype html><input id=u autocomplete=username><input id=p type=password>`},
		func(v *vault.Vault, origin string) {
			_ = v.SaveLogin(origin, "top", "top-pw-123", false)
			_ = v.SaveLogin(innerOrigin, "framed", "framed-pw-1", false)
		})
	tp.load(tp.urlOf("/p"))
	tp.SendInput(platform.FocusEvent{Focused: true})
	tp.waitFor("frames", func(d *Doc) bool { return len(d.ds.p.allDocs()) == 3 })
	tp.idle()
	// a real click into the cross-origin frame's fields
	for _, y := range []int{20, 60} {
		tp.clickAt(40, y)
		tp.idle()
		if rows := tp.afMenuRows(); rows != nil {
			t.Errorf("dropdown in a cross-origin frame: %+v", rows)
		}
	}
	tp.do(func(d *Doc) {
		for _, x := range d.ds.p.allDocs() {
			if x.parent == nil {
				continue
			}
			if o := x.afOrigin(); o != "" {
				t.Errorf("frame %s may use passwords (%s)", x.url, o)
			}
			for _, id := range []string{"u", "p"} {
				if n := x.doc.GetElementByID(id); n != nil && x.afOpenMenu(n) {
					t.Errorf("dropdown in frame %s", x.url)
				}
			}
		}
	})
}

func TestAutofillOriginRules(t *testing.T) {
	// a login saved for https is never offered on the http page of the
	// same host
	s := newServer(t, map[string]string{"/p": afFormPage})
	httpsOrigin := "https://" + strings.TrimPrefix(s.URL, "http://")
	v := vault.OpenMemory(vault.Options{})
	if err := v.SaveLogin(httpsOrigin, "alice", "tls-only-pw", false); err != nil {
		t.Fatal(err)
	}
	tp := newWebPage(t, func(c *Config) { c.Vault = v })
	tp.load(s.URL + "/p")
	tp.SendInput(platform.FocusEvent{Focused: true})
	tp.click("u")
	tp.idle()
	if rows := tp.afMenuRows(); rows != nil {
		t.Fatalf("https login offered on http: %+v", rows)
	}
	// opaque origins: data: documents
	tp.load("data:text/html," + strings.ReplaceAll(`<input id=u autocomplete=username style="width:200px;height:24px"><input id=p type=password>`, " ", "%20"))
	tp.do(func(d *Doc) {
		if o := d.ds.afOrigin(); o != "" {
			t.Errorf("data: origin %q", o)
		}
	})
}

func TestAutofillPrivateAndDisabled(t *testing.T) {
	// a private (NoSave) vault: no dropdown, no offers
	s := newServer(t, map[string]string{"/p": afFormPage, "/next": `<p>welcome</p>`})
	rec := &afRec{}
	v := vault.OpenMemory(vault.Options{NoSave: true})
	tp := newWebPage(t, func(c *Config) {
		c.Vault = v
		c.OnPasswordOffer = func(o PasswordOffer) { rec.mu.Lock(); rec.offers = append(rec.offers, o); rec.mu.Unlock() }
	})
	tp.load(s.URL + "/p")
	tp.SendInput(platform.FocusEvent{Focused: true})
	tp.click("u")
	tp.typeText("bob")
	tp.click("p")
	tp.typeText("private-pw")
	tp.key("Enter", 0)
	tp.waitFor("next", func(d *Doc) bool { return strings.HasSuffix(d.URL(), "/next") && d.Loaded() })
	tp.idle()
	if o := rec.offerList(); len(o) != 0 {
		t.Errorf("private vault offered %+v", o)
	}
	if v.Count() != 0 {
		t.Error("private vault saved")
	}
	// saving disabled in settings
	prof := profile.OpenInMemory()
	if err := prof.Prefs().Update(func(p *profile.Prefs) { p.OfferSavePasswords = false }); err != nil {
		t.Fatal(err)
	}
	tp2, _, _, rec2 := afSetup(t, map[string]string{"/p": afFormPage, "/next": `<p>welcome</p>`}, nil, withProfile(prof))
	tp2.load(tp2.urlOf("/p"))
	tp2.SendInput(platform.FocusEvent{Focused: true})
	tp2.click("u")
	tp2.typeText("bob")
	tp2.click("p")
	tp2.typeText("pw-1234567")
	tp2.key("Enter", 0)
	tp2.waitFor("next", func(d *Doc) bool { return strings.HasSuffix(d.URL(), "/next") && d.Loaded() })
	tp2.idle()
	if o := rec2.offerList(); len(o) != 0 {
		t.Errorf("disabled saving offered %+v", o)
	}
}

func (r *afRec) waitOffer(t *testing.T) PasswordOffer {
	t.Helper()
	deadline := time.Now().Add(testTimeout)
	for time.Now().Before(deadline) {
		if o := r.offerList(); len(o) > 0 {
			return o[len(o)-1]
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("no password offer")
	return PasswordOffer{}
}

func TestAutofillSaveOnSubmit(t *testing.T) {
	pages := map[string]string{"/p": afFormPage, "/next": `<p>welcome</p>`,
		"/fail": `<form><input id=u autocomplete=username><input id=p type=password></form>`}
	tp, _, v, rec := afSetup(t, pages, nil)
	tp.load(tp.urlOf("/p"))
	tp.SendInput(platform.FocusEvent{Focused: true})
	tp.click("u")
	tp.typeText("carol")
	tp.key("Escape", 0) // the dropdown under the field covers the next one
	tp.click("p")
	tp.typeText("first-pw-1")
	tp.click("go")
	o := rec.waitOffer(t)
	origin, _ := vault.NormalizeOrigin(tp.urlOf(""))
	if o.Origin != origin || o.Username != "carol" || o.Password != "first-pw-1" || o.Update {
		t.Fatalf("offer %+v", o)
	}
	if err := v.SaveLogin(o.Origin, o.Username, o.Password, false); err != nil {
		t.Fatal(err)
	}
	// same login again: nothing to offer
	rec.mu.Lock()
	rec.offers = nil
	rec.mu.Unlock()
	tp.load(tp.urlOf("/p"))
	tp.click("u")
	tp.typeText("carol")
	tp.key("Escape", 0) // the dropdown under the field covers the next one
	tp.click("p")
	tp.typeText("first-pw-1")
	tp.key("Escape", 0)
	tp.click("go")
	tp.waitFor("next", func(d *Doc) bool { return strings.HasSuffix(d.URL(), "/next") && d.Loaded() })
	tp.idle()
	if o := rec.offerList(); len(o) != 0 {
		t.Errorf("unchanged login offered %+v", o)
	}
	// a new password for the saved user: update offer
	tp.load(tp.urlOf("/p"))
	tp.click("u")
	tp.typeText("carol")
	tp.key("Escape", 0) // the dropdown under the field covers the next one
	tp.click("p")
	tp.typeText("second-pw-2")
	tp.key("Escape", 0) // the dropdown under the field covers the button
	tp.click("go")
	o = rec.waitOffer(t)
	if !o.Update || o.OldUsername != "carol" || o.Password != "second-pw-2" {
		t.Errorf("update offer %+v", o)
	}
	// values a script wrote are not offered
	rec.mu.Lock()
	rec.offers = nil
	rec.mu.Unlock()
	tp.load(tp.urlOf("/p"))
	tp.Eval(`u.value="mallory"; p.value="script-pw"; f.submit()`)
	tp.waitFor("next", func(d *Doc) bool { return strings.HasSuffix(d.URL(), "/next") && d.Loaded() })
	tp.idle()
	if o := rec.offerList(); len(o) != 0 {
		t.Errorf("script-set login offered %+v", o)
	}
}

func TestAutofillFailedSignInNotOffered(t *testing.T) {
	page := strings.Replace(afFormPage, `action="/next"`, `action="/fail"`, 1)
	pages := map[string]string{"/p": page, "/fail": `<p>Wrong password</p><form><input id=u autocomplete=username><input id=p type=password></form>`}
	tp, _, _, rec := afSetup(t, pages, nil)
	tp.load(tp.urlOf("/p"))
	tp.SendInput(platform.FocusEvent{Focused: true})
	tp.click("u")
	tp.typeText("dave")
	tp.click("p")
	tp.typeText("wrong-pw-1")
	tp.click("go")
	tp.waitFor("fail", func(d *Doc) bool { return strings.HasSuffix(d.URL(), "/fail") && d.Loaded() })
	tp.idle()
	time.Sleep(100 * time.Millisecond)
	if o := rec.offerList(); len(o) != 0 {
		t.Errorf("failed sign-in offered %+v", o)
	}
}

func TestAutofillSPASave(t *testing.T) {
	spa := `<div id=app><input id=u autocomplete=username style="display:block;width:200px;height:24px">
<input id=p type=password autocomplete=current-password style="display:block;width:200px;height:24px">
<button id=go onclick="setTimeout(()=>{document.getElementById('app').innerHTML='<p>Hello</p>'}, 10)">Sign in</button></div>`
	tp, _, _, rec := afSetup(t, map[string]string{"/p": spa}, nil)
	tp.load(tp.urlOf("/p"))
	tp.SendInput(platform.FocusEvent{Focused: true})
	tp.click("u")
	tp.typeText("erin")
	tp.click("p")
	tp.typeText("spa-pw-123")
	tp.click("go")
	o := rec.waitOffer(t)
	if o.Username != "erin" || o.Password != "spa-pw-123" {
		t.Errorf("offer %+v", o)
	}
	// pushState after typing counts too
	spa2 := `<input id=u autocomplete=username style="display:block;width:200px;height:24px">
<input id=p type=password autocomplete=current-password style="display:block;width:200px;height:24px">
<button id=go onclick="history.pushState(null,'','/home')">Sign in</button>`
	tp2, _, _, rec2 := afSetup(t, map[string]string{"/p": spa2}, nil)
	tp2.load(tp2.urlOf("/p"))
	tp2.SendInput(platform.FocusEvent{Focused: true})
	tp2.click("u")
	tp2.typeText("frank")
	tp2.click("p")
	tp2.typeText("push-pw-12")
	tp2.click("go")
	if o := rec2.waitOffer(t); o.Username != "frank" || o.Password != "push-pw-12" {
		t.Errorf("pushState offer %+v", o)
	}
	// a re-render that puts the same field back is not a submission
	spa3 := `<div id=app><input id=p type=password autocomplete=current-password style="display:block;width:200px;height:24px"></div>
<script>p.addEventListener("input", ()=>{ const v=p.value; const app=document.getElementById("app"); app.innerHTML='<input id=p type=password style="display:block;width:200px;height:24px">'; app.firstChild.value=v; })</script>`
	tp3, _, _, rec3 := afSetup(t, map[string]string{"/p": spa3}, nil)
	tp3.load(tp3.urlOf("/p"))
	tp3.SendInput(platform.FocusEvent{Focused: true})
	tp3.click("p")
	tp3.typeText("x")
	tp3.idle()
	time.Sleep(50 * time.Millisecond)
	if o := rec3.offerList(); len(o) != 0 {
		t.Errorf("re-render offered %+v", o)
	}
}

func TestAutofillGeneratePassword(t *testing.T) {
	page := `<form id=f action="/next" method=post>
<input id=u name=u autocomplete=username value="gina" style="display:block;width:200px;height:24px">
<input id=n name=n type=password autocomplete=new-password passwordrules="minlength: 20; required: digit; allowed: lower;" style="display:block;width:200px;height:24px">
<input id=c name=c type=password autocomplete=new-password style="display:block;width:200px;height:24px">
</form>`
	tp, _, v, _ := afSetup(t, map[string]string{"/p": page, "/next": "<p>ok</p>"}, nil)
	tp.load(tp.urlOf("/p"))
	tp.SendInput(platform.FocusEvent{Focused: true})
	tp.click("n")
	tp.idle()
	rows := tp.afMenuRows()
	if len(rows) != 1 || rows[0].kind != afRowGenerate {
		t.Fatalf("rows %+v", rows)
	}
	pw := rows[0].pw
	if len(pw) < 20 || strings.Trim(pw, "abcdefghijklmnopqrstuvwxyz0123456789") != "" || !strings.ContainsAny(pw, "0123456789") {
		t.Fatalf("generated %q breaks the rules", pw)
	}
	tp.pickFirstRow()
	got := evalJS(tp, `[n.value===c.value, n.value.length]`)
	if !strings.HasPrefix(got, "[true,") {
		t.Errorf("fill %s", got)
	}
	// presaved, so an abandoned sign-up cannot lose it
	if l := v.Logins(); len(l) != 1 || l[0].Username != "gina" || !l[0].Generated {
		t.Errorf("presave %+v", l)
	}
}

func TestAutofillA11yHidesPasswords(t *testing.T) {
	tp, _, _, _ := afSetup(t, map[string]string{"/p": afFormPage}, saveLogin("alice", "a11y-secret-77"))
	tp.load(tp.urlOf("/p"))
	tp.SendInput(platform.FocusEvent{Focused: true})
	tp.click("u")
	tp.idle()
	tp.do(func(d *Doc) {
		// the open dropdown is painted, not part of the document
		d.BuildA11yTree().Walk(func(n *a11y.Node, _ *dom.Node, _ int) bool {
			if strings.Contains(n.Name+n.Value+n.Description, "alice") {
				t.Errorf("dropdown in the a11y tree: %+v", n)
			}
			return true
		})
	})
	tp.pickFirstRow()
	tp.do(func(d *Doc) {
		d.BuildA11yTree().Walk(func(n *a11y.Node, _ *dom.Node, _ int) bool {
			if strings.Contains(n.Name+n.Value+n.Description, "a11y-secret") {
				t.Errorf("password in the a11y tree: %+v", n)
			}
			return true
		})
	})
}

func TestAutofillAddress(t *testing.T) {
	page := `<form action="/next">
<input id=name autocomplete=name style="display:block;width:200px;height:24px">
<input id=email autocomplete=email style="display:block;width:200px;height:24px">
<input id=street autocomplete="shipping address-line1" style="display:block;width:200px;height:24px">
<input id=zip autocomplete=postal-code value="typed" style="display:block;width:200px;height:24px">
<select id=country autocomplete=country><option value="">-</option><option value="US">United States</option><option value="FR">France</option></select>
<input id=hidden autocomplete=tel style="display:none">
</form>`
	tp, _, _, _ := afSetup(t, map[string]string{"/p": page}, func(v *vault.Vault, _ string) {
		a := vault.Address{}
		a.Set("given-name", "Hana")
		a.Set("family-name", "Ito")
		a.Set("email", "hana@example.org")
		a.Set("street-address", "1 Rue X\nApt 2")
		a.Set("postal-code", "75001")
		a.Set("country", "FR")
		a.Set("tel", "+33 1 23 45 67 89")
		if _, err := v.SaveAddress(a); err != nil {
			panic(err)
		}
	})
	tp.load(tp.urlOf("/p"))
	tp.SendInput(platform.FocusEvent{Focused: true})
	wantJS(t, tp, `document.getElementById("email").value`, `""`)
	tp.click("name")
	tp.idle()
	rows := tp.afMenuRows()
	if len(rows) < 1 || rows[0].label != "Hana Ito" {
		t.Fatalf("rows %+v", rows)
	}
	tp.pickFirstRow()
	wantJS(t, tp, `["name","email","street","zip","country","hidden"].map(i=>document.getElementById(i).value)`,
		`["Hana Ito","hana@example.org","1 Rue X, Apt 2","typed","FR",""]`)
}

// --- about:passwords ------------------------------------------------------

// postFromPage submits form values as the current (internal) page would.
func postFromPage(tp *testPage, u string, vals map[string]string) {
	tp.t.Helper()
	q := make([]string, 0, len(vals))
	for k, v := range vals {
		q = append(q, k+"="+urlQueryEscape(v))
	}
	body := []byte(strings.Join(q, "&"))
	tp.do(func(d *Doc) {
		d.ds.shownAt = time.Now().Add(-time.Second)
		d.ds.notifyActivation()
		d.ds.navigate(navRequest{url: u, initiator: d.ds.url, source: d.ds, method: "POST", body: body,
			contentType: "application/x-www-form-urlencoded"})
	})
	tp.idle()
}

func urlQueryEscape(s string) string {
	r := strings.NewReplacer("%", "%25", "&", "%26", "=", "%3D", "+", "%2B", " ", "+", "/", "%2F", "\n", "%0A")
	return r.Replace(s)
}

func TestPasswordsPageReauthAndHistory(t *testing.T) {
	v := vault.OpenMemory(vault.Options{})
	_ = v.SaveLogin("https://example.com", "zoe", "page-secret-1", false)
	tp := newTestPage(t, false, func(c *Config) { c.Vault = v })
	tp.load("about:passwords")
	txt := docText(tp)
	if !strings.Contains(txt, "zoe") || strings.Contains(txt, "page-secret-1") {
		t.Fatalf("list: %q", txt)
	}
	page := func() string {
		var s string
		tp.do(func(d *Doc) { s = html.SerializeChildren(&d.Document().Node) })
		return s
	}
	if strings.Contains(page(), "page-secret-1") {
		t.Fatal("password in the page source before reveal")
	}
	// typed URL with a stale token, no confirmation, wrong token: refused
	tok := formToken(tp)
	postFromPage(tp, "about:passwords", map[string]string{"do": "reveal", "token": tok})
	if strings.Contains(page(), "page-secret-1") {
		t.Fatal("revealed without confirmation")
	}
	postFromPage(tp, "about:passwords", map[string]string{"do": "reveal", "confirm": "on", "token": strings.Repeat("1", 32)})
	if strings.Contains(page(), "page-secret-1") {
		t.Fatal("revealed with a wrong token")
	}
	tp.load("about:passwords?do=reveal&confirm=on&token=" + formToken(tp))
	if strings.Contains(page(), "page-secret-1") {
		t.Fatal("revealed by a GET")
	}
	// confirmed from the page with its token: shown
	postFromPage(tp, "about:passwords", map[string]string{"do": "reveal", "confirm": "on", "token": formToken(tp)})
	if !strings.Contains(page(), "page-secret-1") {
		t.Fatalf("not revealed: %q", docText(tp))
	}
	// the history entry keeps no body: reload shows the masked list
	tp.do(func(d *Doc) {
		p := d.ds.p
		for _, h := range p.hist {
			if h.method == "POST" || len(h.body) > 0 {
				t.Errorf("history entry keeps a POST body: %+v", h.url)
			}
		}
	})
	tp.Reload()
	tp.idle()
	if strings.Contains(page(), "page-secret-1") {
		t.Fatal("reload revealed again")
	}
}

func TestPasswordsPagePrimaryPassword(t *testing.T) {
	dir := t.TempDir()
	v := vault.Open(dir, vault.Options{Iterations: 100000}) // no keyring: needs setup
	pp := &vpAnswerer{}                                     // vaultprompt_test.go: the browser's prompt
	tp := newTestPage(t, false, func(c *Config) { c.Vault = v; c.OnPasskeyRequest = pp.hook })
	tp.load("about:passwords")
	if txt := docText(tp); !strings.Contains(txt, "primary password") {
		t.Fatalf("setup page: %q", txt)
	}
	postFromPage(tp, "about:passwords", map[string]string{"do": "setup-pp", "new": "correct horse", "new2": "correct horse", "token": formToken(tp)})
	if st, _ := v.State(); st != vault.StateOpen || !v.HasPrimaryPassword() {
		t.Fatalf("state %v: %q", st, docText(tp))
	}
	_ = v.SaveLogin("https://example.com", "yuri", "pp-secret-22", false)
	tp.load("about:passwords")
	// reveal needs the primary password, entered in the browser's prompt
	// (vaultprompt.go), not in the page
	pp.set("wrong")
	postFromPage(tp, "about:passwords", map[string]string{"do": "reveal", "confirm": "on", "pp": "correct horse", "token": formToken(tp)})
	tp.waitFor("cancelled reveal", func(d *Doc) bool { return strings.Contains(docText0(d), "Canceled") })
	if strings.Contains(docText(tp), "pp-secret-22") {
		t.Fatalf("revealed with a wrong primary password: %q", docText(tp))
	}
	pp.set("wrong", "correct horse")
	postFromPage(tp, "about:passwords", map[string]string{"do": "reveal", "confirm": "on", "token": formToken(tp)})
	var src string
	tp.waitFor("reveal", func(d *Doc) bool {
		src = html.SerializeChildren(&d.Document().Node)
		return strings.Contains(src, "pp-secret-22")
	})
	// lock, then unlock
	postFromPage(tp, "about:passwords", map[string]string{"do": "lock", "token": formToken(tp)})
	if st, _ := v.State(); st != vault.StateLocked {
		t.Fatalf("not locked: %v", st)
	}
	pp.set("correct horse")
	postFromPage(tp, "about:passwords", map[string]string{"do": "unlock", "token": formToken(tp)})
	tp.waitFor("unlocked", func(d *Doc) bool { return strings.Contains(docText0(d), "Saved passwords unlocked") })
	if st, _ := v.State(); st != vault.StateOpen {
		t.Fatalf("not unlocked: %v %q", st, docText(tp))
	}
	data, _ := os.ReadFile(filepath.Join(dir, vault.FileName))
	if strings.Contains(string(data), "pp-secret-22") || strings.Contains(string(data), "yuri") {
		t.Error("vault file holds plaintext")
	}
}

func TestPasswordsPageImportExport(t *testing.T) {
	dir := t.TempDir()
	in := filepath.Join(dir, "in.csv")
	if err := os.WriteFile(in, []byte("name,url,username,password,note\nex,https://example.com/login,ann,imp-pw-1,\nbad,javascript:alert(1),x,y,\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	v := vault.OpenMemory(vault.Options{})
	tp := newTestPage(t, false, func(c *Config) { c.Vault = v })
	tp.load("about:passwords")
	postFromPage(tp, "about:passwords", map[string]string{"do": "import", "path": in, "token": formToken(tp)})
	if l := v.Logins(); len(l) != 1 || l[0].Origin != "https://example.com" || l[0].Password != "imp-pw-1" {
		t.Fatalf("import %+v: %q", l, docText(tp))
	}
	if !strings.Contains(docText(tp), "skipped") {
		t.Errorf("skipped row not reported: %q", docText(tp))
	}
	out := filepath.Join(dir, "out.csv")
	postFromPage(tp, "about:passwords", map[string]string{"do": "export", "path": out, "token": formToken(tp)})
	if _, err := os.Stat(out); err == nil {
		t.Fatal("exported without confirmation")
	}
	postFromPage(tp, "about:passwords", map[string]string{"do": "export", "path": out, "confirm": "on", "token": formToken(tp)})
	fi, err := os.Stat(out)
	if err != nil {
		t.Fatalf("export: %v %q", err, docText(tp))
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("export mode %v", fi.Mode())
	}
	data, _ := os.ReadFile(out)
	if !strings.Contains(string(data), "ann,imp-pw-1") {
		t.Errorf("export %q", data)
	}
	// never overwrites an existing file
	if err := os.WriteFile(out, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	postFromPage(tp, "about:passwords", map[string]string{"do": "export", "path": out, "confirm": "on", "token": formToken(tp)})
	if data, _ := os.ReadFile(out); string(data) != "keep" {
		t.Error("export overwrote a file")
	}
}

func TestWebPageCannotDrivePasswordsPage(t *testing.T) {
	v := vault.OpenMemory(vault.Options{})
	_ = v.SaveLogin("https://example.com", "zoe", "drive-pw-1", false)
	s := newServer(t, map[string]string{
		"/link": `<a id=l href="about:passwords?delete=x">x</a><script>location.href="about:passwords"</script>`,
		"/form": `<form id=f method=post action="about:passwords"><input name=do value=reveal><input name=confirm value=on></form><script>f.submit()</script>`,
	})
	tp := newWebPage(t, func(c *Config) { c.Vault = v })
	tp.load(s.URL + "/link")
	tp.stays("/link")
	tp.load(s.URL + "/form")
	tp.stays("/form")
	if v.Count() != 1 {
		t.Error("web page changed the vault")
	}
}

func TestAutofillSettingsSection(t *testing.T) {
	prof := profile.OpenInMemory()
	tp := newTestPage(t, false, withProfile(prof))
	tp.load("about:settings")
	if txt := docText(tp); !strings.Contains(txt, "Autofill and passwords") || !strings.Contains(txt, "Offer to save passwords") {
		t.Fatalf("settings lack the autofill section: %q", txt)
	}
	ipAct(tp, section("autofill"), map[string]string{"save": "", "addr": "on"}, "") // internal page channel (internalchannel_test.go)
	if p := prof.Prefs().Get(); p.OfferSavePasswords || !p.AutofillAddresses {
		t.Errorf("prefs after save: save=%v addr=%v", p.OfferSavePasswords, p.AutofillAddresses)
	}
}

func TestAddressesPage(t *testing.T) {
	v := vault.OpenMemory(vault.Options{})
	tp := newTestPage(t, false, func(c *Config) { c.Vault = v })
	tp.load("about:addresses?add=1")
	// without the page's token: refused
	postFromPage(tp, "about:addresses", map[string]string{"do": "save", "given-name": "Ivy", "token": strings.Repeat("2", 32)})
	if len(v.Addresses()) != 0 {
		t.Fatal("saved with a wrong token")
	}
	tp.load("about:addresses?add=1")
	postFromPage(tp, "about:addresses", map[string]string{"do": "save", "given-name": "Ivy", "family-name": "<b>Lee</b>",
		"email": "ivy@example.org", "token": formToken(tp)})
	as := v.Addresses()
	if len(as) != 1 || as[0].FamilyName != "<b>Lee</b>" {
		t.Fatalf("addresses %+v: %q", as, docText(tp))
	}
	tp.load("about:addresses")
	if txt := docText(tp); !strings.Contains(txt, "<b>Lee</b>") {
		t.Errorf("list does not show the escaped name: %q", txt)
	}
	tp.do(func(d *Doc) {
		d.Document().Walk(func(n *dom.Node) bool {
			if n.IsHTMLElement("b") {
				t.Error("address markup was not escaped")
			}
			return true
		})
	})
}

func TestAutofillChangePasswordForm(t *testing.T) {
	page := `<form id=f action="/next" method=post>
<input id=c type=password autocomplete=current-password style="display:block;width:200px;height:24px">
<input id=n type=password autocomplete=new-password style="display:block;width:200px;height:24px">
<input id=r type=password autocomplete=new-password style="display:block;width:200px;height:24px">
<button id=go>Change</button></form>`
	tp, _, _, rec := afSetup(t, map[string]string{"/p": page, "/next": "<p>changed</p>"}, saveLogin("carol", "old-pw-111"))
	tp.load(tp.urlOf("/p"))
	tp.SendInput(platform.FocusEvent{Focused: true})
	for id, v := range map[string]string{"c": "old-pw-111", "n": "new-pw-222", "r": "new-pw-222"} {
		tp.click(id)
		tp.typeText(v)
		tp.key("Escape", 0)
	}
	tp.click("go")
	o := rec.waitOffer(t)
	if !o.Update || o.Username != "carol" || o.OldUsername != "carol" || o.Password != "new-pw-222" {
		t.Errorf("offer %+v", o)
	}
}

// TestAutofillPaletteFollowsTheme: the dropdown is dark under the dark
// browser theme (dogfood: a light dropdown under dark chrome).
func TestAutofillPaletteFollowsTheme(t *testing.T) {
	lum := func(s gfx.Solid) int { return int(s.R) + int(s.G) + int(s.B) }
	l, d := afPalette(false), afPalette(true)
	if lum(l.bg) < 600 || lum(l.text) > 200 {
		t.Errorf("light palette %+v", l)
	}
	if lum(d.bg) > 200 || lum(d.text) < 600 {
		t.Errorf("dark palette %+v", d)
	}
}
