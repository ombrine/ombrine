package engine

// Passkeys: the engine side of Web Authentication (webapi.PasskeyHost).
// The protocol is in package webauthn, the store is profile/vault
// (passkey.go there), the prompt is drawn by the UI (ui/passkey.go,
// through Config.OnPasskeyRequest), the passkey manager is about:passkeys
// (internalpages_passkeys.go).
//
// Rules (WebAuthn Level 3 client steps, Chromium's behaviour where the
// spec leaves room):
//   - Callers: current documents with a tuple origin in a secure context
//     chain, never internal pages, view-source or PDF viewers. The origin
//     must be https (http only on localhost) with a domain host
//     (SecurityError otherwise); the RP ID is the effective domain or a
//     registrable suffix of it, checked against the Public Suffix List
//     (webauthn.ResolveRPID).
//   - Frames: a document not same-origin with all its ancestors needs the
//     publickey-credentials-create / -get Permissions Policy feature
//     (allow= on every cross-origin frame); create there also needs and
//     consumes transient activation. Its client data says crossOrigin and
//     carries the topOrigin.
//   - One modal ceremony per page, in a visible tab. Nothing happens
//     without the UI: every create and every modal get shows a
//     tab-modal prompt (user presence), and user verification asks for
//     the primary password, the only verifier the browser has (the
//     vault's PBKDF2 check). Without a primary password the authenticator
//     cannot verify: isUserVerifyingPlatformAuthenticatorAvailable is
//     false, "required" fails and "preferred" signs with UV=0.
//   - Results never tell a page whether a credential exists before the
//     user acts: "no passkey", "already registered" and "verification not
//     available" are notices the user dismisses, and the page then gets
//     the same NotAllowedError (InvalidStateError for an excluded
//     credential, as the spec requires after consent).
//   - Conditional mediation (get with mediation "conditional") waits
//     without a timeout; the passkeys of the RP ID appear in the
//     autofill dropdown of fields whose autocomplete has the "webauthn"
//     token (autofill.go rows; the dropdown's own guards apply: trusted
//     press, the 500 ms pick delay, visibility checks). Picking one signs
//     (after the primary password when user verification is wanted and
//     possible).
//   - Credentials: discoverable, ES256 or EdDSA, "none" attestation,
//     counter 0, BE=1 (profile backups can copy them) and BS=0. A ceremony
//     ends on its timeout, an abort, the document going away, the page
//     closing or the user's answer; the prompt closes with it.

import (
	"bytes"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"weak"

	"browser/profile/vault"
	"browser/webapi"
	"browser/webauthn"
)

// PasskeyKind is the kind of a passkey prompt.
type PasskeyKind int

// Passkey prompt kinds.
const (
	// PasskeyCreate: "Create a passkey for UserName on RPID?"
	PasskeyCreate PasskeyKind = iota + 1
	// PasskeyGet: "Sign in to RPID with a passkey": Accounts to choose
	// from (one: a confirmation).
	PasskeyGet
	// PasskeyUnlock: the vault is locked by its primary password; the
	// password opens it before the passkeys are known (and verifies the
	// user).
	PasskeyUnlock
	// PasskeyNotice: information only (Message), dismissed with OK.
	PasskeyNotice
	// PasskeyPrimary: the password manager asks for the primary password
	// (unlock, show or export passwords, change the primary password;
	// vaultprompt.go). Title, OKLabel and Message say what for; Origin is
	// the internal page.
	PasskeyPrimary
)

// PasskeyAccount is a passkey offered in a PasskeyGet prompt.
type PasskeyAccount struct {
	ID     string // vault ID, returned in PasskeyDecision.Account
	Name   string // user name (or the user's label)
	Detail string // display name, last use
}

// PasskeyRequest is a passkey prompt for the UI (Config.OnPasskeyRequest).
// Names come from the page: the UI shows them as untrusted text.
type PasskeyRequest struct {
	Kind        PasskeyKind
	RPID        string // the site, ASCII (punycode)
	Origin      string // the calling document's origin
	UserName    string // PasskeyCreate
	DisplayName string
	Accounts    []PasskeyAccount // PasskeyGet
	// Password: the prompt asks for the primary password and calls
	// CheckPassword with it (off the UI goroutine: it is slow) until it
	// succeeds, the user cancels, or it fails with ErrPasskeyAttempts.
	Password      bool
	CheckPassword func(pw string) error
	Message       string // PasskeyNotice, PasskeyPrimary
	Title         string // PasskeyPrimary: the prompt's title
	OKLabel       string // PasskeyPrimary: the confirm button
	// Cancel is closed when the ceremony ends without the prompt
	// (timeout, abort, the document went away): close the prompt.
	Cancel <-chan struct{}
}

// PasskeyDecision is the user's answer to a PasskeyRequest.
type PasskeyDecision struct {
	OK      bool
	Account string // PasskeyGet: the chosen PasskeyAccount.ID
}

// ErrPasskeyAttempts is returned by CheckPassword after too many wrong
// primary passwords in one ceremony.
var ErrPasskeyAttempts = webauthn.Errorf("NotAllowedError", "Too many wrong primary passwords.")

// passkey limits
const (
	pkMaxPasswordTries = 5
	pkMaxAccounts      = 64 // accounts listed in one prompt
	pkMaxCond          = 32 // conditional requests kept per page
	pkWatchEvery       = 400 * time.Millisecond
)

// afRowPasskey is the autofill dropdown row of a passkey (autofill.go).
const afRowPasskey = 100

// pagePasskey is a page's WebAuthn state (loop goroutine).
type pagePasskey struct {
	cur   *pkCeremony           // the modal ceremony
	cond  map[*docState]*pkCond // pending conditional gets
	vp    *vaultPrompt          // primary-password prompt of about:passwords (vaultprompt.go)
	grant *vaultPrompt          // its finished result, for the next about:passwords load
}

// pkCond is a pending conditional get.
type pkCond struct {
	ds   *docState
	opts webauthn.RequestOptions
	rp   pkRP
	done func(webauthn.GetResult, *webauthn.Error)
	ce   *pkCeremony // the ceremony a pick started
}

// pkRP is a validated caller.
type pkRP struct {
	rpID        string
	origin      string
	crossOrigin bool
	topOrigin   string
}

// pkCeremony is one modal ceremony.
type pkCeremony struct {
	p      *Page
	ds     *docState
	rp     pkRP
	create *webauthn.CreationOptions
	get    *webauthn.RequestOptions
	alg    int64
	doneC  func(webauthn.CreateResult, *webauthn.Error)
	doneG  func(webauthn.GetResult, *webauthn.Error)

	cancel    chan struct{} // closed when the ceremony ends
	over      bool
	timer     *time.Timer
	uvWanted  bool
	confirmed bool   // the user confirmed (create prompt, account choice, autofill pick)
	account   string // chosen passkey (get)
	busy      bool   // key generation or signing running
	notice    *webauthn.Error
	verified  atomic.Bool  // the primary password was checked in this ceremony
	tries     atomic.Int32 // CheckPassword calls
	closeOnce sync.Once    // closes cancel (finish, or the page closing)
	ended     atomic.Bool  // finish ran (read by the key generation goroutine)
}

// ---------------------------------------------------------------------------
// webapi.PasskeyHost

// PasskeyAvailability implements webapi.PasskeyHost.
func (h webHost) PasskeyAvailability() (uvpa, conditional bool) {
	p := h.ds.p
	v := p.cfg.Vault
	if v == nil || p.cfg.OnPasskeyRequest == nil {
		return false, false
	}
	st, _ := v.State()
	if st == vault.StateDisabled || st == vault.StateBroken {
		return false, false
	}
	return v.HasPrimaryPassword(), true
}

// PasskeyCreate implements webapi.PasskeyHost.
func (h webHost) PasskeyCreate(opts webauthn.CreationOptions, done func(webauthn.CreateResult, *webauthn.Error)) func() {
	ds := h.ds
	fail := func(e *webauthn.Error) func() { done(webauthn.CreateResult{}, e); return nil }
	rp, e := ds.pkCaller(opts.RP.ID, opts.RP.IDSet, featPKCreate, true)
	if e != nil {
		return fail(e)
	}
	alg, ok := webauthn.ChooseAlg(opts.PubKeyCredParams)
	if !ok {
		return fail(webauthn.Errorf("NotSupportedError", "The specified `pubKeyCredParams` are not supported."))
	}
	ce, e := ds.pkNewCeremony(rp)
	if e != nil {
		return fail(e)
	}
	ce.create, ce.alg, ce.doneC = &opts, alg, done
	ce.uvWanted = webauthn.UserVerificationWanted(opts.Selection.UserVerification)
	v := ds.p.cfg.Vault
	switch {
	case opts.Selection.Attachment == "cross-platform":
		ce.noticeThen("This site asks for a security key. USB and phone security keys are not supported yet.", nil)
	case opts.Selection.UserVerification == "required" && v != nil && !v.HasPrimaryPassword():
		ce.noticeThen(pkNoUVText, nil)
	default:
		ce.step()
	}
	ce.start(opts.Timeout, opts.TimeoutSet)
	return ce.abort
}

// PasskeyGet implements webapi.PasskeyHost.
func (h webHost) PasskeyGet(opts webauthn.RequestOptions, conditional bool, done func(webauthn.GetResult, *webauthn.Error)) func() {
	ds := h.ds
	fail := func(e *webauthn.Error) func() { done(webauthn.GetResult{}, e); return nil }
	rp, e := ds.pkCaller(opts.RPID, opts.RPIDSet, featPKGet, false)
	if e != nil {
		return fail(e)
	}
	p := ds.p
	if conditional {
		if len(opts.AllowCredentials) > 0 {
			// as Chromium: conditional mediation lists discoverable
			// credentials only
			return fail(webauthn.Errorf("NotAllowedError", webauthn.MsgNotAllowed))
		}
		if p.cfg.Vault == nil || p.cfg.OnPasskeyRequest == nil {
			// no autofill UI: the request just never completes, as in
			// browsers without passkeys
			return func() {}
		}
		if p.pk.cond == nil {
			p.pk.cond = map[*docState]*pkCond{}
		}
		for d := range p.pk.cond {
			if !d.current() || d.unloading {
				delete(p.pk.cond, d)
			}
		}
		if len(p.pk.cond) >= pkMaxCond {
			return fail(webauthn.Errorf("NotAllowedError", webauthn.MsgPending))
		}
		c := &pkCond{ds: ds, opts: opts, rp: rp, done: done}
		p.pk.cond[ds] = c
		return func() {
			if p.pk.cond[ds] == c {
				delete(p.pk.cond, ds)
			}
			if c.ce != nil {
				c.ce.abort()
			}
		}
	}
	ce, e := ds.pkNewCeremony(rp)
	if e != nil {
		return fail(e)
	}
	ce.get, ce.doneG = &opts, done
	ce.uvWanted = webauthn.UserVerificationWanted(opts.UserVerification)
	if v := p.cfg.Vault; opts.UserVerification == "required" && v != nil && !v.HasPrimaryPassword() {
		ce.noticeThen(pkNoUVText, nil)
	} else {
		ce.step()
	}
	ce.start(opts.Timeout, opts.TimeoutSet)
	return ce.abort
}

// PasskeySignal implements webapi.PasskeyHost.
func (h webHost) PasskeySignal(s webauthn.Signal) *webauthn.Error {
	ds := h.ds
	// signals need no Permissions Policy feature (Chromium allows them
	// in cross-origin frames without allow=)
	rp, e := ds.pkCaller(s.RPID, true, pkNoFeature, false)
	if e != nil {
		return e
	}
	v := ds.p.cfg.Vault
	if v == nil {
		return nil
	}
	if st, _ := v.State(); st != vault.StateOpen {
		return nil
	}
	ctr := ds.p.pkContainer()
	pkSignals.run(func() { // vault writes stay off the loop, in call order
		switch s.Kind {
		case "unknown":
			v.HideUnknownPasskey(ctr, rp.rpID, s.CredentialID)
		case "accepted":
			v.SyncAcceptedPasskeys(ctr, rp.rpID, s.UserID, s.Accepted)
		case "user":
			v.UpdatePasskeyUser(ctr, rp.rpID, s.UserID, s.Name, s.DisplayName)
		}
	})
	return nil
}

// pkNoFeature: pkCaller checks no Permissions Policy feature.
const pkNoFeature = numPermFeatures

// pkSignals applies signal writes one at a time in call order (one
// worker for the process; a full queue drops the signal: they are
// advisory and never reported to the page).
var pkSignals signalQueue

type signalQueue struct {
	once sync.Once
	q    chan func()
}

func (s *signalQueue) run(fn func()) {
	s.once.Do(func() {
		s.q = make(chan func(), 256)
		go func() {
			for f := range s.q {
				f()
			}
		}()
	})
	select {
	case s.q <- fn:
	default:
	}
}

// pkContainer is the container of the page's tabs ("" for ordinary
// tabs): passkeys are partitioned by it.
func (p *Page) pkContainer() string {
	if p.cfg.Profile == nil {
		return ""
	}
	return p.cfg.Profile.ContainerID()
}

const pkNoUVText = "This site requires you to verify your identity, and the browser can only do that with a primary password. Set one on about:passwords to use passkeys here."

// pkCaller checks the calling document and returns its RP ID.
func (ds *docState) pkCaller(rpID string, rpSet bool, feat permFeature, create bool) (pkRP, *webauthn.Error) {
	notAllowed := webauthn.Errorf("NotAllowedError", webauthn.MsgNotAllowed)
	if ds == nil || !ds.current() || ds.unloading || ds.ipage != nil || ds.viewSource || ds.pdf != nil {
		return pkRP{}, notAllowed
	}
	if ds.org.IsOpaque() || !ds.secureContextChain() {
		return pkRP{}, webauthn.Errorf("NotAllowedError", "The origin of the document is not the same as its ancestors.")
	}
	eff, e := webauthn.CallerDomain(ds.org.Scheme(), ds.org.Host())
	if e != nil {
		return pkRP{}, e
	}
	id, e := webauthn.ResolveRPID(eff, rpID, rpSet)
	if e != nil {
		return pkRP{}, e
	}
	rp := pkRP{rpID: id, origin: ds.org.Serialize()}
	for d, i := ds.parent, 0; d != nil && i <= maxPPDepth; d, i = d.parent, i+1 {
		if !d.org.SameOrigin(ds.org) {
			rp.crossOrigin = true
		}
	}
	// the Permissions Policy applies to every document (a top-level
	// Permissions-Policy header, allow= on a same-origin frame), not only
	// cross-origin frames
	if feat != pkNoFeature && !ds.featureEnabled(feat) {
		return pkRP{}, webauthn.Errorf("NotAllowedError", "The 'publickey-credentials-"+map[bool]string{true: "create", false: "get"}[create]+"' feature is not enabled in this document. Permissions Policy may be used to delegate Web Authentication capabilities to cross-origin child frames.")
	}
	if rp.crossOrigin {
		if create && !ds.consumeActivation() {
			return pkRP{}, webauthn.Errorf("NotAllowedError", "A user activation is required to create a credential in a cross-origin iframe.")
		}
		rp.topOrigin = ds.top().org.Serialize()
	}
	return rp, nil
}

// pkNewCeremony starts a modal ceremony for ds.
func (ds *docState) pkNewCeremony(rp pkRP) (*pkCeremony, *webauthn.Error) {
	p := ds.p
	if p.cfg.OnPasskeyRequest == nil {
		return nil, webauthn.Errorf("NotAllowedError", webauthn.MsgNotAllowed)
	}
	if p.pk.cur != nil {
		return nil, webauthn.Errorf("NotAllowedError", webauthn.MsgPending)
	}
	if p.hidden {
		return nil, webauthn.Errorf("NotAllowedError", "The document is not focused.")
	}
	ce := &pkCeremony{p: p, ds: ds, rp: rp, cancel: make(chan struct{})}
	p.pk.cur = ce
	return ce, nil
}

// start arms the timeout and the watch for the document going away.
func (ce *pkCeremony) start(ms uint32, set bool) {
	if ce.over {
		return
	}
	p := ce.p
	d := time.Duration(webauthn.ClampTimeout(ms, set)) * time.Millisecond
	// (a weak reference: the timeout may be minutes away, and a stopped
	// timer stays in the runtime's timer heap until then)
	wce := weak.Make(ce)
	ce.timer = time.AfterFunc(d, func() {
		if ce := wce.Value(); ce != nil {
			ce.post(func() { ce.finish(webauthn.Errorf("NotAllowedError", webauthn.MsgNotAllowed), nil, nil) })
		}
	})
	go func() {
		t := time.NewTicker(pkWatchEvery)
		defer t.Stop()
		for {
			select {
			case <-ce.cancel:
				return
			case <-p.quit:
				// the page closed: no task runs any more; withdraw the
				// prompt and stop the timer from here
				ce.closeOnce.Do(func() { close(ce.cancel) })
				if ce.timer != nil {
					ce.timer.Stop()
				}
				return
			case <-t.C:
				p.post("passkey", func() {
					if !ce.over && (!ce.ds.current() || ce.ds.unloading) {
						ce.end()
					}
				})
			}
		}
	}()
}

// abort ends the ceremony without a result (the page's AbortSignal).
func (ce *pkCeremony) abort() { ce.end() }

// post runs fn as a task of the calling document, so the promise it
// settles has its microtasks run in that document (a frame's promise
// would otherwise wait for an unrelated task of the frame). When the
// document is gone the task is dropped; the watcher ends the ceremony.
func (ce *pkCeremony) post(fn func()) {
	if !ce.ds.post("passkey", fn) {
		ce.p.post("passkey", fn)
	}
}

// end ends the ceremony without calling done.
func (ce *pkCeremony) end() {
	if ce.over {
		return
	}
	ce.doneC, ce.doneG = nil, nil
	ce.finish(nil, nil, nil)
}

// finish ends the ceremony with an error or a result.
func (ce *pkCeremony) finish(e *webauthn.Error, cr *webauthn.CreateResult, gr *webauthn.GetResult) {
	if ce.over {
		return
	}
	ce.over = true
	ce.ended.Store(true)
	ce.closeOnce.Do(func() { close(ce.cancel) })
	if ce.timer != nil {
		ce.timer.Stop()
	}
	if ce.p.pk.cur == ce {
		ce.p.pk.cur = nil
	}
	switch {
	case ce.doneC != nil:
		if e == nil && cr == nil {
			e = webauthn.Errorf("NotAllowedError", webauthn.MsgNotAllowed)
		}
		if e != nil {
			ce.doneC(webauthn.CreateResult{}, e)
		} else {
			ce.doneC(*cr, nil)
		}
	case ce.doneG != nil:
		if e == nil && gr == nil {
			e = webauthn.Errorf("NotAllowedError", webauthn.MsgNotAllowed)
		}
		if e != nil {
			ce.doneG(webauthn.GetResult{}, e)
		} else {
			ce.doneG(*gr, nil)
		}
	}
	ce.doneC, ce.doneG = nil, nil
}

func (ce *pkCeremony) notAllowed() {
	ce.finish(webauthn.Errorf("NotAllowedError", webauthn.MsgNotAllowed), nil, nil)
}

// noticeThen shows msg; dismissing it fails the ceremony with e
// (NotAllowedError when nil).
func (ce *pkCeremony) noticeThen(msg string, e *webauthn.Error) {
	if e == nil {
		e = webauthn.Errorf("NotAllowedError", webauthn.MsgNotAllowed)
	}
	ce.notice = e
	ce.prompt(PasskeyRequest{Kind: PasskeyNotice, Message: msg})
}

// vaultNotice is the notice for a vault that cannot hold passkeys now
// ("" when it is open).
func (ce *pkCeremony) vaultNotice() string {
	v := ce.p.cfg.Vault
	if v == nil {
		return "Passkeys are not available in this window. Private windows never save them."
	}
	st, _ := v.State()
	switch st {
	case vault.StateOpen:
		return ""
	case vault.StateNeedsSetup:
		return "Passkeys are kept with your saved passwords. Choose how they are protected on about:passwords first."
	case vault.StateLocked:
		return "Your saved passwords and passkeys are locked: the system keyring is not available. See about:passwords."
	case vault.StateBroken:
		return "The saved password file is damaged, so passkeys cannot be used. See about:passwords."
	}
	return "Passkeys are not available in this window. Private windows never save them."
}

// needsUnlock reports whether the vault is locked by a primary password
// that has not been entered in this ceremony.
func (ce *pkCeremony) needsUnlock() bool {
	v := ce.p.cfg.Vault
	if v == nil || !v.HasPrimaryPassword() {
		return false
	}
	st, _ := v.State()
	return st == vault.StateLocked
}

// needUV reports whether the next prompt must verify the user.
func (ce *pkCeremony) needUV() bool {
	v := ce.p.cfg.Vault
	return ce.uvWanted && v != nil && v.HasPrimaryPassword() && !ce.verified.Load()
}

// step shows the next prompt or completes the ceremony.
func (ce *pkCeremony) step() {
	if ce.over || ce.busy {
		return
	}
	v := ce.p.cfg.Vault
	if ce.create != nil {
		if ce.needsUnlock() {
			// one prompt: confirms the creation and unlocks
			ce.prompt(PasskeyRequest{Kind: PasskeyCreate, UserName: webauthn.TruncateName(ce.create.User.Name), DisplayName: webauthn.TruncateName(ce.create.User.DisplayName), Password: true})
			return
		}
		if msg := ce.vaultNotice(); msg != "" {
			ce.noticeThen(msg, nil)
			return
		}
		for _, d := range ce.create.ExcludeCredentials {
			if d.Type == "public-key" && v.HasPasskey(ce.p.pkContainer(), ce.rp.rpID, d.ID) {
				ce.noticeThen("A passkey for this account on "+ce.rp.rpID+" is already saved in this browser.", webauthn.Errorf("InvalidStateError", webauthn.MsgExcluded))
				return
			}
		}
		if !ce.confirmed || ce.needUV() {
			ce.prompt(PasskeyRequest{Kind: PasskeyCreate, UserName: webauthn.TruncateName(ce.create.User.Name), DisplayName: webauthn.TruncateName(ce.create.User.DisplayName), Password: ce.needUV()})
			return
		}
		ce.doCreate()
		return
	}
	if ce.needsUnlock() {
		ce.prompt(PasskeyRequest{Kind: PasskeyUnlock, Password: true})
		return
	}
	if msg := ce.vaultNotice(); msg != "" {
		ce.noticeThen(msg, nil)
		return
	}
	keys := pkAllowed(v.PasskeysFor(ce.p.pkContainer(), ce.rp.rpID), ce.get.AllowCredentials)
	if len(keys) == 0 {
		ce.noticeThen("You don't have a passkey for "+ce.rp.rpID+" saved in this browser.", nil)
		return
	}
	if ce.confirmed && !pkHas(keys, ce.account) {
		ce.notAllowed()
		return
	}
	if !ce.confirmed || ce.needUV() {
		var accts []PasskeyAccount
		for _, k := range keys {
			if ce.confirmed && k.ID != ce.account {
				continue
			}
			if len(accts) >= pkMaxAccounts {
				break
			}
			accts = append(accts, PasskeyAccount{ID: k.ID, Name: k.Name(), Detail: pkDetail(k)})
		}
		ce.prompt(PasskeyRequest{Kind: PasskeyGet, Accounts: accts, Password: ce.needUV()})
		return
	}
	ce.doGet()
}

func pkDetail(k vault.Passkey) string {
	d := k.DisplayName
	if k.Label != "" && k.UserName != "" {
		d = k.UserName
	}
	return d
}

// pkAllowed filters keys by an allowCredentials list (empty: all).
func pkAllowed(keys []vault.Passkey, allow []webauthn.CredDescriptor) []vault.Passkey {
	if len(allow) == 0 {
		return keys
	}
	var out []vault.Passkey
	for _, k := range keys {
		for _, d := range allow {
			if d.Type == "public-key" && bytes.Equal(d.ID, k.CredentialID) {
				out = append(out, k)
				break
			}
		}
	}
	return out
}

func pkHas(keys []vault.Passkey, id string) bool {
	for _, k := range keys {
		if k.ID == id {
			return true
		}
	}
	return false
}

// prompt hands r to the UI.
func (ce *pkCeremony) prompt(r PasskeyRequest) {
	p := ce.p
	h := p.cfg.OnPasskeyRequest
	if h == nil {
		ce.notAllowed()
		return
	}
	r.RPID, r.Origin, r.Cancel = ce.rp.rpID, ce.rp.origin, ce.cancel
	if r.Password {
		r.CheckPassword = ce.checkPassword
	}
	var once sync.Once
	kind, password := r.Kind, r.Password
	h(r, func(d PasskeyDecision) {
		once.Do(func() {
			ce.post(func() { ce.decided(kind, password, d) })
		})
	})
}

// checkPassword verifies the primary password (unlocking a locked
// vault). Goroutine-safe; PBKDF2 makes it slow.
func (ce *pkCeremony) checkPassword(pw string) error {
	if ce.tries.Add(1) > pkMaxPasswordTries {
		return ErrPasskeyAttempts
	}
	v := ce.p.cfg.Vault
	if v == nil || !v.HasPrimaryPassword() {
		return vault.ErrWrongPassword
	}
	var err error
	if st, _ := v.State(); st == vault.StateLocked {
		err = v.Unlock(pw)
	}
	// always verify: Unlock accepts anything once another tab opened the
	// vault, CheckPrimaryPassword anything once the primary password is
	// gone; UV=1 needs a checked password
	if err == nil {
		err = v.VerifyPrimaryPassword(pw)
	}
	if err == nil {
		ce.verified.Store(true)
	}
	return err
}

// decided handles the user's answer to a prompt.
func (ce *pkCeremony) decided(kind PasskeyKind, password bool, d PasskeyDecision) {
	if ce.over {
		return
	}
	if kind == PasskeyNotice {
		// only an explicit OK passes the notice's error on (the
		// excluded credential's InvalidStateError); a dismissal is a
		// cancel, which must look like "no credential" (NotAllowedError)
		if !d.OK {
			ce.notAllowed()
			return
		}
		ce.finish(ce.notice, nil, nil)
		return
	}
	if !d.OK || !ce.ds.current() || password && !ce.verified.Load() {
		ce.notAllowed()
		return
	}
	switch kind {
	case PasskeyCreate:
		ce.confirmed = true
	case PasskeyGet:
		if ce.confirmed && d.Account != ce.account {
			ce.notAllowed()
			return
		}
		ce.confirmed, ce.account = true, d.Account
	}
	ce.step()
}

func (ce *pkCeremony) clientData(typ string, challenge []byte) []byte {
	return webauthn.ClientData{Type: typ, Challenge: challenge, Origin: ce.rp.origin, CrossOrigin: ce.rp.crossOrigin, TopOrigin: ce.rp.topOrigin}.JSON()
}

// doCreate generates, saves and registers the credential.
func (ce *pkCeremony) doCreate() {
	ce.busy = true
	p, v, opts := ce.p, ce.p.cfg.Vault, ce.create
	uv := ce.verified.Load()
	cdj := ce.clientData(webauthn.TypeCreate, opts.Challenge)
	rpID, alg, ctr := ce.rp.rpID, ce.alg, p.pkContainer()
	go func() {
		res, err := func() (webauthn.CreateResult, error) {
			c, err := webauthn.NewCredential(nil, alg, rpID, opts.User)
			if err != nil {
				return webauthn.CreateResult{}, err
			}
			r, err := webauthn.Register(c, cdj, uv)
			if err != nil {
				return webauthn.CreateResult{}, err
			}
			if ce.ended.Load() {
				// aborted or timed out meanwhile: the site never gets
				// the key, so it must not replace a working passkey
				return webauthn.CreateResult{}, vault.ErrNotFound
			}
			k, err := v.SavePasskey(vault.Passkey{
				CredentialID: c.ID, RPID: c.RPID, UserHandle: c.UserHandle,
				UserName: c.UserName, DisplayName: c.DisplayName, Alg: c.Alg, PrivateKey: c.PrivateKey,
				Container: ctr,
			})
			if err == nil && ce.ended.Load() {
				_ = v.DeletePasskey(k.ID) // aborted while saving
				return webauthn.CreateResult{}, vault.ErrNotFound
			}
			return r, err
		}()
		ce.post(func() {
			ce.busy = false
			if err != nil {
				ce.finish(webauthn.Errorf("NotAllowedError", "The passkey could not be saved."), nil, nil)
				return
			}
			if opts.Extensions.CredProps {
				rk := true
				res.CredProps = &rk
			}
			ce.finish(nil, &res, nil)
		})
	}()
}

// doGet signs with the chosen passkey.
func (ce *pkCeremony) doGet() {
	ce.busy = true
	p, v, opts := ce.p, ce.p.cfg.Vault, ce.get
	uv := ce.verified.Load()
	cdj := ce.clientData(webauthn.TypeGet, opts.Challenge)
	id, rpID, ctr := ce.account, ce.rp.rpID, p.pkContainer()
	go func() {
		res, err := func() (webauthn.GetResult, error) {
			k, ok := v.PasskeyKey(id)
			if !ok || k.RPID != rpID || k.Container != ctr || k.Hidden {
				return webauthn.GetResult{}, vault.ErrNotFound
			}
			c := webauthn.Credential{ID: k.CredentialID, RPID: k.RPID, UserHandle: k.UserHandle, Alg: k.Alg, PrivateKey: k.PrivateKey}
			r, err := webauthn.Assert(nil, c, cdj, uv)
			if err == nil {
				v.MarkPasskeyUsed(id)
			}
			return r, err
		}()
		ce.post(func() {
			ce.busy = false
			if err != nil {
				ce.notAllowed()
				return
			}
			if opts.Extensions.AppIDSet {
				f := false // credentials are never U2F AppID-scoped
				res.AppID = &f
			}
			ce.finish(nil, nil, &res)
		})
	}()
}

// ---------------------------------------------------------------------------
// conditional mediation (autofill rows)

// pkWantsWebAuthn reports whether field f's autocomplete attribute has
// the "webauthn" token.
func pkWantsWebAuthn(f interface{ GetAttr(string) string }) bool {
	t := strings.Fields(strings.ToLower(f.GetAttr("autocomplete")))
	return len(t) > 0 && t[len(t)-1] == "webauthn" // HTML: the last token
}

// pkRows returns the autofill rows for the passkeys of a pending
// conditional request of ds, for a field marked "webauthn".
func (ds *docState) pkRows(wantsWebAuthn bool) []afRow {
	p := ds.p
	c := p.pk.cond[ds]
	if !wantsWebAuthn || c == nil || c.ce != nil || p.pk.cur != nil || ds.parent != nil || p.cfg.Vault == nil {
		return nil
	}
	var rows []afRow
	for _, k := range pkAllowed(p.cfg.Vault.PasskeysFor(p.pkContainer(), c.rp.rpID), c.opts.AllowCredentials) {
		if len(rows) >= afMaxRows {
			break
		}
		rows = append(rows, afRow{kind: afRowPasskey, label: k.Name(), sub: "Passkey · " + c.rp.rpID, id: k.ID})
	}
	return rows
}

// pkChoose runs the pick of passkey id from the autofill dropdown.
func (ds *docState) pkChoose(id string) {
	p := ds.p
	c := p.pk.cond[ds]
	if c == nil || c.ce != nil || !ds.current() {
		return
	}
	ce, e := ds.pkNewCeremony(c.rp)
	if e != nil {
		return
	}
	delete(p.pk.cond, ds)
	opts := c.opts
	ce.get, ce.doneG = &opts, c.done
	ce.uvWanted = webauthn.UserVerificationWanted(opts.UserVerification)
	ce.confirmed, ce.account = true, id
	c.ce = ce
	if opts.UserVerification == "required" && !p.cfg.Vault.HasPrimaryPassword() {
		ce.noticeThen(pkNoUVText, nil)
	} else {
		ce.step()
	}
	ce.start(0, false)
}

var _ webapi.PasskeyHost = webHost{}
