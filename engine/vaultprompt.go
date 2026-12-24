package engine

// The password manager's primary-password prompt. Unlocking the vault,
// showing saved passwords, exporting them and changing the primary
// password need the primary password; it is never typed into a page,
// not even about:passwords. The page's form only starts the action; the
// password goes into the browser's own prompt (Config.OnPasskeyRequest,
// kind PasskeyPrimary), a chrome panel hanging from the address bar over
// the toolbar edge (ui/passkey.go), which no page can draw or imitate. So
// a page that copies about:passwords under its own address never gets the
// real unlock UI, and users learn that the primary password goes only
// into that panel.
//
// Flow (loop goroutine unless noted):
//
//  1. A verified POST (internal initiator + single-use token) of unlock,
//     reveal, export or setpp on a vault with a primary password starts a
//     vaultPrompt instead of reading a "pp" field; the page says to use
//     the prompt.
//  2. The UI calls CheckPassword (its own goroutine) until the password
//     is right, the user cancels, or pkMaxPasswordTries is exceeded. On
//     the right password the action runs there (unlock, export, change)
//     or is granted (reveal).
//  3. On the answer, if about:passwords is still the current top-level
//     document, it is navigated (replacing its entry) to
//     about:passwords?grant=<single-use action token>, which shows the
//     result; a reveal shows the passwords only on that response.
//     Leaving the page closes the prompt.

import (
	"errors"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"browser/internal/i18n"
	"browser/profile/vault"
)

type vaultPrompt struct {
	p      *Page
	do     string
	q      string // search to keep
	path   string // export
	newPW  string // setpp
	tries  atomic.Int32
	cancel chan struct{}
	over   bool

	mu      sync.Mutex
	ok      bool // password accepted (and action run)
	reveal  bool
	msg     string
	errText string

	token string // grant token (loop)
}

// vpTitles are the prompt's title, button and message per action
// (translated when the prompt opens).
var vpTitles = map[string][3]i18n.Msg{
	"unlock": {i18n.M("vaultprompt.unlock_title", "Unlock saved passwords"), i18n.M("vaultprompt.unlock_ok", "Unlock"), i18n.M("vaultprompt.unlock_msg", "Enter your primary password to unlock your saved passwords and passkeys.")},
	"reveal": {i18n.M("vaultprompt.reveal_title", "Show saved passwords"), i18n.M("vaultprompt.reveal_ok", "Show"), i18n.M("vaultprompt.reveal_msg", "Enter your primary password to show your saved passwords on the Passwords page.")},
	"export": {i18n.M("vaultprompt.export_title", "Export saved passwords"), i18n.M("vaultprompt.export_ok", "Export"), i18n.M("vaultprompt.export_msg", "Enter your primary password to write your saved passwords to a file that is not protected.")},
	"setpp":  {i18n.M("vaultprompt.setpp_title", "Change primary password"), i18n.M("vaultprompt.setpp_ok", "Change"), i18n.M("vaultprompt.setpp_msg", "Enter your current primary password to change it.")},
}

// vpAction starts the primary-password prompt for action do when the
// vault has a primary password (handled true); passwordsAction runs the
// other cases as before.
func (p *Page) vpAction(v *vault.Vault, do string, f url.Values, d *pwData) (msg, errText string, handled bool) {
	if _, ok := vpTitles[do]; !ok || !v.HasPrimaryPassword() {
		return "", "", false
	}
	switch do {
	case "reveal":
		if f.Get("confirm") != "on" {
			return "", i18n.T("vaultprompt.tick_show", "Tick the confirmation to show passwords."), true
		}
	case "export":
		if f.Get("confirm") != "on" {
			return "", i18n.T("vaultprompt.tick_export", "Tick the confirmation to export."), true
		}
	case "setpp":
		n := f.Get("new")
		if n != f.Get("new2") {
			return "", i18n.T("vaultprompt.mismatch", "The new passwords do not match."), true
		}
		if n != "" && utf8.RuneCountInString(n) < vault.MinPrimaryLen {
			return "", i18n.T("vaultprompt.too_short", "The primary password needs at least {n, plural, one {# character} other {# characters}}.", "n", vault.MinPrimaryLen), true
		}
	}
	h := p.cfg.OnPasskeyRequest
	if h == nil {
		return "", i18n.T("vaultprompt.no_window", "The primary password can only be entered in a browser window."), true
	}
	if old := p.pk.vp; old != nil {
		old.end()
	}
	vp := &vaultPrompt{p: p, do: do, q: d.Q, path: f.Get("path"), newPW: f.Get("new"), cancel: make(chan struct{})}
	p.pk.vp = vp
	t := vpTitles[do]
	var once sync.Once
	h(PasskeyRequest{Kind: PasskeyPrimary, Origin: "about:passwords", Title: t[0].String(), OKLabel: t[1].String(), Message: t[2].String(),
		Password: true, CheckPassword: vp.check, Cancel: vp.cancel},
		func(dec PasskeyDecision) {
			once.Do(func() { p.post("passkey", func() { vp.decided(dec) }) })
		})
	vp.watch()
	if do == "export" {
		d.ExportPath = vp.path
	}
	return i18n.T("vaultprompt.use_prompt", "Enter your primary password in the browser's prompt under the address bar. It is never asked for inside a page."), "", true
}

// check verifies pw and runs the action (UI's goroutine: slow, PBKDF2).
func (vp *vaultPrompt) check(pw string) error {
	if vp.tries.Add(1) > pkMaxPasswordTries {
		return ErrPasskeyAttempts
	}
	v := vp.p.cfg.Vault
	if v == nil {
		return vault.ErrWrongPassword
	}
	vp.mu.Lock()
	defer vp.mu.Unlock()
	if vp.ok {
		return nil
	}
	fail := func(prefix string, err error) error {
		if errors.Is(err, vault.ErrWrongPassword) {
			return err // the prompt asks again
		}
		vp.ok, vp.errText = true, i18n.T("vaultprompt.fail", "{what}: {err}", "what", prefix, "err", err.Error())
		return nil
	}
	switch vp.do {
	case "unlock":
		if err := v.Unlock(pw); err != nil {
			return fail(i18n.T("vaultprompt.unlock_failed", "Could not unlock"), err)
		}
		// Unlock accepts anything when another tab opened the vault
		if err := v.VerifyPrimaryPassword(pw); err != nil {
			return fail(i18n.T("vaultprompt.unlock_failed", "Could not unlock"), err)
		}
		vp.msg = i18n.T("vaultprompt.unlocked", "Saved passwords unlocked.")
	case "reveal":
		if err := v.VerifyPrimaryPassword(pw); err != nil {
			return fail(i18n.T("vaultprompt.not_shown", "Passwords not shown"), err)
		}
		vp.reveal = true
	case "export":
		if err := v.VerifyPrimaryPassword(pw); err != nil {
			return fail(i18n.T("vaultprompt.not_exported", "Not exported"), err)
		}
		n, err := writeExportFile(vp.path, v)
		if err != nil {
			vp.ok, vp.errText = true, i18n.T("vaultprompt.export_failed", "Export failed: {err}", "err", err.Error())
			return nil
		}
		vp.msg = i18n.T("vaultprompt.exported", "Exported {n, plural, one {# password} other {# passwords}} to {path} at {time}. Delete the file when you no longer need it.", "n", n, "path", expandHome(vp.path), "time", i18n.Time(time.Now()))
	case "setpp":
		if err := v.VerifyPrimaryPassword(pw); err != nil {
			return fail(i18n.T("vaultprompt.not_changed", "Primary password not changed"), err)
		}
		if err := v.SetPrimaryPassword(pw, vp.newPW); err != nil {
			return fail(i18n.T("vaultprompt.not_changed", "Primary password not changed"), err)
		}
		vp.msg = i18n.T("vaultprompt.pp_set", "Primary password set.")
		if vp.newPW == "" {
			vp.msg = i18n.T("vaultprompt.pp_removed", "Primary password removed; saved passwords are protected by the system keyring.")
		}
		vp.newPW = ""
	}
	vp.ok = true
	return nil
}

// watch closes the prompt when about:passwords is left or the page
// closes.
func (vp *vaultPrompt) watch() {
	p := vp.p
	go func() {
		t := time.NewTicker(pkWatchEvery)
		defer t.Stop()
		for {
			select {
			case <-vp.cancel:
				return
			case <-p.quit:
				return
			case <-t.C:
				p.post("passkey", func() {
					if ds := p.cur; ds == nil || aboutName(ds.url) != "passwords" || ds.unloading {
						vp.end()
					}
				})
			}
		}
	}()
}

// end closes the prompt without a result.
func (vp *vaultPrompt) end() {
	if vp.over {
		return
	}
	vp.over = true
	close(vp.cancel)
	vp.mu.Lock()
	vp.newPW = ""
	vp.mu.Unlock()
	if vp.p.pk.vp == vp {
		vp.p.pk.vp = nil
	}
}

// decided shows the result on the current about:passwords document.
func (vp *vaultPrompt) decided(dec PasskeyDecision) {
	if vp.over {
		return
	}
	p := vp.p
	vp.end()
	vp.mu.Lock()
	ok := vp.ok
	if !ok {
		vp.reveal, vp.msg = false, ""
		if vp.tries.Load() > pkMaxPasswordTries {
			vp.errText = i18n.T("vaultprompt.too_many", "Too many wrong primary passwords.")
		} else {
			vp.errText = i18n.T("vaultprompt.canceled", "Canceled.")
		}
	}
	vp.mu.Unlock()
	if ok && vp.do != "reveal" && vp.do != "export" {
		p.afVaultChanged()
	}
	ds := p.cur
	if ds == nil || aboutName(ds.url) != "passwords" || ds.unloading {
		return
	}
	vp.token = newActionToken()
	p.pk.grant = vp
	u := "about:passwords?grant=" + url.QueryEscape(vp.token)
	if vp.q != "" {
		u += "&q=" + url.QueryEscape(vp.q)
	}
	ds.navigate(navRequest{url: u, initiator: ds.url, source: ds, replace: true})
}

// vpGrant applies a finished prompt's result to the about:passwords page
// being built (GET ?grant=, trusted, single-use).
func (p *Page) vpGrant(q url.Values, tokenOK func(url.Values) bool, d *pwData) {
	g := p.pk.grant
	tok := q.Get("grant")
	if g == nil || tok == "" || g.token != tok || !tokenOK(url.Values{"token": {tok}}) {
		d.Err = i18n.T("vaultprompt.expired", "This form has expired; please try again.")
		return
	}
	p.pk.grant = nil
	g.mu.Lock()
	defer g.mu.Unlock()
	d.Msg, d.Err, d.Reveal = g.msg, g.errText, g.reveal
	if g.do == "export" && g.errText != "" && strings.TrimSpace(g.path) != "" {
		d.ExportPath = g.path
	}
}
