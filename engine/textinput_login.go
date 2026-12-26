package engine

import (
	"slices"
	"sync/atomic"

	"browser/dom"
	"browser/platform"
)

// Sign-in fields and the system's password managers (iOS AutoFill, and
// through it 1Password, Bitwarden and others). The focused field is
// described with its part in the sign-in form (platform.LoginHint); the
// system shows its own picker, and the login the user picks arrives as
// typed text for the focused field and as a LoginFillEvent for the
// form's other field.
//
// The rules are those of the browser's own password manager
// (autofill.go): top-level http(s) documents only, nothing without the
// user's pick, and the other field is written only when the user can see
// it (afWritable). The event must name the focus it was picked for, so a
// page that navigated or moved the focus meanwhile gets nothing. Typed
// text names the focus too, but goes to whichever field of the same
// document has it by now (loginTextFits).

// loginSeq numbers the hints of all pages: a login picked for one tab
// never matches another.
var loginSeq atomic.Uint32

// textInputDocs numbers the documents of all pages (TextInputState.Doc).
var textInputDocs atomic.Uint64

// loginTextDoc is what a document remembers for typed text.
type loginTextDoc struct {
	id   uint64    // TextInputState.Doc, once asked for
	seqs [8]uint32 // the last hints of its fields, a ring
	n    int
}

// textInputDoc is the document's TextInputState.Doc.
func (ds *docState) textInputDoc() uint64 {
	if ds.loginText.id == 0 {
		ds.loginText.id = textInputDocs.Add(1)
	}
	return ds.loginText.id
}

func (ds *docState) newLoginSeq() uint32 {
	seq := loginSeq.Add(1)
	lt := &ds.loginText
	lt.seqs[lt.n] = seq
	lt.n = (lt.n + 1) % len(lt.seqs)
	return seq
}

// loginTextFits reports whether text typed for the sign-in field of the
// hint seq may go to the focused editable: only in the document of that
// field. The two differ when the user tapped the next field while the page
// was busy: the keyboard still names the last field it was told about.
func (p *Page) loginTextFits(seq uint32) bool {
	kd := p.keyTarget()
	if seq == 0 || kd == nil || !kd.current() || !slices.Contains(kd.loginText.seqs[:], seq) {
		return false
	}
	f := kd.doc.Focused()
	return f != nil && f.IsConnected() && (isTextControl(f) || f.IsContentEditable())
}

// loginHint describes the newly focused text field f.
func (ds *docState) loginHint(f *dom.Node) platform.LoginHint {
	var h platform.LoginHint
	origin := ds.afOrigin()
	if !isTextControl(f) || ds.p.cfg.OnTextInputState == nil {
		return h
	}
	kind, _ := afFieldKind(f)
	if origin == "" {
		if kind == afPassword { // no logins offered, but typed text is still bound to it
			h.Seq = ds.newLoginSeq()
		}
		return h
	}
	if kind == afOTP {
		return h
	}
	fm := ds.afClassify(f)
	var other *dom.Node
	switch {
	case kind == afPassword:
		h.Field = platform.LoginPassword
		if f == loginPassword(fm) {
			other = fm.user
		}
	case f == fm.user || kind == afUsername:
		h.Field = platform.LoginUsername
		if f == fm.user {
			other = loginPassword(fm)
		}
	default:
		return h
	}
	h.Origin = origin
	h.Pair = other != nil && ds.afWritable(other)
	h.Seq = ds.newLoginSeq()
	return h
}

// loginPassword is the field for the current password of a sign-in form
// (nil for a sign-up form).
func loginPassword(fm *afForm) *dom.Node {
	if fm.current == nil && len(fm.passwords) == 1 && autocompleteField(fm.passwords[0]) != "new-password" {
		return fm.passwords[0]
	}
	return fm.current
}

// loginCurrent reports whether the sign-in field described by the hint
// seq still has the focus, in the same document.
func (p *Page) loginCurrent(seq uint32) bool {
	st := &p.plat.ti
	kd := p.keyTarget()
	return seq != 0 && seq == st.login.Seq && kd != nil && kd == st.nodeDS && kd.current() &&
		kd.doc.Focused() == st.node && kd.afOrigin() == st.login.Origin
}

// handleLoginFill writes the part of a picked login that belongs to the
// field next to the focused one.
func (p *Page) handleLoginFill(e platform.LoginFillEvent) {
	st := &p.plat.ti
	if !st.login.Pair || !p.loginCurrent(e.Seq) {
		return
	}
	kd := st.nodeDS
	fm := kd.afClassify(st.node)
	n := fm.user
	if e.Field == platform.LoginPassword {
		n = loginPassword(fm)
	}
	if n == nil || n == st.node || !kd.afWritable(n) {
		return
	}
	// the login is in the user's password manager already: do not offer to
	// save it here as well (as after the browser's own fill)
	a := kd.afState()
	a.filled, a.cand = true, nil
	kd.afSetValue(n, e.Value)
	p.afNotifyState()
}
