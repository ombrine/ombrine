package ui

import (
	"errors"
	"math"
	"net/url"
	"strings"
	"sync"
	"time"

	"browser/engine"
	"browser/gfx"
	"browser/internal/geom"
	"browser/internal/i18n"
	"browser/platform"
	"browser/platform/keyring"
	"browser/profile"
	"browser/profile/vault"
)

// Password manager UI: the key icon at the right end of the address bar,
// the "Save password?" / "Update password?" bubble under it (Save, Never
// for this site, Not now; the username can be corrected and the password
// revealed), the setup and unlock prompts of a vault without a keyring,
// and the "Saved passwords for this site" bubble. The store is the
// profile's vault (profile/vault), opened in the background with the OS
// keyring (platform/keyring); private windows have none. Form detection
// and filling are the engine's (engine/autofill.go).

const (
	pwW    = 340.0
	pwRowH = 34.0
)

// pwVaults holds the vault of each profile (shared by the windows of a
// run).
var pwVaults struct {
	mu    sync.Mutex
	m     map[*profile.Profile]*vault.Vault
	owner map[*profile.Profile]*app // the run whose windows the vault's subscription updates
}

// releaseVault drops prof's vault when the run of a ends: its
// subscription holds the run, its windows and their pages.
func releaseVault(a *app, prof *profile.Profile) {
	pwVaults.mu.Lock()
	if _, ok := pwVaults.m[prof]; ok && pwVaults.owner[prof] == a {
		delete(pwVaults.m, prof)
		delete(pwVaults.owner, prof)
	}
	pwVaults.mu.Unlock()
}

// testVault, if set, supplies the vault (tests).
var testVault func(*profile.Profile) *vault.Vault

// pwUI is the password manager state of a window.
type pwUI struct {
	tabs   map[*tab]*pwTab
	bubble *pwBubble
}

// pwTab is the password state of one tab.
type pwTab struct {
	state engine.PasswordState
	offer *engine.PasswordOffer // pending save/update offer
}

type pwBubbleKind int

const (
	pwBubbleOffer   pwBubbleKind = iota // save / update
	pwBubbleSetup                       // no keyring: set a primary password inline
	pwBubbleConsent                     // no keyring: confirm storing without encryption
	pwBubbleLocked                      // primary password not entered
	pwBubbleManage                      // saved passwords for the site
)

type pwBubble struct {
	kind   pwBubbleKind
	tab    *tab
	offer  engine.PasswordOffer
	user   textField
	reveal bool
	rect   geom.Rect
	hover  string
	press  string
	errMsg string
	users  []string // manage: saved usernames
	// focused: the bubble takes the keyboard. A bubble the browser
	// opened by itself (an offer, whose timing the page chooses) does not:
	// keys go on to the page until the user clicks into the bubble.
	focused bool
	// shown: when the bubble appeared or last changed its layout; presses
	// within pwInputDelay of it are ignored (a click or Enter meant for
	// the page must not land on "Save"/"Update").
	shown time.Time
	// busy: a save or "Never" is running in the background (the vault
	// may wait for the OS keyring); the buttons do nothing meanwhile
	busy bool
	// plain: the vault keeps passwords unencrypted (ModePlain); the offer
	// says so every time (a forged plaintext vault file cannot always be
	// told from the real one: profile/vault, engine/SECURITY.md)
	plain bool
	// setup: the primary password and its confirmation (secret fields);
	// field is the one that takes keys (0 or 1)
	pw1, pw2 textField
	field    int
	// lines: the explanation of the setup, consent and locked bubbles,
	// wrapped to the bubble's width (pwLayout)
	lines []string
	// labelW: the label column left of the fields; btns: the left and
	// right buttons relative to the bubble's bottom-left corner. Both
	// fit their translated labels (pwLayout, fitlayout.go).
	labelW float64
	btns   [2]geom.Rect
	// stack: the labels go above the fields (too long beside them);
	// titleLines: the title, wrapped; top: where the content starts
	// below it
	stack      bool
	titleLines []string
	top        float64
}

// labelH is the height of a label above its field (stack), else 0.
func (bb *pwBubble) labelH() float64 {
	if bb.stack {
		return 16
	}
	return 0
}

// setupFields readies the secret fields of the setup bubble.
func (bb *pwBubble) setupFields() {
	bb.pw1.clear()
	bb.pw2.clear()
	bb.pw1.secret, bb.pw2.secret = true, true
	bb.pw1.max, bb.pw2.max = 256, 256
	bb.field = 0
}

// pwToSetup turns bb into the inline setup bubble (Save on a vault that
// has no storage yet: the login is kept in memory meanwhile).
func (b *Browser) pwToSetup(bb *pwBubble) {
	bb.kind, bb.errMsg, bb.focused = pwBubbleSetup, "", true
	bb.setupFields()
	b.pwLayout()
	b.fxDirty()
}

// pwInputDelay: input to the bubble is ignored this long after it
// appeared or changed (Chromium's InputEventActivationProtector, 500 ms
// as for the autofill dropdown).
var pwInputDelay = 500 * time.Millisecond

func (bb *pwBubble) early() bool { return time.Since(bb.shown) < pwInputDelay }

// vault returns the profile's vault, opening it in the background the
// first time. A private window of a regular run uses the regular
// profile's vault, as Firefox and Chromium do: saved passwords fill there
// and a password the user chooses to save goes to the regular profile
// (alwaysprivate.go); a -private run has none.
func (b *Browser) vault() *vault.Vault {
	prof := b.prof
	if reg := regularProfileOf(prof); reg != nil {
		prof = reg
	}
	if prof == nil {
		return nil
	}
	if testVault != nil {
		return testVault(prof)
	}
	if prof.InMemory() {
		return nil // private profile: nothing is saved, nothing filled
	}
	pwVaults.mu.Lock()
	defer pwVaults.mu.Unlock()
	if v := pwVaults.m[prof]; v != nil {
		return v
	}
	if pwVaults.m == nil {
		pwVaults.m = map[*profile.Profile]*vault.Vault{}
		pwVaults.owner = map[*profile.Profile]*app{}
	}
	v := vault.NewPending(prof.Dir())
	pwVaults.m[prof] = v
	a := b.app
	pwVaults.owner[prof] = a
	v.Subscribe(func() {
		if a == nil {
			return
		}
		a.eachWindow(func(w *Browser) {
			for _, t := range w.tabs {
				t.page.RefreshPasswordState()
			}
			w.dirtyCh = true
		})
	})
	go func() {
		prot, _ := keyring.Open() // nil: no keyring (setup asks the user)
		var p vault.Protector
		if prot != nil {
			p = prot
		}
		v.Load(vault.Options{Protector: p})
	}()
	return v
}

// pwConfigure adds the password manager to an engine page config.
func (b *Browser) pwConfigure(t *tab, cfg *engine.Config) {
	v := b.vault()
	if v == nil {
		return
	}
	cfg.Vault = v
	cfg.OnPasswordOffer = func(o engine.PasswordOffer) {
		t.postUser(func(b *Browser) { b.pwGotOffer(t, o) })
	}
	cfg.OnPasswordState = func(s engine.PasswordState) {
		t.post(func(b *Browser) { b.pwGotState(t, s) })
	}
	cfg.OnOpenInternal = func(u string) {
		if u != "about:passwords" && u != "about:addresses" {
			return
		}
		t.postUser(func(b *Browser) {
			if t.priv {
				b.withPrivateTab(func() { b.newTab(u) })
			} else {
				b.newTab(u)
			}
		})
	}
}

func (b *Browser) pwTabState(t *tab) *pwTab {
	if b.pw.tabs == nil {
		b.pw.tabs = map[*tab]*pwTab{}
	}
	s := b.pw.tabs[t]
	if s == nil {
		s = &pwTab{}
		b.pw.tabs[t] = s
		// forget closed tabs
		if len(b.pw.tabs) > len(b.tabs)+8 {
			live := map[*tab]bool{}
			for _, x := range b.tabs {
				live[x] = true
			}
			for x := range b.pw.tabs {
				if !live[x] {
					delete(b.pw.tabs, x)
				}
			}
		}
	}
	return s
}

func (b *Browser) pwGotOffer(t *tab, o engine.PasswordOffer) {
	if !b.hasTab(t) {
		return
	}
	s := b.pwTabState(t)
	s.offer = &o
	b.dirtyCh = true
	if b.cur() == t {
		b.pwOpenBubble(t, false)
	}
}

func (b *Browser) pwGotState(t *tab, st engine.PasswordState) {
	if !b.hasTab(t) {
		return
	}
	s := b.pwTabState(t)
	if s.offer != nil && st.Origin != s.offer.Origin {
		s.offer = nil // the tab left the site: the offer is gone
		if bb := b.pw.bubble; bb != nil && bb.tab == t && bb.kind == pwBubbleOffer {
			b.pwCloseBubble()
		}
	}
	s.state = st
	b.dirtyCh = true
}

// originOf returns the serialized origin of a URL ("" if none).
func originOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	o, _ := vault.NormalizeOrigin(u.Scheme + "://" + u.Host)
	return o
}

// pwKeyShown reports whether the key icon is shown for the current tab.
func (b *Browser) pwKeyShown() bool {
	t := b.cur()
	if t == nil || b.pw.tabs == nil || !b.chromeShown() {
		return false
	}
	s := b.pw.tabs[t]
	if s == nil {
		return false
	}
	if s.offer != nil {
		return true
	}
	st := s.state
	if st.Origin == "" || st.Origin != originOf(t.url) {
		return false
	}
	if st.Form {
		// a login waits in memory for the vault to be set up: the key
		// icon reopens the setup bubble
		if v := b.vault(); v != nil && pwNeedsSetup(v) {
			return true
		}
	}
	return st.Filled || st.Form && (st.Saved > 0 || st.Blocked)
}

// pwKeyRect is the key icon inside the right end of the address bar
// (left of the zoom indicator when that is shown).
func (b *Browser) pwKeyRect() geom.Rect {
	ar := b.addressRect()
	x := ar.Max.X - 32
	if t := b.cur(); t != nil {
		if pct := b.tabZoomPercent(t); pct != 100 {
			z := i18n.Format(i18n.Percent(pct))
			x -= b.painter(nil).measure(z) + 8
		}
	}
	return geom.RectXYWH(x, ar.Min.Y+3, 28, ar.H()-6)
}

// paintKeyIcon draws the key icon (paintChrome).
func (b *Browser) paintKeyIcon(p *painter) {
	if !b.pwKeyShown() {
		return
	}
	r := b.pwKeyRect()
	p.round(r, r.H()/2, colField)
	if b.hoverBtn == "key" || b.pw.bubble != nil {
		p.round(r, r.H()/2, colHover)
	}
	col := colIcon
	if s := b.pw.tabs[b.cur()]; s != nil && s.offer != nil {
		col = colFocus
	}
	paintKeyGlyph(p, r.Min.X+r.W()/2, r.Min.Y+r.H()/2, col)
}

// paintKeyGlyph draws a 16px key centred at cx, cy.
func paintKeyGlyph(p *painter, cx, cy float64, col gfx.Paint) {
	var ring gfx.Path
	ring.Arc(cx-3.5, cy, 3.6, 0, 2*math.Pi, false)
	p.c.Stroke(&ring, gfx.StrokeStyle{Width: 1.7}, col)
	p.rect(geom.RectXYWH(cx, cy-0.85, 7.5, 1.7), col)
	p.rect(geom.RectXYWH(cx+5.6, cy, 1.7, 3.2), col)
	p.rect(geom.RectXYWH(cx+2.8, cy, 1.7, 2.4), col)
}

// pwKeyClicked toggles the bubble from the key icon.
func (b *Browser) pwKeyClicked() {
	if b.pw.bubble != nil {
		b.pwCloseBubble()
		return
	}
	if t := b.cur(); t != nil {
		b.pwOpenBubble(t, true)
	}
}

// pwOpenBubble opens the bubble for tab t: the pending offer, else (from
// the key icon) the site's saved passwords.
func (b *Browser) pwOpenBubble(t *tab, fromKey bool) {
	v := b.vault()
	if v == nil {
		return
	}
	s := b.pwTabState(t)
	bb := &pwBubble{tab: t}
	switch {
	case s.offer != nil:
		bb.kind, bb.offer = pwBubbleOffer, *s.offer
		bb.plain = v.Mode() == vault.ModePlain
		bb.user.max = vault.MaxUsernameLen
		bb.user.set(s.offer.Username)
		bb.user.caret, bb.user.anchor = len(bb.user.r), len(bb.user.r)
	case fromKey && pwNeedsSetup(v):
		// logins wait in memory for the user to choose their storage
		bb.kind = pwBubbleSetup
		bb.setupFields()
	case fromKey:
		bb.kind = pwBubbleManage
		for _, m := range v.Matches(s.state.Origin) {
			if m.Kind == vault.MatchExact && len(bb.users) < 6 {
				u := m.Username
				if u == "" {
					u = i18n.T("passwords.no_username_paren", "(no username)")
				}
				bb.users = append(bb.users, u)
			}
		}
	default:
		return
	}
	if !fromKey && (b.fx.edit != nil || b.fx.menu != nil || b.pop.kind != popupNone) {
		return // the user is busy with the browser: the offer waits behind the key icon
	}
	bb.focused = fromKey
	b.closeMenus()
	b.closePopup()
	if b.fx.edit != nil {
		b.closeEditor(true)
	}
	b.pw.bubble = bb
	b.pwLayout()
	b.fxDirty()
}

func (b *Browser) pwLayout() {
	bb := b.pw.bubble
	bb.lines = nil
	if s := bb.body(); s != "" {
		bb.lines = wrapDialogText(b.painter(nil), s, pwW-32)
	}
	textH := 4 + 20*float64(len(bb.lines))
	// the label column and the buttons fit their labels; buttons that
	// do not fit side by side stack, the primary on top
	p := b.painter(nil)
	bb.titleLines = wrapLines(p, bb.title(), pwW-58, 2)
	bb.top = 46 + 20*float64(len(bb.titleLines)-1)
	u, pw := bb.fieldLabels()
	need := labelColW(p, []string{u, pw}, edLabel, 0, pwW)
	bb.labelW = math.Min(need, (pwW-32)/2)
	// labels too long to leave the fields room for the placeholder go
	// above the fields
	fieldW := pwW - 32 - bb.labelW - 8
	bb.stack = need > bb.labelW || bb.kind == pwBubbleOffer && p.measure(i18n.T("passwords.no_username", "No username"))+20 > fieldW
	ll, rl := bb.labels()
	bs, bh := btnRow(p, []string{rl, ll}, 96, 30, 12, 10, 8, 16, pwW-16, 0)
	bb.btns = [2]geom.Rect{bs[1].Translate(0, -14-bh), bs[0].Translate(0, -14-bh)}
	h := bb.top + bh - 30
	switch bb.kind {
	case pwBubbleOffer:
		h += 2*pwRowH + 18 + 52 + 2*bb.labelH()
	case pwBubbleSetup:
		h += textH + 2*pwRowH + 52 + 2*bb.labelH()
	case pwBubbleConsent, pwBubbleLocked:
		h += textH + 52
	case pwBubbleManage:
		h += 20*float64(max(len(bb.users), 1)) + 12 + 52
	}
	if bb.errMsg != "" {
		h += 20
	}
	if bb.plain && bb.kind == pwBubbleOffer {
		h += 20
	}
	kr := b.pwKeyRect()
	x := clampF(kr.Max.X-pwW+12, 4, b.uiW()-pwW-4)
	// hang from the key icon, starting over the toolbar edge (above the
	// page boundary, where a page cannot draw a look-alike; passkey.go)
	y := clampF(kr.Max.Y+5, 4, b.uiH()-h-4)
	if r := geom.RectXYWH(x, y, pwW, h); r != bb.rect {
		bb.rect = r
		bb.shown = time.Now() // moved buttons: the input delay starts again
	}
}

func (b *Browser) pwCloseBubble() {
	if b.pw.bubble == nil {
		return
	}
	b.pw.bubble = nil
	b.dirtyCh = true
	b.fxDirty()
}

// bubble geometry
func (bb *pwBubble) rows() (user, pass geom.Rect) {
	x0 := bb.rect.Min.X + 16 + max(bb.labelW, edLabel) + 8
	if bb.stack {
		x0 = bb.rect.Min.X + 16
	}
	w := bb.rect.Max.X - 16 - x0
	top := max(bb.top, 46)
	y := bb.rect.Min.Y + top + 18
	if bb.kind == pwBubbleSetup {
		y = bb.rect.Min.Y + top + 4 + 20*float64(len(bb.lines))
	}
	lh := bb.labelH()
	return geom.RectXYWH(x0, y+lh, w, pwRowH-6), geom.RectXYWH(x0, y+pwRowH+2*lh, w, pwRowH-6)
}

func (bb *pwBubble) eyeRect() geom.Rect {
	_, pr := bb.rows()
	return geom.RectXYWH(pr.Max.X-30, pr.Min.Y, 30, pr.H())
}

func (bb *pwBubble) buttons() (left, right geom.Rect) {
	if bb.btns[1].Empty() { // not laid out
		y := bb.rect.Max.Y - 44
		right = geom.RectXYWH(bb.rect.Max.X-16-96, y, 96, 30)
		left = geom.RectXYWH(right.Min.X-10-96, y, 96, 30)
		return
	}
	x, y := bb.rect.Min.X, bb.rect.Max.Y
	return bb.btns[0].Translate(x, y), bb.btns[1].Translate(x, y)
}

// paintLabel draws the label of the field in row: left of it, or above
// it (stack).
func (bb *pwBubble) paintLabel(p *painter, s string, row geom.Rect) {
	x := bb.rect.Min.X + 16
	if bb.stack {
		p.text(s, x, p.baseline(row.Min.Y-bb.labelH()-2, bb.labelH()), bb.rect.W()-32, colTextDim)
		return
	}
	p.text(s, x, p.baseline(row.Min.Y, row.H()), max(bb.labelW, edLabel), colTextDim)
}

// fieldLabels are the labels of the bubble's two fields (offer and
// setup).
func (bb *pwBubble) fieldLabels() (first, second string) {
	if bb.kind == pwBubbleSetup {
		return i18n.T("passwords.password", "Password"), i18n.T("passwords.confirm", "Confirm")
	}
	return i18n.T("passwords.username", "Username"), i18n.T("passwords.password", "Password")
}

func (bb *pwBubble) title() string {
	switch bb.kind {
	case pwBubbleOffer:
		if bb.offer.Update {
			return i18n.T("passwords.title_update", "Update password?")
		}
		return i18n.T("passwords.title_save", "Save password?")
	case pwBubbleSetup:
		return i18n.T("passwords.title_setup", "Protect your saved passwords")
	case pwBubbleConsent:
		return i18n.T("passwords.title_consent", "Store passwords without encryption?")
	case pwBubbleLocked:
		return i18n.T("passwords.title_locked", "Saved passwords are locked")
	}
	return i18n.T("passwords.title_manage", "Saved passwords for {host}", "host", vault.HostOf(bb.tabOrigin()))
}

// body is the explanation of the setup, consent and locked bubbles.
func (bb *pwBubble) body() string {
	switch bb.kind {
	case pwBubbleSetup:
		return i18n.T("passwords.setup_body", "No system keyring was found. Set a primary password to encrypt your saved passwords.")
	case pwBubbleConsent:
		return i18n.T("passwords.consent_body", "Anyone who can read your profile folder will be able to read these passwords. You can set a primary password later on the Passwords page.")
	case pwBubbleLocked:
		return i18n.T("passwords.locked_body", "Enter your primary password on the Passwords page, then save again from the key icon in the address bar.")
	}
	return ""
}

func (bb *pwBubble) tabOrigin() string {
	if bb.kind == pwBubbleOffer {
		return bb.offer.Origin
	}
	if bb.tab != nil {
		return originOf(bb.tab.url)
	}
	return ""
}

func (bb *pwBubble) labels() (left, right string) {
	switch bb.kind {
	case pwBubbleOffer:
		if bb.offer.Update {
			return i18n.T("passwords.not_now", "Not now"), i18n.T("passwords.update", "Update")
		}
		return i18n.T("passwords.never", "Never"), i18n.T("common.save", "Save")
	case pwBubbleSetup:
		return i18n.T("passwords.no_password", "No password…"), i18n.T("passwords.set_password", "Set password")
	case pwBubbleConsent:
		return i18n.T("common.back", "Back"), i18n.T("passwords.dont_encrypt", "Don't encrypt")
	case pwBubbleLocked:
		return i18n.T("passwords.not_now", "Not now"), i18n.T("passwords.unlock", "Unlock…")
	}
	return i18n.T("passwords.manage", "Manage…"), i18n.T("common.done", "Done")
}

// pwAccept runs the right (primary) button.
func (b *Browser) pwAccept() {
	bb := b.pw.bubble
	v := b.vault()
	if bb == nil || v == nil {
		return
	}
	switch bb.kind {
	case pwBubbleOffer:
		if bb.busy {
			return
		}
		o := bb.offer
		user := strings.TrimSpace(bb.user.text())
		// the vault may have to ask the OS keyring, which can show an
		// unlock prompt or hang: never on the UI goroutine
		bb.busy = true
		b.fxDirty()
		go func() {
			err := pwSaveOffer(v, o, user)
			b.postUser(func() { b.pwSaved(bb, err) })
		}()
	case pwBubbleSetup:
		b.pwSetPrimary(bb, v)
	case pwBubbleConsent:
		b.pwSetupRun(bb, v.UsePlaintext)
	case pwBubbleLocked:
		priv := bb.tab != nil && bb.tab.priv
		b.pwCloseBubble()
		if priv {
			b.withPrivateTab(func() { b.newTab("about:passwords") })
		} else {
			b.newTab("about:passwords")
		}
	default:
		b.pwCloseBubble()
	}
}

// pwNeedsSetup reports whether logins wait in memory for the user to
// choose how the vault stores them (no keyring).
func pwNeedsSetup(v *vault.Vault) bool {
	st, _ := v.State()
	return st == vault.StateNeedsSetup && v.HasPending()
}

// pwSetPrimary checks the two fields of the setup bubble and sets the
// primary password in the background (PBKDF2).
func (b *Browser) pwSetPrimary(bb *pwBubble, v *vault.Vault) {
	pw := bb.pw1.text()
	switch {
	case len([]rune(pw)) < vault.MinPrimaryLen:
		bb.errMsg = i18n.T("passwords.too_short", "Use at least {n, plural, one {# character} other {# characters}}", "n", vault.MinPrimaryLen)
	case pw != bb.pw2.text():
		bb.errMsg = i18n.T("passwords.mismatch", "The passwords do not match")
	default:
		b.pwSetupRun(bb, func() error { return v.SetPrimaryPassword("", pw) })
		return
	}
	b.pwLayout()
	b.fxDirty()
}

// pwSetupRun runs a setup action (primary password or plaintext consent)
// off the UI goroutine; the pending logins are written by the vault once
// it succeeds, and stay in memory when it fails.
func (b *Browser) pwSetupRun(bb *pwBubble, f func() error) {
	if bb.busy {
		return
	}
	bb.busy, bb.errMsg = true, ""
	b.fxDirty()
	go func() {
		err := f()
		b.postUser(func() {
			bb.busy = false
			if err == nil {
				bb.pw1.clear()
				bb.pw2.clear()
				if b.pw.bubble == bb {
					b.pwCloseBubble()
				}
				if bb.tab != nil && b.hasTab(bb.tab) {
					bb.tab.page.RefreshPasswordState()
				}
				return
			}
			if b.pw.bubble == bb {
				bb.errMsg = i18n.T("passwords.setup_failed", "Not set up: {error}", "error", err.Error())
				b.pwLayout()
				b.fxDirty()
			}
		})
	}()
}

// pwSaveOffer stores an accepted offer (any goroutine).
func pwSaveOffer(v *vault.Vault, o engine.PasswordOffer, user string) error {
	if o.Update {
		for _, m := range v.Matches(o.Origin) {
			if m.Kind == vault.MatchExact && m.Username == o.OldUsername {
				err := v.UpdateLogin(m.ID, user, o.Password)
				if errors.Is(err, vault.ErrNeedsSetup) {
					break // a login kept in memory: SaveLogin replaces it
				}
				return err
			}
		}
	}
	return v.SaveLogin(o.Origin, user, o.Password, o.Generated)
}

// pwSaved finishes pwAccept on the UI goroutine.
func (b *Browser) pwSaved(bb *pwBubble, err error) {
	bb.busy = false
	if err == nil {
		b.pwDropOffer(bb.tab)
		if b.pw.bubble == bb {
			b.pwCloseBubble()
		}
		if bb.tab != nil && b.hasTab(bb.tab) {
			bb.tab.page.RefreshPasswordState()
		}
		return
	}
	if errors.Is(err, vault.ErrNeedsSetup) {
		// kept in memory by the vault (offered for filling in this
		// session) until the user chooses how to store it, right here
		b.pwDropOffer(bb.tab)
		if bb.tab != nil && b.hasTab(bb.tab) {
			bb.tab.page.RefreshPasswordState()
		}
	}
	if b.pw.bubble != bb {
		return // closed meanwhile (the key icon reopens the setup)
	}
	switch {
	case errors.Is(err, vault.ErrNeedsSetup):
		b.pwToSetup(bb)
		return
	case errors.Is(err, vault.ErrLocked):
		bb.kind, bb.errMsg = pwBubbleLocked, ""
	default:
		bb.errMsg = i18n.T("passwords.save_failed", "Not saved: {error}", "error", err.Error())
	}
	b.pwLayout()
	b.fxDirty()
}

// pwDecline runs the left button.
func (b *Browser) pwDecline() {
	bb := b.pw.bubble
	v := b.vault()
	if bb == nil || v == nil {
		return
	}
	switch bb.kind {
	case pwBubbleOffer:
		if bb.busy {
			return
		}
		if !bb.offer.Update {
			bb.busy = true
			origin := bb.offer.Origin
			go func() { // the vault may wait for the OS keyring
				err := v.Never(origin)
				b.postUser(func() {
					bb.busy = false
					if err != nil && !errors.Is(err, vault.ErrNeedsSetup) {
						if b.pw.bubble == bb {
							bb.errMsg = i18n.T("passwords.save_failed", "Not saved: {error}", "error", err.Error())
							b.pwLayout()
							b.fxDirty()
						}
						return
					}
					b.pwDropOffer(bb.tab)
					if b.pw.bubble == bb {
						b.pwCloseBubble()
					}
				})
			}()
			return
		}
		b.pwDropOffer(bb.tab)
		b.pwCloseBubble()
	case pwBubbleManage:
		priv := bb.tab != nil && bb.tab.priv
		b.pwCloseBubble()
		if priv {
			b.withPrivateTab(func() { b.newTab("about:passwords") })
		} else {
			b.newTab("about:passwords")
		}
	case pwBubbleSetup:
		if bb.busy {
			return
		}
		// storing without encryption needs its own explicit confirmation
		bb.pw1.clear()
		bb.pw2.clear()
		bb.kind, bb.errMsg = pwBubbleConsent, ""
		b.pwLayout()
		b.fxDirty()
	case pwBubbleConsent:
		if bb.busy {
			return
		}
		b.pwToSetup(bb)
	default:
		b.pwCloseBubble()
	}
}

func (b *Browser) pwDropOffer(t *tab) {
	if t == nil || b.pw.tabs == nil {
		return
	}
	if s := b.pw.tabs[t]; s != nil {
		s.offer = nil
	}
	b.dirtyCh = true
}

// pwKey handles keys while the bubble is open. True if consumed. An
// unfocused bubble takes no keys.
func (b *Browser) pwKey(ev platform.KeyEvent) bool {
	bb := b.pw.bubble
	if !bb.focused {
		return false
	}
	if !ev.Down {
		return true
	}
	b.fxDirty()
	switch ev.Key {
	case "Escape":
		b.pwCloseBubble() // "Not now": the offer stays behind the key icon
		return true
	case "Enter":
		if !ev.Repeat && !bb.early() {
			b.pwAccept()
		}
		return true
	}
	if bb.kind == pwBubbleOffer {
		if used, _ := bb.user.key(ev, b.clip); used {
			return true
		}
	}
	if bb.kind == pwBubbleSetup {
		if ev.Key == "Tab" {
			bb.field = 1 - bb.field
			return true
		}
		f := &bb.pw1
		if bb.field == 1 {
			f = &bb.pw2
		}
		if used, changed := f.key(ev, b.clip); used {
			if changed {
				bb.errMsg = ""
			}
			return true
		}
	}
	if accelMods(ev.Mods) && !isModifierKey(ev.Key) {
		b.pwCloseBubble()
		return false // the shortcut runs
	}
	return true
}

// pwMouse handles the mouse for the key icon and the bubble. True if
// consumed.
func (b *Browser) pwMouse(ev platform.MouseEvent) bool {
	pt := b.devPt(ev.X, ev.Y)
	onKey := b.pwKeyShown() && b.pwKeyRect().Contains(pt)
	bb := b.pw.bubble
	if bb == nil {
		if onKey {
			if b.hoverBtn != "key" {
				b.hoverBtn = "key"
				b.dirtyCh = true
			}
			if ev.Kind == platform.MouseDown && ev.Button == platform.ButtonLeft {
				b.pwKeyClicked()
			}
			return true
		}
		if b.hoverBtn == "key" {
			b.hoverBtn = ""
			b.dirtyCh = true
		}
		return false
	}
	lb, rb := bb.buttons()
	ur, pr := bb.rows()
	hit := ""
	switch {
	case lb.Contains(pt):
		hit = "left"
	case rb.Contains(pt):
		hit = "right"
	case bb.kind == pwBubbleOffer && bb.eyeRect().Contains(pt):
		hit = "eye"
	case bb.kind == pwBubbleOffer && ur.Contains(pt):
		hit = "user"
	case bb.kind == pwBubbleSetup && ur.Contains(pt):
		hit = "pw1"
	case bb.kind == pwBubbleSetup && pr.Contains(pt):
		hit = "pw2"
	}
	if hit != bb.hover {
		bb.hover = hit
		b.fxDirty()
	}
	inside := bb.rect.Contains(pt)
	switch ev.Kind {
	case platform.MouseDown:
		if !inside {
			b.pwCloseBubble()
			return onKey // a click on the key only closes the bubble
		}
		if bb.early() {
			bb.press = ""
			return true // too soon after it appeared: ignored
		}
		bb.focused = true
		bb.press = hit
		if hit == "user" {
			bb.user.caret = bb.user.indexAt(b.painter(nil), ur.Min.X+8, pt.X)
			if !ev.Mods.Shift() {
				bb.user.anchor = bb.user.caret
			}
		}
		if hit == "pw1" || hit == "pw2" {
			f, r := &bb.pw1, ur
			bb.field = 0
			if hit == "pw2" {
				f, r, bb.field = &bb.pw2, pr, 1
			}
			f.caret = f.indexAt(b.painter(nil), r.Min.X+8, pt.X)
			if !ev.Mods.Shift() {
				f.anchor = f.caret
			}
		}
		b.fxDirty()
	case platform.MouseUp:
		pressed := bb.press
		bb.press = ""
		if pressed != hit || ev.Button != platform.ButtonLeft {
			return inside
		}
		switch hit {
		case "left":
			b.pwDecline()
		case "right":
			b.pwAccept()
		case "eye":
			bb.reveal = !bb.reveal
			b.fxDirty()
		}
	}
	return inside || bb.press != ""
}

// pwBubbleRect returns the open bubble's rectangle (overlayRects).
func (b *Browser) pwBubbleRect() (geom.Rect, bool) {
	if b.pw.bubble == nil {
		return geom.Rect{}, false
	}
	if t := b.cur(); t != b.pw.bubble.tab {
		b.pw.bubble = nil // another tab is shown
		return geom.Rect{}, false
	}
	r := b.pw.bubble.rect
	r.Min.Y -= pkArrowH // the arrow to the key icon (passkey.go paintPanelArrow)
	return r, true
}

// paintPwBubble draws the bubble (paintBrowse).
func (b *Browser) paintPwBubble(p *painter) {
	bb := b.pw.bubble
	if bb == nil {
		return
	}
	r := bb.rect
	paintPanel(p, r)
	if kr := b.pwKeyRect(); r.Min.Y > kr.Max.Y { // passkey.go: arrow to the key icon
		paintPanelArrow(p, r, clampF(kr.Min.X+kr.W()/2, r.Min.X+16, r.Max.X-16))
	}
	paintKeyGlyph(p, r.Min.X+24, r.Min.Y+24, colFocus)
	title := bb.titleLines
	if len(title) == 0 {
		title = []string{bb.title()}
	}
	for i, s := range title {
		p.text(s, r.Min.X+42, r.Min.Y+29+20*float64(i), r.W()-58, colText)
	}
	y := r.Min.Y + max(bb.top, 46)
	switch bb.kind {
	case pwBubbleOffer:
		p.text(pwForLine(p, bb.offer.Origin, r.W()-32), r.Min.X+16, y+8, r.W()-32, colTextDim)
		ur, pr := bb.rows()
		ul, pl := bb.fieldLabels()
		label := func(s string, row geom.Rect) {
			bb.paintLabel(p, s, row)
		}
		label(ul, ur)
		p.round(ur, 4, colField)
		if bb.focused {
			p.strokeRound(ur.Inset(1, 1, 1, 1), 4, 2, colFocus)
		} else {
			p.strokeRound(ur.Inset(0.5, 0.5, 0.5, 0.5), 4, 1, colBorder)
		}
		bb.user.paint(p, ur.Inset(2, 8, 2, 8), bb.focused, i18n.T("passwords.no_username", "No username"))
		label(pl, pr)
		p.round(pr, 4, colField)
		p.strokeRound(pr.Inset(0.5, 0.5, 0.5, 0.5), 4, 1, colBorder)
		shown := strings.Repeat("•", min(len([]rune(bb.offer.Password)), 24))
		if bb.reveal {
			shown = bb.offer.Password
		}
		p.c.Save()
		p.c.ClipRect(pr.Inset(0, 32, 0, 0))
		p.text(shown, pr.Min.X+8, p.baseline(pr.Min.Y, pr.H()), pr.W()-44, colText)
		p.c.Restore()
		er := bb.eyeRect()
		if bb.hover == "eye" {
			p.round(er.Inset(3, 3, 3, 3), 4, colHover)
		}
		paintEye(p, er.Min.X+er.W()/2, er.Min.Y+er.H()/2, !bb.reveal)
		y = pr.Max.Y + 6
	case pwBubbleSetup:
		for i, l := range bb.lines {
			p.text(l, r.Min.X+16, y+8+float64(i)*20, r.W()-32, colTextDim)
		}
		ur, pr := bb.rows()
		l1, l2 := bb.fieldLabels()
		for i, f := range []*textField{&bb.pw1, &bb.pw2} {
			row, label := ur, l1
			if i == 1 {
				row, label = pr, l2
			}
			bb.paintLabel(p, label, row)
			p.round(row, 4, colField)
			focused := bb.focused && bb.field == i
			if focused {
				p.strokeRound(row.Inset(1, 1, 1, 1), 4, 2, colFocus)
			} else {
				p.strokeRound(row.Inset(0.5, 0.5, 0.5, 0.5), 4, 1, colBorder)
			}
			f.paint(p, row.Inset(2, 8, 2, 8), focused, "")
		}
		y = pr.Max.Y + 6
	case pwBubbleConsent, pwBubbleLocked:
		for i, l := range bb.lines {
			p.text(l, r.Min.X+16, y+8+float64(i)*20, r.W()-32, colTextDim)
		}
		y += 4 + 20*float64(len(bb.lines))
	case pwBubbleManage:
		if len(bb.users) == 0 {
			p.text(i18n.T("passwords.none_for_site", "No passwords saved for this site."), r.Min.X+16, y+8, r.W()-32, colTextDim)
		}
		for i, u := range bb.users {
			p.text(u, r.Min.X+16, y+8+float64(i)*20, r.W()-32, colText)
		}
	}
	warnY := 0.0
	if bb.errMsg != "" {
		_, rb := bb.buttons()
		p.text(bb.errMsg, r.Min.X+16, rb.Min.Y-10, r.W()-32, colWarn)
		warnY = 20
	}
	if bb.plain && bb.kind == pwBubbleOffer {
		_, rb := bb.buttons()
		p.text(i18n.T("passwords.plain_warning", "Saved without encryption on this device"), r.Min.X+16, rb.Min.Y-10-warnY, r.W()-32, colWarn)
	}
	lb, rb := bb.buttons()
	ll, rl := bb.labels()
	p.round(lb, 15, colField)
	p.strokeRound(lb.Inset(0.5, 0.5, 0.5, 0.5), 15, 1, colBorder)
	if bb.hover == "left" {
		p.round(lb, 15, colHover)
	}
	lw := p.measure(ll)
	p.text(ll, lb.Min.X+max(0, (lb.W()-lw)/2), p.baseline(lb.Min.Y, lb.H()), lb.W(), colFocus)
	p.round(rb, 15, colFocus)
	if bb.hover == "right" {
		p.round(rb, 15, colHover)
	}
	rw := p.measure(rl)
	p.text(rl, rb.Min.X+max(0, (rb.W()-rw)/2), p.baseline(rb.Min.Y, rb.H()), rb.W(), colOnAccent)
}

// pwForLine is the "for <host>" line of the offer bubble, at most maxW
// wide. A long host is cut on the left, so the registrable domain at its
// end always shows (accounts.example.com.evil.test must not read as
// "accounts.example.com…"); http origins are marked.
func pwForLine(p *painter, origin string, maxW float64) string {
	host := vault.HostOf(origin)
	if strings.HasPrefix(origin, "http:") {
		host = "http://" + host
	}
	s := i18n.T("passwords.for_host", "for {host}", "host", host)
	if p.measure(s) <= maxW {
		return s
	}
	r := []rune(host)
	lo, hi := 0, len(r) // keep r[lo:]: smallest lo that fits
	for lo < hi {
		mid := (lo + hi) / 2
		if p.measure(i18n.T("passwords.for_host", "for {host}", "host", "…"+string(r[mid:]))) <= maxW {
			hi = mid
		} else {
			lo = mid + 1
		}
	}
	return i18n.T("passwords.for_host", "for {host}", "host", "…"+string(r[lo:]))
}

// paintEye draws the reveal toggle (struck through while hidden).
func paintEye(p *painter, cx, cy float64, strike bool) {
	var e gfx.Path
	e.Ellipse(cx, cy, 7, 4.2, 0, 0, 2*math.Pi, false)
	p.c.Stroke(&e, gfx.StrokeStyle{Width: 1.4}, colIcon)
	var pupil gfx.Path
	pupil.Arc(cx, cy, 1.9, 0, 2*math.Pi, false)
	p.c.Fill(&pupil, gfx.NonZero, colIcon)
	if strike {
		p.line(cx-6, cy+5, cx+6, cy-5, 1.4, colIcon)
	}
}
