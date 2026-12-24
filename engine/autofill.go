package engine

// Password manager and form autofill, engine side (the store is
// profile/vault, the UI bubble and key icon are in ui/passwords.go).
//
// Security model (docs/security-guidelines.md STATE-04, UI-03; Chromium's password
// manager design):
//   - Only top-level documents with an http(s) tuple origin take part:
//     never frames (cross-origin or not), sandboxed/opaque documents,
//     internal about: pages or file: documents.
//   - Nothing is filled without a user gesture: the suggestion dropdown
//     opens only on a trusted press on the field itself (or ArrowDown),
//     and values are written only when the user picks a row with a
//     trusted click (press and release on the same row) or Enter. There
//     is no fill on page load, so script cannot read a saved password
//     before the user chose it, and the dropdown is drawn by the engine
//     (no DOM nodes, nothing in the accessibility or text-mode output).
//   - The dropdown is shown only entirely inside the viewport, for a
//     focused, visible, uncovered field inside the viewport, in a focused
//     window; it is re-checked before every frame and every pick (and
//     closed or moved). A pick needs the dropdown painted where it is for
//     afMinChooseDelay (Chromium's 500 ms; clicks and Enter alike).
//   - Every fill re-checks the target at fill time: same document, still
//     connected, still the field the menu was opened for, visible
//     (afVisible: size, visibility, accumulated opacity, legible text,
//     near the viewport, not clipped or covered by a hit test), enabled
//     and writable. Hidden companion fields (a hidden username, password
//     or address field next to the visible one) are never filled.
//   - Origin matching is the vault's (exact origin, PSL-matched
//     subdomains and http->https upgrades are offered with their origin
//     shown and filled only when chosen; https logins are never offered
//     to http pages).
//   - autocomplete=off is ignored for password fields (as Chromium);
//     one-time-code fields are never filled with or saved as passwords.
//
// Saving: values the user typed (trusted edits, edit.go; afTyped records
// them before the page's input handlers run, and a field script changed
// in between no longer counts) into a form
// with a password field are kept as a provisional login. A submission
// is a form submission or script navigation of the document, a
// pushState, or the removal of the password field after typing (SPA).
// Form submissions are offered once the next document loaded and has no
// empty visible password field (a failed sign-in shows the form again);
// the others are offered at once. The offer goes to Config.OnPasswordOffer.

import (
	"strings"
	"time"
	"unicode/utf8"

	"browser/css"
	"browser/dom"
	"browser/gfx"
	"browser/gfx/text"
	"browser/internal/geom"
	"browser/layout"
	"browser/profile/vault"
)

// PasswordOffer is a submitted login the UI may offer to save
// (Config.OnPasswordOffer).
type PasswordOffer struct {
	Origin   string // origin the login belongs to
	Username string
	Password string
	// Update: an existing login (OldUsername) gets the new password.
	Update      bool
	OldUsername string
	// Generated: the browser generated the password.
	Generated bool
}

// PasswordState is the password-manager state of the top-level document
// (Config.OnPasswordState): the UI shows the key icon from it.
type PasswordState struct {
	Origin  string // "" when the document cannot use saved passwords
	Saved   int    // logins saved for exactly this origin
	Form    bool   // the document has a password field
	Filled  bool   // a saved login was filled
	Blocked bool   // the user chose "Never" for this site
}

// Autofill limits.
const (
	afMaxFields    = 300 // fields examined per form
	afMaxRows      = 8   // dropdown rows
	afMinFieldSize = 8.0 // CSS px: smaller fields count as hidden
	afOfferWait    = 8 * time.Second
	afIdentTTL     = 5 * time.Minute
)

// field kinds
const (
	afNone = iota
	afUsername
	afPassword // current or new: decided per form
	afOTP
	afAddress
)

// afDoc is the autofill state of one document.
type afDoc struct {
	cand   *afCandidate
	filled bool
	form   bool // a password field was seen
	// typed holds, per text field, the value the user's own edits (and
	// the browser's fills) produced; afTyped. Candidates are built from
	// it, never from values script wrote.
	typed map[*dom.Node]afTypedValue
}

// afTypedValue is the value a field got from the user. tainted: script
// changed the field between two user edits, so the user did not type
// what it holds (until the user empties it and types again).
type afTypedValue struct {
	v       string
	tainted bool
}

// afMaxTyped bounds the typed map of a document.
const afMaxTyped = 512

// afTyped records a trusted user edit of field n from before to after
// (edit.go, editundo.go), called before the input event is dispatched so
// that the page's handlers cannot change what is recorded.
func (ds *docState) afTyped(n *dom.Node, before, after string) {
	if ds.afOrigin() == "" {
		return
	}
	a := ds.afState()
	if a.typed == nil {
		a.typed = map[*dom.Node]afTypedValue{}
	}
	prev, ok := a.typed[n]
	if !ok && len(a.typed) >= afMaxTyped {
		return
	}
	switch {
	case before == "":
		prev = afTypedValue{v: after} // typed from scratch
	case ok && !prev.tainted && prev.v == before:
		prev.v = after
	default:
		prev = afTypedValue{v: after, tainted: true}
	}
	a.typed[n] = prev
}

// afUserValue returns the value the user typed into n (or the browser
// filled); ok is false when script wrote (part of) it.
func (ds *docState) afUserValue(n *dom.Node) (string, bool) {
	if n == nil || ds.af == nil {
		return "", false
	}
	tv, ok := ds.af.typed[n]
	if !ok || tv.tainted {
		return "", false
	}
	return tv.v, true
}

// afCandidate is a provisional login built from what the user typed.
type afCandidate struct {
	form        *dom.Node // form owner (nil: formless fields)
	pw          *dom.Node
	user        *dom.Node
	username    string
	password    string
	current     string // current password of a change-password form
	newPassword bool
	generated   bool
}

// afPage is the page-wide autofill state.
type afPage struct {
	pending  *afPending
	ident    afIdent // identifier typed in a username-first sign-in step
	lastSent PasswordState
	sentOnce bool
}

type afPending struct {
	offer PasswordOffer
	gen   uint64 // document the login was submitted from
	at    time.Time
}

type afIdent struct {
	origin, value string
	at            time.Time
}

func (ds *docState) afState() *afDoc {
	if ds.af == nil {
		ds.af = &afDoc{}
	}
	return ds.af
}

// afOrigin returns the vault origin of ds, or "" if the document may not
// use saved passwords.
func (ds *docState) afOrigin() string {
	if ds == nil || ds.unloaded || ds.parent != nil || ds.p.cfg.Vault == nil || ds.viewSource {
		return ""
	}
	if ds.pdf != nil {
		return "" // the PDF viewer's document-password prompt is not a sign-in form
	}
	if ds.org.IsOpaque() || ds.org.IsFile() {
		return ""
	}
	s := ds.org.Scheme()
	if s != "http" && s != "https" {
		return ""
	}
	o, ok := vault.NormalizeOrigin(ds.org.Serialize())
	if !ok {
		return ""
	}
	return o
}

// afSaveEnabled reports whether saving passwords is enabled (settings).
func (p *Page) afSaveEnabled() bool {
	if p.cfg.Profile != nil && !p.cfg.Profile.Prefs().Get().OfferSavePasswords {
		return false
	}
	st, _ := p.cfg.Vault.State()
	return st != vault.StateDisabled && st != vault.StateBroken
}

func (p *Page) afAddressesEnabled() bool {
	return p.cfg.Profile == nil || p.cfg.Profile.Prefs().Get().AutofillAddresses
}

// --- field classification ---------------------------------------------

// autocompleteField returns the field name of an autocomplete attribute
// (HTML "autofill detail tokens": [section-*] [shipping|billing]
// [home|work|mobile|fax|pager] field [webauthn]), lower case; "" when
// absent or invalid, "off"/"on" as such.
func autocompleteField(n *dom.Node) string {
	v, ok := n.GetAttribute("autocomplete")
	if !ok || len(v) > 256 {
		return ""
	}
	toks := strings.Fields(strings.ToLower(v))
	if len(toks) == 0 || len(toks) > 6 {
		return ""
	}
	if toks[len(toks)-1] == "webauthn" {
		toks = toks[:len(toks)-1]
		if len(toks) == 0 {
			return ""
		}
	}
	return toks[len(toks)-1]
}

var afAddressTokens = map[string]bool{
	"name": true, "given-name": true, "additional-name": true, "family-name": true,
	"organization": true, "street-address": true, "address-line1": true, "address-line2": true,
	"address-line3": true, "address-level1": true, "address-level2": true, "postal-code": true,
	"country": true, "country-name": true, "email": true, "tel": true, "tel-national": true,
	"tel-country-code": true,
}

// afFillable reports whether n is an input/select autofill may consider.
func afFillable(n *dom.Node) bool {
	if n == nil || n.Type != dom.ElementNode {
		return false
	}
	if n.IsHTMLElement("select") {
		return true
	}
	if !n.IsHTMLElement("input") {
		return false
	}
	switch n.InputType() {
	case "text", "search", "url", "tel", "email", "password", "number", "":
		return true
	}
	return false
}

// afIsPassword reports whether n is a password field (type=password, or
// a text field marked current-/new-password: a "show password" toggle).
func afIsPassword(n *dom.Node) bool {
	if !n.IsHTMLElement("input") {
		return false
	}
	ac := autocompleteField(n)
	if ac == "one-time-code" {
		return false
	}
	if n.InputType() == "password" {
		return true
	}
	return (ac == "current-password" || ac == "new-password") && n.InputType() == "text"
}

// afHeuristicAddress guesses an address token from name/id/placeholder
// when the field has no autocomplete token.
func afHeuristicAddress(n *dom.Node) string {
	if n.IsHTMLElement("input") {
		switch n.InputType() {
		case "email":
			return "email"
		case "tel":
			return "tel"
		}
	}
	s := strings.ToLower(n.GetAttr("name") + " " + n.GetAttr("id") + " " + n.GetAttr("placeholder"))
	if len(s) > 300 {
		s = s[:300]
	}
	has := func(ws ...string) bool {
		for _, w := range ws {
			if strings.Contains(s, w) {
				return true
			}
		}
		return false
	}
	switch {
	case has("captcha", "search", "coupon", "promo", "otp", "code", "card", "cvc", "cvv", "user", "login", "pass"):
		if has("postcode", "postal_code", "zipcode", "post_code") {
			return "postal-code"
		}
		return ""
	case has("email", "e-mail", "courriel"):
		return "email"
	case has("phone", "tel", "mobile"):
		return "tel"
	case has("firstname", "first_name", "first-name", "fname", "given", "prenom", "prénom", "vorname"):
		return "given-name"
	case has("lastname", "last_name", "last-name", "lname", "surname", "family", "nom_famille", "nachname"):
		return "family-name"
	case has("fullname", "full_name", "full-name", "your-name", "yourname") || strings.TrimSpace(s) == "name name" || n.GetAttr("name") == "name":
		return "name"
	case has("company", "organization", "organisation", "societe"):
		return "organization"
	case has("address2", "address_2", "address-2", "addr2", "line2"):
		return "address-line2"
	case has("street", "address1", "address_1", "address-1", "addr1", "line1", "address", "adresse", "strasse"):
		return "address-line1"
	case has("zip", "postal", "postcode", "plz", "code_postal"):
		return "postal-code"
	case has("city", "town", "ville", "ort"):
		return "address-level2"
	case has("state", "province", "region", "county"):
		return "address-level1"
	case has("country", "pays", "land"):
		if n.IsHTMLElement("select") {
			return "country"
		}
		return "country-name"
	}
	return ""
}

// afFieldKind classifies n; token is the address token for afAddress.
func afFieldKind(n *dom.Node) (kind int, token string) {
	if !afFillable(n) {
		return afNone, ""
	}
	ac := autocompleteField(n)
	switch ac {
	case "one-time-code":
		return afOTP, ""
	case "username":
		return afUsername, ""
	case "current-password", "new-password":
		if afIsPassword(n) {
			return afPassword, ""
		}
	}
	if afIsPassword(n) {
		return afPassword, ""
	}
	if afAddressTokens[ac] {
		return afAddress, ac
	}
	if ac == "off" || strings.HasPrefix(ac, "cc-") {
		return afNone, ""
	}
	if t := afHeuristicAddress(n); t != "" {
		return afAddress, t
	}
	return afNone, ""
}

// afForm is the classified field set of a form (or of the document's
// formless fields).
type afForm struct {
	form      *dom.Node
	fields    []*dom.Node // fillable fields in tree order
	passwords []*dom.Node
	user      *dom.Node
	current   *dom.Node // current-password field
	newPw     *dom.Node // new-password field
	confirm   *dom.Node // confirmation of newPw
	addr      map[*dom.Node]string
	lines     int // address-lineN fields
}

// afFieldsOf returns the fillable fields of n's form, or the formless
// fields of the document.
func (ds *docState) afFieldsOf(n *dom.Node) (*dom.Node, []*dom.Node) {
	form := n.FormOwner()
	var out []*dom.Node
	if form != nil {
		for _, el := range form.FormElements() {
			if len(out) >= afMaxFields {
				break
			}
			if afFillable(el) {
				out = append(out, el)
			}
		}
		return form, out
	}
	seen := 0
	ds.doc.Walk(func(x *dom.Node) bool {
		seen++
		if seen > 20000 || len(out) >= afMaxFields {
			return false
		}
		if x.Type == dom.ElementNode && afFillable(x) && x.FormOwner() == nil {
			out = append(out, x)
		}
		return true
	})
	return nil, out
}

// afClassify classifies the form containing n.
func (ds *docState) afClassify(n *dom.Node) *afForm {
	form, fields := ds.afFieldsOf(n)
	f := &afForm{form: form, fields: fields, addr: map[*dom.Node]string{}}
	var explicitUser, lastText *dom.Node
	var userBeforePw *dom.Node
	for _, el := range fields {
		kind, tok := afFieldKind(el)
		switch kind {
		case afPassword:
			f.passwords = append(f.passwords, el)
			if userBeforePw == nil && len(f.passwords) == 1 {
				userBeforePw = lastText
			}
		case afUsername:
			explicitUser = el
		case afAddress:
			f.addr[el] = tok
			if strings.HasPrefix(tok, "address-line") {
				f.lines = max(f.lines, int(tok[len(tok)-1]-'0'))
			}
		}
		if kind != afPassword && kind != afOTP && el.IsHTMLElement("input") {
			switch el.InputType() {
			case "text", "email", "tel", "":
				lastText = el
			}
		}
	}
	if len(f.passwords) > 0 {
		switch {
		case explicitUser != nil:
			f.user = explicitUser
		case userBeforePw != nil:
			f.user = userBeforePw
		}
		if f.user != nil {
			delete(f.addr, f.user) // the username field is not an address field
		}
	}
	// password roles: autocomplete tokens first, then by count
	var unknown []*dom.Node
	for _, pw := range f.passwords {
		switch autocompleteField(pw) {
		case "current-password":
			if f.current == nil {
				f.current = pw
				continue
			}
		case "new-password":
			if f.newPw == nil {
				f.newPw = pw
				continue
			} else if f.confirm == nil {
				f.confirm = pw
				continue
			}
		}
		unknown = append(unknown, pw)
	}
	for _, pw := range unknown {
		switch {
		case f.newPw != nil && f.confirm == nil:
			f.confirm = pw
		case f.current == nil && f.newPw == nil && len(f.passwords) == 1:
			f.current = pw
		case f.current == nil && f.newPw == nil && len(f.passwords) == 2:
			// two password fields: new + confirmation (sign-up), unless
			// their values differ at submission (current + new)
			a, b := f.passwords[0], f.passwords[1]
			if a.Value() != "" && b.Value() != "" && a.Value() != b.Value() {
				f.current, f.newPw = a, b
			} else {
				f.newPw, f.confirm = a, b
			}
		case f.current == nil && f.newPw == nil:
			f.current = pw
		case f.newPw == nil:
			f.newPw = pw
		}
	}
	return f
}

// --- visibility ----------------------------------------------------------

// Visibility heuristics. A field counts as visible only if the user can
// see it and what a fill writes into it: laid out with a box of at least
// afMinFieldSize, visibility:visible, an accumulated opacity (opacity and
// filter: opacity() of it and its flat-tree ancestors) of at least
// afMinOpacity, legible text (not transparent, not tiny), no "visually
// hidden" clip, near the viewport (onScreen: inside it), and not covered:
// a hit test at its centre and at two other points of its visible part
// must land on the field (or its <label for>) at least twice. The hit
// test honours overflow clipping, clip, clip-path and stacking order, so
// fields clipped away, behind an opaque element or under z-index:-1 are
// hidden. (Elements with pointer-events:none on top of a field are not
// seen by the hit test; layout/TODO.md.)
const (
	afMinOpacity  = 0.5
	afMinFontSize = 6.0 // CSS px
	afMinTextA    = 26  // text colour alpha (of 255)
)

// afVisible reports whether n is visible enough to be filled (a companion
// field may lie up to one viewport outside the visible area: long forms).
func (ds *docState) afVisible(n *dom.Node) bool { return ds.afVisibleIn(n, false) }

// afVisibleIn is afVisible; onScreen requires the visible part of n to be
// inside the viewport (the field a dropdown opens for).
func (ds *docState) afVisibleIn(n *dom.Node, onScreen bool) bool {
	if n == nil || !n.IsConnected() || n.OwnerDocument != ds.doc {
		return false
	}
	t := ds.layoutTree()
	if t == nil {
		return false
	}
	bb, ok := t.BorderBox(n)
	if !ok || bb.W() < afMinFieldSize || bb.H() < afMinFieldSize {
		return false
	}
	if bb.Max.X <= 0 || bb.Max.Y <= 0 {
		return false
	}
	if w, h := t.DocumentSize(); bb.Min.X >= w || bb.Min.Y >= h {
		return false
	}
	vp := ds.viewport()
	view := geom.RectXYWH(ds.scrollX, ds.scrollY, vp.W, vp.H)
	vis := bb
	if onScreen {
		vis = bb.Intersect(view)
		if vis.W() < afMinFieldSize || vis.H() < afMinFieldSize {
			return false
		}
	} else if bb.Intersect(geom.RectXYWH(view.Min.X-vp.W, view.Min.Y-vp.H, 3*vp.W, 3*vp.H)).Empty() {
		return false // far below the fold or off to a side
	}
	st := ds.res.Style(n)
	if st == nil || st.Visibility != css.VisibilityVisible {
		return false
	}
	if !n.IsHTMLElement("select") {
		fill := st.WebkitTextFillColor
		if fill.Current {
			fill = st.Color
		}
		if st.FontSize < afMinFontSize || fill.A < afMinTextA {
			return false // text the user cannot read
		}
	}
	alpha := 1.0
	depth := 0
	for a := n; a != nil && depth < 256; a = afFlatParent(a) {
		depth++
		if a.Type != dom.ElementNode {
			continue
		}
		s := ds.res.Style(a)
		if s == nil {
			continue
		}
		alpha *= s.Opacity
		for _, f := range s.Filter {
			if f.Kind == css.FilterOpacity {
				alpha *= max(0, min(f.Amount, 1))
			}
		}
		if alpha < afMinOpacity {
			return false
		}
		// the "visually hidden" patterns: clip: rect(...) on an
		// absolutely positioned box, or a tiny ancestor that clips
		// its overflow
		if !s.Clip.Auto && (s.Position == css.PositionAbsolute || s.Position == css.PositionFixed) {
			return false
		}
		if a != n && (s.OverflowX != css.OverflowVisible || s.OverflowY != css.OverflowVisible) {
			if ab, ok := t.BorderBox(a); ok && (ab.W() < afMinFieldSize || ab.H() < afMinFieldSize) {
				return false
			}
		}
	}
	return ds.afUncovered(t, n, vis)
}

func afFlatParent(n *dom.Node) *dom.Node {
	if p := n.FlatTreeParent(); p != nil {
		return p
	}
	return n.ShadowIncludingParent()
}

// afUncovered hit-tests three points across the middle of r (document
// coordinates): at least two must land on n.
func (ds *docState) afUncovered(t *layout.Tree, n *dom.Node, r geom.Rect) bool {
	y := (r.Min.Y + r.Max.Y) / 2
	hits := 0
	for _, f := range [3]float64{0.5, 0.2, 0.8} {
		h, _ := t.HitTest(r.Min.X+r.W()*f, y)
		if afHitIsField(h, n) {
			hits++
		}
	}
	return hits >= 2
}

// afHitIsField reports whether hit-test result h is field n: n itself,
// a node of its (UA) shadow tree, or a <label for> of n lying on it (a
// floating label).
func afHitIsField(h, n *dom.Node) bool {
	if h == nil {
		return false
	}
	if n.IsShadowIncludingInclusiveAncestorOf(h) {
		return true
	}
	id := n.GetAttr("id")
	if id == "" {
		return false
	}
	for a, i := h, 0; a != nil && i < 4; a, i = a.Parent, i+1 {
		if a.IsHTMLElement("label") {
			return a.GetAttr("for") == id && afTreeRoot(a) == afTreeRoot(n)
		}
	}
	return false
}

func afTreeRoot(n *dom.Node) *dom.Node {
	for i := 0; n.Parent != nil && i < 4096; i++ {
		n = n.Parent
	}
	return n
}

// afWritable reports whether a fill may write n.
func (ds *docState) afWritable(n *dom.Node) bool {
	if n == nil || n.IsDisabled() || !n.IsHTMLElement("select") && n.IsReadOnly() {
		return false // (IsReadOnly is true for every select)
	}
	return ds.afVisible(n)
}

// --- saving ---------------------------------------------------------------

// afEdited is called after every trusted user edit of a text field
// (edit.go). It updates the provisional login and the open dropdown.
func (ds *docState) afEdited(n *dom.Node) {
	origin := ds.afOrigin()
	if origin == "" {
		return
	}
	if pp := ds.in.popup; pp != nil && pp.af != nil && pp.sel == n {
		ds.afRefilter(n)
	}
	kind, _ := afFieldKind(n)
	if kind == afOTP || kind == afNone && !n.IsHTMLElement("input") {
		return
	}
	f := ds.afClassify(n)
	a := ds.afState()
	if len(f.passwords) == 0 {
		// a username-first sign-in step: remember the identifier
		if kind == afUsername || n.InputType() == "email" || afLooksLikeUser(n) {
			if v, ok := ds.afUserValue(n); ok && v != "" && len(v) <= vault.MaxUsernameLen {
				ds.p.af.ident = afIdent{origin: origin, value: v, at: time.Now()}
			}
		}
		return
	}
	a.form = true
	isPw := false
	for _, pw := range f.passwords {
		if pw == n {
			isPw = true
		}
	}
	c := a.cand
	if c == nil || c.form != f.form {
		if !isPw {
			// typing a username alone does not make a candidate
			// until a password is typed; keep its value via the form
			if a.cand == nil {
				return
			}
		}
		c = &afCandidate{form: f.form}
		a.cand = c
	}
	pwField := f.current
	if f.newPw != nil {
		pwField = f.newPw
		c.newPassword = true
		if f.current != nil {
			c.current, _ = ds.afUserValue(f.current)
		}
	} else {
		c.newPassword = false
	}
	if pwField == nil {
		return
	}
	if isPw && n != pwField && n != f.confirm && n != f.current {
		return
	}
	c.pw = pwField
	// only what the user typed (or the browser filled) forms a candidate:
	// the page's input handler ran before this and may have rewritten
	// the fields (a page-chosen password must never become an offer)
	if v, ok := ds.afUserValue(pwField); !ok {
		c.password = ""
	} else if len(v) <= vault.MaxPasswordLen {
		if v != c.password {
			c.generated = false
		}
		c.password = v
	}
	c.user = f.user
	if f.user != nil {
		v, ok := ds.afUserValue(f.user)
		if !ok {
			v = f.user.Value() // a user name the site filled in itself
		}
		if len(v) <= vault.MaxUsernameLen {
			c.username = v
		}
	}
}

func afLooksLikeUser(n *dom.Node) bool {
	s := strings.ToLower(n.GetAttr("name") + " " + n.GetAttr("id"))
	return strings.Contains(s, "user") || strings.Contains(s, "login") || strings.Contains(s, "email") || strings.Contains(s, "identifier")
}

// afPageNavigated is called when the document submits a form or starts a
// script navigation: a typed login is submitted.
func (ds *docState) afPageNavigated() {
	if ds.af == nil || ds.af.cand == nil || ds.parent != nil {
		return
	}
	ds.afSubmit(true)
}

// afSPASubmitted is called for pushState: single-page sign-ins change the
// URL after a successful XHR.
func (ds *docState) afSPASubmitted() {
	if ds.af == nil || ds.af.cand == nil || ds.parent != nil {
		return
	}
	ds.afSubmit(false)
}

// afNodeRemoved is called when root leaves the document (input.go): the
// removal of the password field the user typed into counts as a
// submission (single-page apps replace the form after signing in).
func (ds *docState) afNodeRemoved(root *dom.Node) {
	if ds.af == nil || ds.af.cand == nil || ds.parent != nil {
		return
	}
	c := ds.af.cand
	if c.pw == nil || !root.IsInclusiveAncestorOf(c.pw) {
		return
	}
	if c.password == "" {
		ds.af.cand = nil
		return
	}
	gen := ds.gen
	ds.post("autofill", func() {
		// a re-render that put an equivalent field back is not a
		// submission
		if ds.unloaded || ds.gen != gen || ds.af == nil || ds.af.cand != c {
			return
		}
		if ds.afHasPasswordValue(c.password) {
			return
		}
		ds.afSubmit(false)
	})
}

func (ds *docState) afHasPasswordValue(v string) bool {
	found := false
	n := 0
	ds.doc.Walk(func(x *dom.Node) bool {
		n++
		if found || n > 20000 {
			return false
		}
		if x.Type == dom.ElementNode && afIsPassword(x) && x.Value() == v && ds.afVisible(x) {
			found = true
		}
		return true
	})
	return found
}

// afSubmit turns the provisional login into an offer.
func (ds *docState) afSubmit(waitForLoad bool) {
	c := ds.af.cand
	ds.af.cand = nil
	origin := ds.afOrigin()
	if c == nil || origin == "" || c.password == "" || !ds.p.afSaveEnabled() {
		return
	}
	v := ds.p.cfg.Vault
	user := c.username
	if user == "" && c.user == nil {
		// username-first sign-in: the identifier typed on the previous
		// step of the same origin
		if id := ds.p.af.ident; id.origin == origin && time.Since(id.at) < afIdentTTL {
			user = id.value
		}
	}
	offer := PasswordOffer{Origin: origin, Username: user, Password: c.password, Generated: c.generated}
	kind, old := v.Classify(origin, user, c.password)
	if c.newPassword && c.current != "" {
		// change-password form: update the login with the current password
		for _, m := range v.Matches(origin) {
			if m.Kind == vault.MatchExact && m.Password == c.current {
				if m.Password != c.password {
					kind, old = vault.OfferUpdate, m.Login
				} else {
					kind = vault.OfferNone
				}
				if user == "" {
					offer.Username = m.Username
				}
				break
			}
		}
	}
	switch kind {
	case vault.OfferNone:
		return
	case vault.OfferUpdate:
		offer.Update = true
		offer.OldUsername = old.Username
		if offer.Username == "" {
			offer.Username = old.Username
		}
	}
	if !waitForLoad {
		ds.p.afEmit(offer)
		return
	}
	p := ds.p
	pend := &afPending{offer: offer, gen: ds.gen, at: time.Now()}
	p.af.pending = pend
	time.AfterFunc(afOfferWait, func() {
		p.post("autofill", func() {
			if p.af.pending == pend {
				// no new document loaded (a 204, a download, a slow
				// server): offer anyway while the same origin is shown
				p.af.pending = nil
				if p.cur != nil && p.cur.afOrigin() == pend.offer.Origin {
					p.afEmit(pend.offer)
				}
			}
		})
	})
}

func (p *Page) afEmit(o PasswordOffer) {
	if p.cfg.OnPasswordOffer != nil {
		p.cfg.OnPasswordOffer(o)
	}
}

// afLoaded runs when a top-level document fired load: deliver a pending
// offer unless the sign-in apparently failed, and report the key-icon
// state.
func (ds *docState) afLoaded() {
	if ds.parent != nil || !ds.current() {
		return
	}
	p := ds.p
	if pend := p.af.pending; pend != nil && pend.gen != ds.gen {
		p.af.pending = nil
		if !ds.afFailedSignIn(pend.offer.Origin) {
			p.afEmit(pend.offer)
		}
	}
	ds.afScanForm()
	p.afNotifyState()
}

// afFailedSignIn reports whether the page after a submission looks like
// the sign-in form again: same origin, a visible empty password field.
func (ds *docState) afFailedSignIn(origin string) bool {
	if ds.afOrigin() != origin {
		return false
	}
	failed := false
	n := 0
	ds.doc.Walk(func(x *dom.Node) bool {
		n++
		if failed || n > 20000 {
			return false
		}
		if x.Type == dom.ElementNode && afIsPassword(x) && x.Value() == "" && ds.afVisible(x) {
			failed = true
		}
		return true
	})
	return failed
}

// afScanForm notes whether the document has a password field.
func (ds *docState) afScanForm() {
	if ds.afOrigin() == "" {
		return
	}
	found := false
	n := 0
	ds.doc.Walk(func(x *dom.Node) bool {
		n++
		if found || n > 20000 {
			return false
		}
		if x.Type == dom.ElementNode && afIsPassword(x) {
			found = true
		}
		return true
	})
	if found {
		ds.afState().form = true
	}
}

// afNotifyState reports the key-icon state of the current document
// (deduplicated).
func (p *Page) afNotifyState() {
	if p.cfg.OnPasswordState == nil {
		return
	}
	var st PasswordState
	if ds := p.cur; ds != nil {
		if o := ds.afOrigin(); o != "" {
			st.Origin = o
			v := p.cfg.Vault
			st.Saved = v.CountFor(o)
			st.Blocked = v.IsNever(o)
			if ds.af != nil {
				st.Form, st.Filled = ds.af.form, ds.af.filled
			}
		}
	}
	if p.af.sentOnce && st == p.af.lastSent {
		return
	}
	p.af.sentOnce, p.af.lastSent = true, st
	p.cfg.OnPasswordState(st)
}

// RefreshPasswordState re-sends the key-icon state after the vault
// changed (goroutine-safe).
func (p *Page) RefreshPasswordState() {
	p.post("autofill", func() {
		p.af.sentOnce = false
		p.afNotifyState()
	})
}

// --- suggestion dropdown --------------------------------------------------

// dropdown row kinds
const (
	afRowLogin = iota
	afRowAddress
	afRowGenerate
	afRowUnlock
	afRowManage
)

type afRow struct {
	kind  int
	label string
	sub   string
	id    string // login or address ID
	pw    string // generated password
	psl   bool
}

// afMenu is the autofill dropdown (an open selectPopup with af set).
type afMenu struct {
	field  *dom.Node
	gen    uint64 // document generation the menu was opened in
	origin string
	rows   []afRow
	sel    int // rows before this index are suggestions; others actions
	// shown: when the dropdown was first painted where it is now
	// (painted); zero until painted. Picks count from then.
	shown   time.Time
	painted geom.Rect
	// pressRow: the row a press in the dropdown began on (-1: none);
	// pressOK: that press came after the delay
	pressRow int
	pressOK  bool
}

// afMinChooseDelay: picks (click or Enter) within this time of the
// dropdown being painted at its current place are ignored (Chromium's
// guard against double-click, rapid-click and key-mashing attacks that
// make the user pick a login unknowingly).
var afMinChooseDelay = 500 * time.Millisecond

func (m *afMenu) early() bool { return m.shown.IsZero() || time.Since(m.shown) < afMinChooseDelay }

// afMouseDown opens the dropdown after a trusted press focused a field
// (input.go mouseDownDefault). The press must be on the field itself: a
// press elsewhere that moved focus to it (a delegatesFocus shadow host,
// a label) opens nothing, so the dropdown never appears under a pointer
// that is still held down somewhere else.
func (ds *docState) afMouseDown(f *dom.Node) {
	if f == nil || ds.doc.Focused() != f {
		return
	}
	t := ds.layoutTree()
	if t == nil {
		return
	}
	bb, ok := t.BorderBox(f)
	if !ok || !bb.Contains(geom.Pt(ds.in.mx+ds.scrollX, ds.in.my+ds.scrollY)) {
		return
	}
	if h, _ := t.HitTest(ds.in.mx+ds.scrollX, ds.in.my+ds.scrollY); !afHitIsField(h, f) {
		return
	}
	ds.afOpenMenu(f)
}

// afKeyOpen opens the dropdown on ArrowDown in a field (trusted key).
func (ds *docState) afKeyOpen(f *dom.Node) bool {
	if f == nil || ds.in.popup != nil {
		return false
	}
	return ds.afOpenMenu(f)
}

func (ds *docState) afOpenMenu(f *dom.Node) bool {
	origin := ds.afOrigin()
	if origin == "" || !afFillable(f) || f.IsHTMLElement("select") || !ds.afWritable(f) || !ds.afVisibleIn(f, true) {
		return false
	}
	if !ds.in.winFocused || ds.p.hidden {
		return false
	}
	rows := ds.afRows(f, origin)
	if len(rows) == 0 {
		return false
	}
	t := ds.layoutTree()
	if t == nil {
		return false
	}
	bb, ok := t.BorderBox(f)
	if !ok {
		return false
	}
	m := &afMenu{field: f, gen: ds.gen, origin: origin, rows: rows, pressRow: -1}
	pp := &selectPopup{sel: f, af: m}
	if !ds.afLayoutMenu(pp, bb) {
		return false // it would not be entirely on screen
	}
	ds.in.popup = pp
	ds.p.dirty = true
	return true
}

// afRows builds the dropdown rows for field f.
func (ds *docState) afRows(f *dom.Node, origin string) []afRow {
	v := ds.p.cfg.Vault
	kind, tok := afFieldKind(f)
	fm := ds.afClassify(f)
	rows := ds.pkRows(pkWantsWebAuthn(f)) // passkey.go: conditional mediation
	isUser := f == fm.user
	isCurrent := f == fm.current
	isNew := f == fm.newPw || f == fm.confirm
	st, _ := v.State()
	switch {
	case isNew:
		if st == vault.StateDisabled || st == vault.StateBroken || !ds.p.afSaveEnabled() {
			return rows // passkey rows (conditional mediation) still apply
		}
		pw := vault.GeneratePassword(vault.GenerateOptions{
			Rules:     f.GetAttr("passwordrules"),
			MinLength: atoiSafe(f.GetAttr("minlength")),
			MaxLength: atoiSafe(f.GetAttr("maxlength")),
		})
		rows = append(rows, afRow{kind: afRowGenerate, label: "Use a strong password", sub: pw, pw: pw})
	case isUser || isCurrent:
		if st == vault.StateLocked {
			if v.HasPrimaryPassword() {
				rows = append(rows, afRow{kind: afRowUnlock, label: "Saved passwords are locked", sub: "Unlock with your primary password…"})
			}
			return rows
		}
		prefix := ""
		if isUser {
			prefix = strings.ToLower(ds.afPrefix(f))
		}
		for _, m := range v.Matches(origin) {
			if len(rows) >= afMaxRows {
				break
			}
			if prefix != "" && !strings.HasPrefix(strings.ToLower(m.Username), prefix) {
				continue
			}
			label := m.Username
			if label == "" {
				label = "(no username)"
			}
			sub := "••••••••"
			if m.Kind != vault.MatchExact {
				sub = vault.HostOf(m.Origin)
				if m.Kind == vault.MatchUpgrade {
					sub = m.Origin
				}
			}
			rows = append(rows, afRow{kind: afRowLogin, label: label, sub: sub, id: m.ID, psl: m.Kind != vault.MatchExact})
		}
		if len(rows) > 0 {
			rows = append(rows, afRow{kind: afRowManage, label: "Manage passwords…"})
		}
	case kind == afAddress:
		if !ds.p.afAddressesEnabled() || autocompleteField(f) == "off" || st != vault.StateOpen {
			return rows // passkey rows (an "email webauthn" field) still apply
		}
		prefix := strings.ToLower(ds.afPrefix(f))
		for _, a := range v.Addresses() {
			if len(rows) >= afMaxRows {
				break
			}
			val := a.Value(tok, max(fm.lines, 1))
			if val == "" {
				continue
			}
			if prefix != "" && !strings.HasPrefix(strings.ToLower(val), prefix) {
				continue
			}
			rows = append(rows, afRow{kind: afRowAddress, label: firstLineOf(val), sub: a.Label(), id: a.ID})
		}
		if len(rows) > 0 {
			rows = append(rows, afRow{kind: afRowManage, label: "Manage addresses…", id: "addresses"})
		}
	}
	return rows
}

// afPrefix is the text the rows are filtered by: what the user typed into
// f, never a value script wrote (the rows, whose presence a page can
// sense, would answer "does a saved user name start with ..." for any
// prefix the page chose).
func (ds *docState) afPrefix(f *dom.Node) string {
	if v, ok := ds.afUserValue(f); ok && v == f.Value() {
		return v
	}
	return ""
}

func firstLineOf(s string) string {
	l, _, _ := strings.Cut(s, "\n")
	return l
}

func (ds *docState) afRefilter(f *dom.Node) {
	pp := ds.in.popup
	origin := ds.afOrigin()
	rows := ds.afRows(f, origin)
	if len(rows) == 0 || origin != pp.af.origin {
		ds.in.popup = nil
		ds.p.dirty = true
		return
	}
	pp.af.rows = rows
	ok := false
	if t := ds.layoutTree(); t != nil {
		if bb, has := t.BorderBox(f); has {
			ok = ds.afLayoutMenu(pp, bb)
		}
	}
	if !ok {
		ds.in.popup = nil
	}
	ds.p.dirty = true
}

const afRowH = 36.0

// afLayoutMenu places the dropdown under field box bb (document
// coordinates), or above it when there is no room below. The dropdown
// must lie entirely inside the viewport: false (and nothing laid out)
// when it cannot, so no row is ever picked from a dropdown the user
// cannot see in full.
func (ds *docState) afLayoutMenu(pp *selectPopup, bb geom.Rect) bool {
	face := ds.p.fonts.Match([]string{"sans-serif"}, 400, text.StyleNormal, 100)
	w := max(bb.W(), 240)
	for _, r := range pp.af.rows {
		lw := text.Measure(face, 13, afClip(r.label), text.ShapeOptions{})
		sw := text.Measure(face, 12, afClip(r.sub), text.ShapeOptions{})
		w = max(w, max(lw, sw)+28)
	}
	vp := ds.viewport()
	w = min(w, vp.W, 480)
	rows := len(pp.af.rows)
	h := float64(rows)*afRowH + 2
	x := bb.Min.X - ds.scrollX
	y := bb.Max.Y - ds.scrollY + 2
	if y+h > vp.H {
		y = bb.Min.Y - ds.scrollY - h - 2
	}
	if y < 0 || y+h > vp.H || w > vp.W || !(w > 0) {
		return false
	}
	if x+w > vp.W {
		x = vp.W - w
	}
	x = max(x, 0)
	pp.rect = geom.RectXYWH(x, y, w, h)
	pp.rowH = afRowH
	pp.rows = rows
	pp.first = 0
	pp.hi = -1 // nothing highlighted until the pointer or a key moves
	return true
}

// afValidateMenu re-checks the open dropdown before a frame is painted
// (render.go) and before a pick: it closes when its field lost focus,
// left the document, became hidden, covered or moved off screen, or
// when the dropdown no longer fits entirely in the viewport; it follows
// the field when it moved (the pick delay starts again: afPaint). False
// if the dropdown was closed.
func (ds *docState) afValidateMenu() bool {
	pp := ds.in.popup
	if pp == nil || pp.af == nil {
		return true
	}
	m := pp.af
	ok := ds.gen == m.gen && m.field.IsConnected() && m.field.OwnerDocument == ds.doc &&
		ds.doc.Focused() == m.field && ds.in.winFocused && !ds.p.hidden && ds.afOrigin() == m.origin
	if ok {
		ok = ds.afVisibleIn(m.field, true)
	}
	if ok {
		ok = false
		if t := ds.layoutTree(); t != nil {
			if bb, has := t.BorderBox(m.field); has {
				hi, first := pp.hi, pp.first
				ok = ds.afLayoutMenu(pp, bb)
				pp.hi, pp.first = hi, first
			}
		}
	}
	if !ok && ds.in.popup == pp {
		ds.in.popup = nil
		ds.p.dirty = true
	}
	return ok
}

// afCanPick reports whether a row of the open dropdown may be picked now
// (a click or Enter): the dropdown is valid where it was painted and has
// been visible there for afMinChooseDelay.
func (ds *docState) afCanPick(pp *selectPopup) bool {
	m := pp.af
	if !ds.afValidateMenu() {
		return false
	}
	return pp.rect == m.painted && !m.early()
}

// afClip bounds displayed strings.
func afClip(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r >= 0x202a && r <= 0x202e || r >= 0x2066 && r <= 0x2069 {
			return -1
		}
		return r
	}, s)
	if utf8.RuneCountInString(s) > 60 {
		r := []rune(s)
		s = string(r[:59]) + "…"
	}
	return s
}

func (ds *docState) afPaint(c *gfx.Canvas, pp *selectPopup) {
	r := pp.rect
	if m := pp.af; m.shown.IsZero() || m.painted != r {
		m.painted, m.shown = r, time.Now() // (re)starts the pick delay
	}
	pal := afPalette(ds.p.prefersDarkScheme()) // follows the browser theme
	c.SetShadow(gfx.Shadow{OffsetY: 2, Blur: 8, Color: pal.shadow})
	c.FillRect(r, pal.bg)
	c.SetShadow(gfx.Shadow{})
	c.StrokeRect(r.Inset(0.5, 0.5, 0.5, 0.5), gfx.StrokeStyle{Width: 1}, pal.border)
	face := ds.p.fonts.Match([]string{"sans-serif"}, 400, text.StyleNormal, 100)
	bold := ds.p.fonts.Match([]string{"sans-serif"}, 600, text.StyleNormal, 100)
	c.Save()
	c.ClipRect(r)
	for i, row := range pp.af.rows {
		y := r.Min.Y + 1 + float64(i)*afRowH
		if i == pp.hi {
			c.FillRect(geom.RectXYWH(r.Min.X+1, y, r.W()-2, afRowH), pal.hi)
		}
		if row.kind == afRowManage || row.kind == afRowUnlock && i > 0 {
			c.FillRect(geom.RectXYWH(r.Min.X+1, y, r.W()-2, 1), pal.sep)
		}
		x := r.Min.X + 12
		// key glyph for logins / generation
		switch row.kind {
		case afRowLogin, afRowGenerate, afRowUnlock, afRowPasskey:
			afKeyIcon(c, x+6, y+afRowH/2, pal.icon)
			x += 22
		}
		if row.sub == "" {
			drawString(c, face, 13, afClip(row.label), x, y+afRowH/2+4.5, pal.text)
			continue
		}
		f := face
		if row.kind == afRowGenerate {
			f = bold
		}
		drawString(c, f, 13, afClip(row.label), x, y+15, pal.text)
		sub := pal.sub
		if row.psl {
			sub = pal.link
		}
		drawString(c, face, 12, afClip(row.sub), x, y+30, sub)
	}
	c.Restore()
}

// afColors is the dropdown's palette.
type afColors struct {
	bg, border, shadow, hi, sep, text, sub, link, icon gfx.Solid
}

// afPalette returns the dropdown colours for the browser's light or dark
// theme (Chromium's autofill popup follows the browser theme, not the
// page).
func afPalette(dark bool) afColors {
	if dark {
		return afColors{
			bg: gfx.SolidRGBA(41, 42, 45, 255), border: gfx.SolidRGBA(95, 99, 104, 255), shadow: gfx.SolidRGBA(0, 0, 0, 140),
			hi: gfx.SolidRGBA(60, 64, 67, 255), sep: gfx.SolidRGBA(72, 75, 79, 255),
			text: gfx.SolidRGBA(232, 234, 237, 255), sub: gfx.SolidRGBA(154, 160, 166, 255),
			link: gfx.SolidRGBA(138, 180, 248, 255), icon: gfx.SolidRGBA(154, 160, 166, 255),
		}
	}
	return afColors{
		bg: gfx.SolidRGBA(255, 255, 255, 255), border: gfx.SolidRGBA(190, 190, 190, 255), shadow: gfx.SolidRGBA(0, 0, 0, 70),
		hi: gfx.SolidRGBA(232, 240, 254, 255), sep: gfx.SolidRGBA(225, 225, 225, 255),
		text: gfx.SolidRGBA(32, 33, 36, 255), sub: gfx.SolidRGBA(95, 99, 104, 255),
		link: gfx.SolidRGBA(26, 115, 232, 255), icon: gfx.SolidRGBA(95, 99, 104, 255),
	}
}

// afKeyIcon draws a small key centred at (cx, cy).
func afKeyIcon(c *gfx.Canvas, cx, cy float64, col gfx.Paint) {
	var ring gfx.Path
	ring.Arc(cx-3, cy, 3.2, 0, 6.2832, false)
	c.Stroke(&ring, gfx.StrokeStyle{Width: 1.6}, col)
	c.FillRect(geom.RectXYWH(cx, cy-0.8, 7, 1.6), col)
	c.FillRect(geom.RectXYWH(cx+4.5, cy, 1.6, 3), col)
	c.FillRect(geom.RectXYWH(cx+2, cy, 1.6, 2.2), col)
}

// afChoose runs the action of dropdown row i (a trusted click or Enter).
func (ds *docState) afChoose(i int) {
	pp := ds.in.popup
	if pp == nil || pp.af == nil || i < 0 || i >= len(pp.af.rows) {
		return
	}
	m := pp.af
	row := m.rows[i]
	ds.in.popup = nil
	ds.p.dirty = true
	// the menu belongs to this document and field: re-check everything
	if ds.gen != m.gen || ds.afOrigin() != m.origin || !m.field.IsConnected() || m.field.OwnerDocument != ds.doc {
		return
	}
	v := ds.p.cfg.Vault
	switch row.kind {
	case afRowManage:
		page := "about:passwords"
		if row.id == "addresses" {
			page = "about:addresses"
		}
		if ds.p.cfg.OnOpenInternal != nil {
			ds.p.cfg.OnOpenInternal(page)
		}
	case afRowUnlock:
		if ds.p.cfg.OnOpenInternal != nil {
			ds.p.cfg.OnOpenInternal("about:passwords")
		}
	case afRowLogin:
		ds.afFillLogin(m, row.id)
	case afRowGenerate:
		ds.afFillGenerated(m, row.pw)
	case afRowPasskey:
		ds.pkChoose(row.id) // passkey.go
	case afRowAddress:
		a, ok := v.Address(row.id)
		if !ok {
			return
		}
		ds.afFillAddress(m.field, a)
		v.MarkAddressUsed(a.ID)
	}
}

func (ds *docState) afFillLogin(m *afMenu, id string) {
	v := ds.p.cfg.Vault
	var login *vault.Match
	for _, x := range v.Matches(m.origin) {
		if x.ID == id {
			x := x
			login = &x
			break
		}
	}
	if login == nil || !ds.afWritable(m.field) {
		return
	}
	fm := ds.afClassify(m.field)
	pwField := fm.current
	if pwField == nil && len(fm.passwords) == 1 {
		pwField = fm.passwords[0]
	}
	filled := false
	if fm.user != nil && ds.afWritable(fm.user) {
		ds.afSetValue(fm.user, login.Username)
		filled = true
	}
	if pwField != nil && ds.afWritable(pwField) {
		ds.afSetValue(pwField, login.Password)
		filled = true
	}
	if !filled {
		return
	}
	a := ds.afState()
	a.filled = true
	a.cand = nil
	v.MarkUsed(login.ID)
	ds.p.afNotifyState()
}

func (ds *docState) afFillGenerated(m *afMenu, pw string) {
	if pw == "" || !ds.afWritable(m.field) {
		return
	}
	fm := ds.afClassify(m.field)
	targets := []*dom.Node{fm.newPw, fm.confirm}
	n := 0
	for _, t := range targets {
		if t != nil && ds.afWritable(t) {
			ds.afSetValue(t, pw)
			n++
		}
	}
	if n == 0 {
		return
	}
	a := ds.afState()
	user := ""
	if fm.user != nil {
		if v, ok := ds.afUserValue(fm.user); ok {
			user = v
		} else {
			user = fm.user.Value()
		}
	}
	a.cand = &afCandidate{form: fm.form, pw: fm.newPw, user: fm.user, username: user, password: pw, newPassword: true, generated: true}
	if fm.current != nil {
		a.cand.current = fm.current.Value()
	}
	// Chromium presaves generated passwords so a failed or abandoned
	// sign-up cannot lose them; the submission later updates the entry
	// (or offers nothing when it is unchanged).
	// Presaving only ever adds a login: when one with this user name
	// exists (the name may be script-set), it is kept and the submission
	// offers "Update password?" instead (Chromium presaves under an empty
	// user name then; the vault keys logins by user name, so nothing is
	// presaved here).
	if ds.p.afSaveEnabled() && !ds.p.cfg.Vault.IsNever(m.origin) && !afHasLogin(ds.p.cfg.Vault, m.origin, user) {
		ds.p.afPresave(m.origin, user, pw)
	}
}

// afHasLogin reports whether the vault holds a login for exactly origin
// and user.
func afHasLogin(v *vault.Vault, origin, user string) bool {
	for _, m := range v.Matches(origin) {
		if m.Kind == vault.MatchExact && m.Username == user {
			return true
		}
	}
	return false
}

// afPresave stores a generated password. The vault may have to ask the
// OS keyring (which can show an unlock prompt or not answer at all), so
// it runs off the page loop.
func (p *Page) afPresave(origin, user, pw string) {
	v := p.cfg.Vault
	go func() {
		if v.SaveLogin(origin, user, pw, true) == nil {
			p.RefreshPasswordState()
		}
	}()
}

func (ds *docState) afFillAddress(field *dom.Node, a vault.Address) {
	fm := ds.afClassify(field)
	for _, el := range fm.fields {
		tok, ok := fm.addr[el]
		if !ok || !ds.afWritable(el) {
			continue
		}
		if el != field && el.Value() != "" && !el.IsHTMLElement("select") {
			continue // never overwrite what the user typed elsewhere
		}
		val := a.Value(tok, max(fm.lines, 1))
		if val == "" {
			continue
		}
		if el.IsHTMLElement("select") {
			ds.afSelectOption(el, tok, val, a)
			continue
		}
		if ml := atoiSafe(el.GetAttr("maxlength")); ml > 0 && utf8.RuneCountInString(val) > ml {
			val = string([]rune(val)[:ml])
		}
		ds.afSetValue(el, val)
	}
}

func (ds *docState) afSelectOption(sel *dom.Node, tok, val string, a vault.Address) {
	for i, o := range sel.Options() {
		if i > 2000 {
			return
		}
		if o.IsDisabled() {
			continue
		}
		ov, ot := o.Value(), strings.TrimSpace(o.OptionText())
		match := strings.EqualFold(ov, val) || strings.EqualFold(ot, val)
		if !match && (tok == "country" || tok == "country-name") {
			match = vault.CountryMatches(a.Country, ov) || vault.CountryMatches(a.Country, ot)
		}
		if match {
			ds.setSelectIndex(sel, i)
			return
		}
	}
}

// afSetValue writes a filled value and fires input and change, as a
// user edit would.
func (ds *docState) afSetValue(n *dom.Node, v string) {
	a := ds.afState()
	if a.typed == nil {
		a.typed = map[*dom.Node]afTypedValue{}
	}
	if _, ok := a.typed[n]; ok || len(a.typed) < afMaxTyped {
		a.typed[n] = afTypedValue{v: v}
	}
	if n.Value() == v {
		return
	}
	_ = n.SetValue(v)
	if ds.in.editNode == n {
		ds.syncEdit(n)
		l := len([]rune(n.Value()))
		ds.in.caret, ds.in.anchor = l, l
		ds.in.editValue = n.Value()
	}
	ds.p.dirty = true
	ie := dom.NewEvent("input", true, false)
	ie.Interface = "InputEvent"
	ie.Composed = true
	ie.Detail = &InputDetail{InputType: "insertReplacementText"}
	ds.dispatch(n, ie)
	if !ds.current() || !n.IsConnected() {
		return
	}
	ds.dispatch(n, dom.NewEvent("change", true, false))
}
