package webapi

// Credential Management and Web Authentication Level 3 bindings:
// navigator.credentials (create, get, store, preventSilentAccess),
// Credential, PublicKeyCredential (with isUserVerifyingPlatformAuthenticatorAvailable,
// isConditionalMediationAvailable, getClientCapabilities,
// parseCreationOptionsFromJSON, parseRequestOptionsFromJSON, the signal
// methods and toJSON), AuthenticatorResponse,
// AuthenticatorAttestationResponse and AuthenticatorAssertionResponse.
//
// Exposure: secure contexts only, windows only (as in Chromium). This
// file converts the WebIDL dictionaries with Chromium's errors and turns
// results into objects; the host (PasskeyHost, the engine:
// engine/passkey.go) does everything that touches the origin, the frame
// tree, the user and the store: RP ID rules, Permissions Policy, the
// prompt and the platform authenticator. A host without PasskeyHost
// still exposes the interfaces, but every ceremony fails with
// NotAllowedError (no authenticator is never approval).

import (
	"errors"
	"strings"

	"browser/js"
	"browser/webauthn"
)

// PasskeyHost runs WebAuthn ceremonies for the calling document. All
// methods are called on the page loop; done callbacks must be called on
// the page loop, exactly once unless cancel was called first (then never).
type PasskeyHost interface {
	// PasskeyCreate runs navigator.credentials.create({publicKey}).
	PasskeyCreate(opts webauthn.CreationOptions, done func(webauthn.CreateResult, *webauthn.Error)) (cancel func())
	// PasskeyGet runs navigator.credentials.get({publicKey}); conditional
	// is mediation "conditional" (autofill UI: no timeout, no modal
	// prompt).
	PasskeyGet(opts webauthn.RequestOptions, conditional bool, done func(webauthn.GetResult, *webauthn.Error)) (cancel func())
	// PasskeyAvailability reports whether a user-verifying platform
	// authenticator is available and whether conditional mediation is.
	PasskeyAvailability() (uvpa, conditional bool)
	// PasskeySignal applies a signal method; errors are only for invalid
	// RP IDs (SecurityError).
	PasskeySignal(s webauthn.Signal) *webauthn.Error
}

// credHost returns the window's PasskeyHost, nil if none.
func (w *Window) credHost() PasskeyHost {
	h, _ := w.host.(PasskeyHost)
	return h
}

// pkCredential is the host of a PublicKeyCredential.
type pkCredential struct {
	id       string
	rawID    js.Value // [SameObject] ArrayBuffer
	response *js.Object
	create   *webauthn.CreateResult
	get      *webauthn.GetResult
}

// pkResponse is the host of an AuthenticatorAttestationResponse or
// AuthenticatorAssertionResponse.
type pkResponse struct {
	clientData js.Value // [SameObject] ArrayBuffers
	attObj     js.Value
	authData   js.Value
	signature  js.Value
	userHandle js.Value // ArrayBuffer or null
	create     *webauthn.CreateResult
	get        *webauthn.GetResult
}

// credState is a window's ceremony state (one at a time, as in Chromium).
type credState struct {
	pending     bool
	conditional func() // cancels the pending conditional get

	// AbortSignal hookup: one algorithm per signal (a page reusing a
	// long-lived signal for many calls must not grow its list), which
	// aborts the ceremony currently using that signal, if any
	hooked   map[*AbortSignal]bool
	abortSig *AbortSignal
	abortCur func()
}

// maxHookedSignals bounds credState.hooked; past it the set restarts (a
// signal may then get a second, equally guarded, algorithm).
const maxHookedSignals = 64

// watchSignal makes sig abort the current ceremony through abort.
func (st *credState) watchSignal(sig *AbortSignal, abort func()) {
	st.abortSig, st.abortCur = sig, abort
	if st.hooked[sig] {
		return
	}
	if st.hooked == nil || len(st.hooked) >= maxHookedSignals {
		st.hooked = map[*AbortSignal]bool{}
	}
	st.hooked[sig] = true
	sig.AddAlgorithm(func() {
		if st.abortSig == sig && st.abortCur != nil {
			st.abortCur()
		}
	})
}

func (w *Window) installCredentials() {
	if w.wk != nil || w.doc == nil || !w.secureContext() || w.classes["Credential"] != nil {
		return
	}
	nav := w.classes["Navigator"]
	if nav == nil {
		return
	}
	st := &credState{}

	cr := w.DefineClass("Credential", "", nil, 0)
	cr.Getter("id", func(c *Call) js.Value { return Str(HostAs[*pkCredential](c).id) })
	cr.Getter("type", func(c *Call) js.Value { return Str("public-key") })

	pk := w.DefineClass("PublicKeyCredential", "Credential", nil, 0)
	ph := func(c *Call) *pkCredential { return HostAs[*pkCredential](c) }
	pk.Getter("rawId", func(c *Call) js.Value { return ph(c).rawID })
	pk.Getter("response", func(c *Call) js.Value { return ph(c).response.Value() })
	pk.Getter("authenticatorAttachment", func(c *Call) js.Value { return Str("platform") })
	pk.Method("getClientExtensionResults", 0, func(c *Call) js.Value { return w.pkExtResults(ph(c)).Value() })
	pk.Method("toJSON", 0, func(c *Call) js.Value { return w.pkToJSON(ph(c)).Value() })
	w.credStatic(pk, "isUserVerifyingPlatformAuthenticatorAvailable", 0, func(c *Call) js.Value {
		uv := false
		if h := w.credHost(); h != nil {
			uv, _ = h.PasskeyAvailability()
		}
		return w.ResolvedPromise(Bool(uv))
	})
	w.credStatic(pk, "isConditionalMediationAvailable", 0, func(c *Call) js.Value {
		cond := false
		if h := w.credHost(); h != nil {
			_, cond = h.PasskeyAvailability()
		}
		return w.ResolvedPromise(Bool(cond))
	})
	w.credStatic(pk, "getClientCapabilities", 0, func(c *Call) js.Value {
		uv, cond := false, false
		if h := w.credHost(); h != nil {
			uv, cond = h.PasskeyAvailability()
		}
		// a record<DOMString, boolean>, keys sorted as Chromium returns them
		o := w.PlainObject(
			"conditionalCreate", false,
			"conditionalGet", cond,
			"extension:appid", false, // AppIDs are not validated against the origin (FIDO facets); the output is always false
			"extension:credProps", true,
			"hybridTransport", false,
			"passkeyPlatformAuthenticator", uv,
			"relatedOrigins", false,
			"signalAllAcceptedCredentials", true,
			"signalCurrentUserDetails", true,
			"signalUnknownCredential", true,
			"userVerifyingPlatformAuthenticator", uv,
		)
		return w.ResolvedPromise(o.Value())
	})
	pk.Static("parseCreationOptionsFromJSON", 1, func(c *Call) js.Value {
		c.Need(1)
		return w.parseCreationJSON(c, c.Arg(0)).Value()
	})
	pk.Static("parseRequestOptionsFromJSON", 1, func(c *Call) js.Value {
		c.Need(1)
		return w.parseRequestJSON(c, c.Arg(0)).Value()
	})
	w.credStatic(pk, "signalUnknownCredential", 1, func(c *Call) js.Value {
		return w.credSignal(c, "unknown")
	})
	w.credStatic(pk, "signalAllAcceptedCredentials", 1, func(c *Call) js.Value {
		return w.credSignal(c, "accepted")
	})
	w.credStatic(pk, "signalCurrentUserDetails", 1, func(c *Call) js.Value {
		return w.credSignal(c, "user")
	})

	ar := w.DefineClass("AuthenticatorResponse", "", nil, 0)
	rh := func(c *Call) *pkResponse { return HostAs[*pkResponse](c) }
	ar.Getter("clientDataJSON", func(c *Call) js.Value { return rh(c).clientData })
	aar := w.DefineClass("AuthenticatorAttestationResponse", "AuthenticatorResponse", nil, 0)
	att := func(c *Call) *pkResponse {
		r := rh(c)
		if r.create == nil {
			c.TypeError("Illegal invocation")
		}
		return r
	}
	asrt := func(c *Call) *pkResponse {
		r := rh(c)
		if r.get == nil {
			c.TypeError("Illegal invocation")
		}
		return r
	}
	aar.Getter("attestationObject", func(c *Call) js.Value { return att(c).attObj })
	aar.Method("getTransports", 0, func(c *Call) js.Value { return w.StrArray(att(c).create.Transports) })
	aar.Method("getAuthenticatorData", 0, func(c *Call) js.Value {
		v, _ := w.NewArrayBuffer(att(c).create.AuthenticatorData)
		return v
	})
	aar.Method("getPublicKey", 0, func(c *Call) js.Value {
		v, _ := w.NewArrayBuffer(att(c).create.PublicKey)
		return v
	})
	aar.Method("getPublicKeyAlgorithm", 0, func(c *Call) js.Value { return Num(float64(att(c).create.Alg)) })
	asr := w.DefineClass("AuthenticatorAssertionResponse", "AuthenticatorResponse", nil, 0)
	asr.Getter("authenticatorData", func(c *Call) js.Value { return asrt(c).authData })
	asr.Getter("signature", func(c *Call) js.Value { return asrt(c).signature })
	asr.Getter("userHandle", func(c *Call) js.Value { return asrt(c).userHandle })

	cc := w.DefineClass("CredentialsContainer", "", nil, 0)
	cc.PromiseMethod("create", 0, func(c *Call) js.Value { return w.credCreate(c, st) })
	cc.PromiseMethod("get", 0, func(c *Call) js.Value { return w.credGet(c, st) })
	cc.PromiseMethod("store", 1, func(c *Call) js.Value {
		if _, ok := ArgHost[*pkCredential](c, 0); ok {
			c.DOMError("NotSupportedError", "Store operation not permitted for PublicKey credentials.")
		}
		c.TypeError("Failed to execute 'store' on 'CredentialsContainer': parameter 1 is not of type 'Credential'.")
		return js.Undefined
	})
	cc.PromiseMethod("preventSilentAccess", 0, func(c *Call) js.Value { return w.ResolvedPromise(js.Undefined) })
	var container *js.Object
	nav.Getter("credentials", func(c *Call) js.Value {
		if container == nil {
			container = w.rt.NewHostObject(cc.JS, st)
		}
		return container.Value()
	})
}

// credStatic adds a static operation returning a promise: exceptions
// reject it (WebIDL).
func (w *Window) credStatic(cl *Class, name string, length int, fn Fn) {
	cl.Static(name, length, func(c *Call) (ret js.Value) {
		defer func() {
			if r := recover(); r != nil {
				ts, ok := r.(throwSignal)
				var ie *js.InterruptedError
				if !ok || errors.As(ts.err, &ie) {
					panic(r)
				}
				ret = w.RejectedPromise(ts.err)
			}
		}()
		return fn(c)
	})
}

// credErr converts a webauthn error to a Go error webapi throws.
func credErr(e *webauthn.Error) error {
	if e.Name == "TypeError" {
		return TypeErr("%s", e.Message)
	}
	return DOMErr(e.Name, e.Message)
}

// ---------------------------------------------------------------------------
// WebIDL dictionary conversion

// dictObj converts v to a dictionary object: nil for undefined or null,
// TypeError for other non-objects.
func dictObj(c *Call, v js.Value, prefix, dict string) *js.Object {
	if v.IsUndefined() || v.IsNull() {
		return nil
	}
	o := v.Object()
	if o == nil {
		c.TypeError("%sThe provided value is not of type '%s'.", prefix, dict)
	}
	return o
}

// member reads dictionary member key (undefined if o is nil).
func member(c *Call, o *js.Object, key string) js.Value {
	if o == nil {
		return js.Undefined
	}
	return c.Get(o, key)
}

// required reads a required member: TypeError when undefined.
func required(c *Call, o *js.Object, key, prefix, dict string) js.Value {
	v := member(c, o, key)
	if v.IsUndefined() {
		c.TypeError("%sFailed to read the '%s' property from '%s': Required member is undefined.", prefix, key, dict)
	}
	return v
}

// bufferArg converts a BufferSource member (copied).
// bufferArg copies a BufferSource member. At most max+1 bytes are
// copied: anything longer is rejected later by its length check, and a
// page passing one huge buffer many times must not make us copy it each
// time.
func bufferArg(c *Call, v js.Value, prefix, key, dict string, max int) []byte {
	b, ok := c.W.bufferSource(v)
	if !ok {
		c.TypeError("%sFailed to read the '%s' property from '%s': The provided value is not of type '(ArrayBuffer or ArrayBufferView)'.", prefix, key, dict)
	}
	return append([]byte{}, b[:min(len(b), max+1)]...)
}

func longArg(c *Call, v js.Value) int64 { return int64(toInt32(c.W.toNum(v))) }

func strSeq(c *Call, v js.Value, max int) []string {
	var out []string
	if v.IsUndefined() {
		return out
	}
	c.iterate(v, max, func(x js.Value) { out = append(out, c.W.toStr(x)) })
	return out
}

// descriptors converts sequence<PublicKeyCredentialDescriptor>.
func descriptors(c *Call, v js.Value, prefix string) []webauthn.CredDescriptor {
	var out []webauthn.CredDescriptor
	if v.IsUndefined() {
		return out
	}
	const dict = "PublicKeyCredentialDescriptor"
	c.iterate(v, webauthn.MaxDescriptors, func(x js.Value) {
		o := dictObj(c, x, prefix, dict)
		var d webauthn.CredDescriptor
		d.ID = bufferArg(c, required(c, o, "id", prefix, dict), prefix, "id", dict, webauthn.MaxCredentialIDLen)
		if t := member(c, o, "transports"); !t.IsUndefined() {
			d.Transports = strSeq(c, t, webauthn.MaxTransports)
		}
		d.Type = c.W.toStr(required(c, o, "type", prefix, dict))
		if len(d.ID) <= webauthn.MaxCredentialIDLen {
			out = append(out, d)
		}
	})
	return out
}

// extensions converts the extension inputs the browser understands.
func extensions(c *Call, v js.Value, prefix string) webauthn.Extensions {
	var e webauthn.Extensions
	o := dictObj(c, v, prefix, "AuthenticationExtensionsClientInputs")
	if o == nil {
		return e
	}
	if a := member(c, o, "appid"); !a.IsUndefined() {
		e.AppID, e.AppIDSet = c.W.toStr(a), true
	}
	if cp := member(c, o, "credProps"); !cp.IsUndefined() {
		e.CredProps = c.W.toBool(cp)
	}
	return e
}

// mediationArg converts CredentialMediationRequirement.
func mediationArg(c *Call, o *js.Object, prefix string) string {
	v := member(c, o, "mediation")
	if v.IsUndefined() {
		return "optional"
	}
	s := c.W.toStr(v)
	switch s {
	case "silent", "optional", "conditional", "required":
		return s
	}
	c.TypeError("%sFailed to read the 'mediation' property from 'CredentialRequestOptions': The provided value '%s' is not a valid enum value of type CredentialMediationRequirement.", prefix, s)
	return ""
}

func (w *Window) creationOptions(c *Call, v js.Value, prefix string) webauthn.CreationOptions {
	const dict = "PublicKeyCredentialCreationOptions"
	o := dictObj(c, v, prefix, dict)
	var opts webauthn.CreationOptions
	opts.Attestation = "none"
	if a := member(c, o, "attestation"); !a.IsUndefined() {
		opts.Attestation = w.toStr(a)
	}
	strSeq(c, member(c, o, "attestationFormats"), 16)
	if s := member(c, o, "authenticatorSelection"); !s.IsUndefined() {
		so := dictObj(c, s, prefix, "AuthenticatorSelectionCriteria")
		if a := member(c, so, "authenticatorAttachment"); !a.IsUndefined() {
			opts.Selection.Attachment = w.toStr(a)
		}
		opts.Selection.RequireResidentKey = w.toBool(member(c, so, "requireResidentKey"))
		if r := member(c, so, "residentKey"); !r.IsUndefined() {
			opts.Selection.ResidentKey = w.toStr(r)
		}
		if u := member(c, so, "userVerification"); !u.IsUndefined() {
			opts.Selection.UserVerification = w.toStr(u)
		}
	}
	if opts.Selection.UserVerification == "" {
		opts.Selection.UserVerification = "preferred"
	}
	opts.Challenge = bufferArg(c, required(c, o, "challenge", prefix, dict), prefix, "challenge", dict, webauthn.MaxChallengeLen)
	opts.ExcludeCredentials = descriptors(c, member(c, o, "excludeCredentials"), prefix)
	opts.Extensions = extensions(c, member(c, o, "extensions"), prefix)
	opts.Hints = strSeq(c, member(c, o, "hints"), webauthn.MaxHints)
	params := required(c, o, "pubKeyCredParams", prefix, dict)
	c.iterate(params, webauthn.MaxCredParams, func(x js.Value) {
		const pd = "PublicKeyCredentialParameters"
		po := dictObj(c, x, prefix, pd)
		alg := longArg(c, required(c, po, "alg", prefix, pd))
		typ := w.toStr(required(c, po, "type", prefix, pd))
		opts.PubKeyCredParams = append(opts.PubKeyCredParams, webauthn.CredParam{Type: typ, Alg: alg})
	})
	{
		const rd = "PublicKeyCredentialRpEntity"
		ro := dictObj(c, required(c, o, "rp", prefix, dict), prefix, rd)
		if id := member(c, ro, "id"); !id.IsUndefined() {
			opts.RP.ID, opts.RP.IDSet = w.toStr(id), true
		}
		opts.RP.Name = w.toStr(required(c, ro, "name", prefix, rd))
	}
	if t := member(c, o, "timeout"); !t.IsUndefined() {
		opts.Timeout, opts.TimeoutSet = toUint32(w.toNum(t)), true
	}
	{
		const ud = "PublicKeyCredentialUserEntity"
		uo := dictObj(c, required(c, o, "user", prefix, dict), prefix, ud)
		opts.User.DisplayName = w.toStr(required(c, uo, "displayName", prefix, ud))
		opts.User.ID = bufferArg(c, required(c, uo, "id", prefix, ud), prefix, "id", ud, webauthn.MaxUserIDLen)
		opts.User.Name = w.toStr(required(c, uo, "name", prefix, ud))
	}
	return opts
}

func (w *Window) requestOptions(c *Call, v js.Value, prefix string) webauthn.RequestOptions {
	const dict = "PublicKeyCredentialRequestOptions"
	o := dictObj(c, v, prefix, dict)
	var opts webauthn.RequestOptions
	opts.AllowCredentials = descriptors(c, member(c, o, "allowCredentials"), prefix)
	opts.Challenge = bufferArg(c, required(c, o, "challenge", prefix, dict), prefix, "challenge", dict, webauthn.MaxChallengeLen)
	opts.Extensions = extensions(c, member(c, o, "extensions"), prefix)
	opts.Hints = strSeq(c, member(c, o, "hints"), webauthn.MaxHints)
	if id := member(c, o, "rpId"); !id.IsUndefined() {
		opts.RPID, opts.RPIDSet = w.toStr(id), true
	}
	if t := member(c, o, "timeout"); !t.IsUndefined() {
		opts.Timeout, opts.TimeoutSet = toUint32(w.toNum(t)), true
	}
	opts.UserVerification = "preferred"
	if u := member(c, o, "userVerification"); !u.IsUndefined() {
		opts.UserVerification = w.toStr(u)
	}
	return opts
}

// ---------------------------------------------------------------------------
// create / get

// signalOf converts the options' signal member.
func (w *Window) signalOf(c *Call, o *js.Object, prefix string) *AbortSignal {
	v := member(c, o, "signal")
	if v.IsUndefined() {
		return nil
	}
	s, ok := w.abortSignalOf(v)
	if !ok {
		c.TypeError("%sFailed to read the 'signal' property from 'CredentialRequestOptions': Failed to convert value to 'AbortSignal'.", prefix)
	}
	return s
}

func (w *Window) credCreate(c *Call, st *credState) js.Value {
	const prefix = "Failed to execute 'create' on 'CredentialsContainer': "
	o := dictObj(c, c.Arg(0), prefix, "CredentialCreationOptions")
	mediation := mediationArg(c, o, prefix)
	var pkv js.Value
	if o != nil {
		pkv = member(c, o, "publicKey")
	} else {
		pkv = js.Undefined
	}
	var opts webauthn.CreationOptions
	if !pkv.IsUndefined() {
		opts = w.creationOptions(c, pkv, prefix)
	}
	sig := w.signalOf(c, o, prefix)
	if !w.fullyActive() {
		c.DOMError("InvalidStateError", "The document is not active.")
	}
	if pkv.IsUndefined() {
		c.DOMError("NotSupportedError", "Only exactly one of 'password', 'federated', and 'publicKey' credential types are currently supported.")
	}
	if sig != nil && sig.Aborted {
		return w.rejectedWith(sig.Reason)
	}
	if mediation == "conditional" {
		c.DOMError("NotSupportedError", "Conditional create is not supported.")
	}
	if n := len(opts.User.ID); n < 1 || n > webauthn.MaxUserIDLen {
		c.TypeError("The `user.id` attribute must be between 1 and 64 bytes long.")
	}
	if len(opts.Challenge) > webauthn.MaxChallengeLen {
		c.TypeError("The `challenge` attribute is too long.")
	}
	if len(opts.PubKeyCredParams) == 0 {
		// WebAuthn §5.1.3 step 10: ES256 and RS256 by default
		opts.PubKeyCredParams = []webauthn.CredParam{{Type: "public-key", Alg: webauthn.AlgES256}, {Type: "public-key", Alg: webauthn.AlgRS256}}
	}
	return w.credStart(c, st, sig, false, func(h PasskeyHost, settle func(js.Value, error)) func() {
		return h.PasskeyCreate(opts, func(r webauthn.CreateResult, e *webauthn.Error) {
			if e != nil {
				settle(js.Undefined, credErr(e))
				return
			}
			settle(w.newCreateCredential(&r).Value(), nil)
		})
	})
}

func (w *Window) credGet(c *Call, st *credState) js.Value {
	const prefix = "Failed to execute 'get' on 'CredentialsContainer': "
	o := dictObj(c, c.Arg(0), prefix, "CredentialRequestOptions")
	mediation := mediationArg(c, o, prefix)
	pkv := member(c, o, "publicKey")
	var opts webauthn.RequestOptions
	if !pkv.IsUndefined() {
		opts = w.requestOptions(c, pkv, prefix)
	}
	sig := w.signalOf(c, o, prefix)
	if !w.fullyActive() {
		c.DOMError("InvalidStateError", "The document is not active.")
	}
	if sig != nil && sig.Aborted {
		return w.rejectedWith(sig.Reason)
	}
	if pkv.IsUndefined() {
		// password and federated credentials are not supported: no
		// credential (Chromium resolves null when none is stored)
		return w.ResolvedPromise(js.Null)
	}
	if len(opts.Challenge) > webauthn.MaxChallengeLen {
		c.TypeError("The `challenge` attribute is too long.")
	}
	if mediation == "silent" {
		// a passkey always needs user presence: never a prompt, never
		// a silent signature (as Chromium)
		return w.RejectedPromise(DOMErr("NotAllowedError", webauthn.MsgNotAllowed))
	}
	cond := mediation == "conditional"
	return w.credStart(c, st, sig, cond, func(h PasskeyHost, settle func(js.Value, error)) func() {
		return h.PasskeyGet(opts, cond, func(r webauthn.GetResult, e *webauthn.Error) {
			if e != nil {
				settle(js.Undefined, credErr(e))
				return
			}
			settle(w.newGetCredential(&r).Value(), nil)
		})
	})
}

// credStart runs a ceremony: one per window (a pending conditional get
// is cancelled by a new ceremony), settled by the host, an abort of
// sig, or the window going away.
func (w *Window) credStart(c *Call, st *credState, sig *AbortSignal, cond bool,
	run func(h PasskeyHost, settle func(js.Value, error)) func()) js.Value {
	if st.conditional != nil {
		st.conditional()
	}
	if st.pending {
		c.DOMError("NotAllowedError", webauthn.MsgPending)
	}
	h := w.credHost()
	if h == nil {
		c.DOMError("NotAllowedError", webauthn.MsgNotAllowed)
	}
	p, resolve, reject := w.rt.NewPromise()
	done := false
	var cancel func()
	finish := func() {
		done = true
		st.pending = false
		if sig != nil && st.abortSig == sig {
			st.abortSig, st.abortCur = nil, nil
		}
		if cond {
			st.conditional = nil
		}
	}
	settle := func(v js.Value, err error) {
		if done {
			return
		}
		finish()
		if err != nil {
			reject(w.ErrorValue(err))
			return
		}
		resolve(v)
	}
	abort := func(reason js.Value) {
		if done {
			return
		}
		finish()
		if cancel != nil {
			cancel()
		}
		reject(reason)
	}
	st.pending = true
	if cond {
		st.conditional = func() {
			abort(w.newDOMException("AbortError", "A request is already pending."))
		}
	}
	if sig != nil {
		st.watchSignal(sig, func() { abort(sig.Reason) })
	}
	cancel = run(h, settle)
	if done && cancel != nil { // settled synchronously
		cancel = nil
	}
	return p.Value()
}

// ---------------------------------------------------------------------------
// results

func (w *Window) newCreateCredential(r *webauthn.CreateResult) *js.Object {
	resp := &pkResponse{create: r}
	resp.clientData, _ = w.NewArrayBuffer(r.ClientDataJSON)
	resp.attObj, _ = w.NewArrayBuffer(r.AttestationObject)
	cred := &pkCredential{id: webauthn.B64URL(r.CredentialID), create: r}
	cred.rawID, _ = w.NewArrayBuffer(r.CredentialID)
	cred.response = w.rt.NewHostObject(w.classes["AuthenticatorAttestationResponse"].JS, resp)
	return w.rt.NewHostObject(w.classes["PublicKeyCredential"].JS, cred)
}

func (w *Window) newGetCredential(r *webauthn.GetResult) *js.Object {
	resp := &pkResponse{get: r, userHandle: js.Null}
	resp.clientData, _ = w.NewArrayBuffer(r.ClientDataJSON)
	resp.authData, _ = w.NewArrayBuffer(r.AuthenticatorData)
	resp.signature, _ = w.NewArrayBuffer(r.Signature)
	if r.UserHandle != nil {
		resp.userHandle, _ = w.NewArrayBuffer(r.UserHandle)
	}
	cred := &pkCredential{id: webauthn.B64URL(r.CredentialID), get: r}
	cred.rawID, _ = w.NewArrayBuffer(r.CredentialID)
	cred.response = w.rt.NewHostObject(w.classes["AuthenticatorAssertionResponse"].JS, resp)
	return w.rt.NewHostObject(w.classes["PublicKeyCredential"].JS, cred)
}

// pkExtResults is getClientExtensionResults (a new object each call).
func (w *Window) pkExtResults(p *pkCredential) *js.Object {
	o := w.rt.NewObject()
	if p.get != nil && p.get.AppID != nil {
		o.DefineDataProperty("appid", js.Bool(*p.get.AppID), true, true, true)
	}
	if p.create != nil && p.create.CredProps != nil {
		o.DefineDataProperty("credProps", w.PlainObject("rk", *p.create.CredProps).Value(), true, true, true)
	}
	return o
}

// pkToJSON is PublicKeyCredential.toJSON (RegistrationResponseJSON or
// AuthenticationResponseJSON; dictionary members in WebIDL order).
func (w *Window) pkToJSON(p *pkCredential) *js.Object {
	b := webauthn.B64URL
	var resp *js.Object
	if r := p.create; r != nil {
		resp = w.PlainObject(
			"attestationObject", b(r.AttestationObject),
			"authenticatorData", b(r.AuthenticatorData),
			"clientDataJSON", b(r.ClientDataJSON),
			"publicKey", b(r.PublicKey),
			"publicKeyAlgorithm", r.Alg,
			"transports", w.StrArray(r.Transports),
		)
	} else if r := p.get; r != nil {
		resp = w.PlainObject(
			"authenticatorData", b(r.AuthenticatorData),
			"clientDataJSON", b(r.ClientDataJSON),
			"signature", b(r.Signature),
		)
		if r.UserHandle != nil {
			resp.DefineDataProperty("userHandle", js.String(b(r.UserHandle)), true, true, true)
		}
	}
	return w.PlainObject(
		"authenticatorAttachment", "platform",
		"clientExtensionResults", w.pkExtResults(p),
		"id", p.id,
		"rawId", p.id,
		"response", resp,
		"type", "public-key",
	)
}

// ---------------------------------------------------------------------------
// JSON helpers (parseCreationOptionsFromJSON, parseRequestOptionsFromJSON)

func b64Member(c *Call, v js.Value, key string) js.Value {
	str := c.W.toStr(v)
	b, ok := []byte(nil), len(str) <= maxB64Member
	if ok {
		b, ok = webauthn.ParseB64URL(str)
	}
	if !ok {
		c.DOMError("EncodingError", "'"+key+"' contains invalid base64url data.")
	}
	ab, _ := c.W.NewArrayBuffer(b)
	return ab
}

// maxB64Member bounds a base64url member before it is decoded (the
// largest field, a challenge of MaxChallengeLen bytes, needs 5462).
const maxB64Member = 8192

// descriptorsJSON converts sequence<PublicKeyCredentialDescriptorJSON>
// to an array of descriptors with ArrayBuffer ids.
func descriptorsJSON(c *Call, v js.Value, prefix, key string) js.Value {
	var vals []js.Value
	if !v.IsUndefined() {
		const dict = "PublicKeyCredentialDescriptorJSON"
		c.iterate(v, webauthn.MaxDescriptors, func(x js.Value) {
			o := dictObj(c, x, prefix, dict)
			id := required(c, o, "id", prefix, dict)
			tr := member(c, o, "transports")
			typ := c.W.toStr(required(c, o, "type", prefix, dict))
			d := c.W.rt.NewObject()
			d.DefineDataProperty("id", b64Member(c, id, key+".id"), true, true, true)
			if !tr.IsUndefined() {
				d.DefineDataProperty("transports", c.W.StrArray(strSeq(c, tr, webauthn.MaxTransports)), true, true, true)
			}
			d.DefineDataProperty("type", js.String(typ), true, true, true)
			vals = append(vals, d.Value())
		})
	}
	return c.W.NewArray(vals...)
}

// extensionsJSON converts AuthenticationExtensionsClientInputsJSON.
func extensionsJSON(c *Call, v js.Value, prefix string) *js.Object {
	o := dictObj(c, v, prefix, "AuthenticationExtensionsClientInputsJSON")
	out := c.W.rt.NewObject()
	if a := member(c, o, "appid"); !a.IsUndefined() {
		out.DefineDataProperty("appid", js.String(c.W.toStr(a)), true, true, true)
	}
	if cp := member(c, o, "credProps"); !cp.IsUndefined() {
		out.DefineDataProperty("credProps", js.Bool(c.W.toBool(cp)), true, true, true)
	}
	return out
}

func (w *Window) parseCreationJSON(c *Call, v js.Value) *js.Object {
	const prefix = "Failed to execute 'parseCreationOptionsFromJSON' on 'PublicKeyCredential': "
	const dict = "PublicKeyCredentialCreationOptionsJSON"
	o := dictObj(c, v, prefix, dict)
	out := w.rt.NewObject()
	set := func(k string, v js.Value) { out.DefineDataProperty(k, v, true, true, true) }
	att := "none"
	if a := member(c, o, "attestation"); !a.IsUndefined() {
		att = w.toStr(a)
	}
	set("attestation", Str(att))
	if f := member(c, o, "attestationFormats"); !f.IsUndefined() {
		set("attestationFormats", w.StrArray(strSeq(c, f, 16)))
	}
	if s := member(c, o, "authenticatorSelection"); !s.IsUndefined() {
		so := dictObj(c, s, prefix, "AuthenticatorSelectionCriteria")
		sel := w.rt.NewObject()
		if a := member(c, so, "authenticatorAttachment"); !a.IsUndefined() {
			sel.DefineDataProperty("authenticatorAttachment", Str(w.toStr(a)), true, true, true)
		}
		sel.DefineDataProperty("requireResidentKey", Bool(w.toBool(member(c, so, "requireResidentKey"))), true, true, true)
		if r := member(c, so, "residentKey"); !r.IsUndefined() {
			sel.DefineDataProperty("residentKey", Str(w.toStr(r)), true, true, true)
		}
		// (Chromium writes userVerification only when it was given)
		if u := member(c, so, "userVerification"); !u.IsUndefined() {
			sel.DefineDataProperty("userVerification", Str(w.toStr(u)), true, true, true)
		}
		set("authenticatorSelection", sel.Value())
	}
	set("challenge", b64Member(c, required(c, o, "challenge", prefix, dict), "challenge"))
	set("excludeCredentials", descriptorsJSON(c, member(c, o, "excludeCredentials"), prefix, "excludeCredentials"))
	if e := member(c, o, "extensions"); !e.IsUndefined() {
		set("extensions", extensionsJSON(c, e, prefix).Value())
	}
	set("hints", w.StrArray(strSeq(c, member(c, o, "hints"), webauthn.MaxHints)))
	var params []js.Value
	c.iterate(required(c, o, "pubKeyCredParams", prefix, dict), webauthn.MaxCredParams, func(x js.Value) {
		const pd = "PublicKeyCredentialParameters"
		po := dictObj(c, x, prefix, pd)
		alg := longArg(c, required(c, po, "alg", prefix, pd))
		typ := w.toStr(required(c, po, "type", prefix, pd))
		params = append(params, w.PlainObject("alg", alg, "type", typ).Value())
	})
	set("pubKeyCredParams", w.NewArray(params...))
	{
		const rd = "PublicKeyCredentialRpEntity"
		ro := dictObj(c, required(c, o, "rp", prefix, dict), prefix, rd)
		rp := w.rt.NewObject()
		if id := member(c, ro, "id"); !id.IsUndefined() {
			rp.DefineDataProperty("id", Str(w.toStr(id)), true, true, true)
		}
		rp.DefineDataProperty("name", Str(w.toStr(required(c, ro, "name", prefix, rd))), true, true, true)
		set("rp", rp.Value())
	}
	if t := member(c, o, "timeout"); !t.IsUndefined() {
		set("timeout", Num(float64(toUint32(w.toNum(t)))))
	}
	{
		const ud = "PublicKeyCredentialUserEntityJSON"
		uo := dictObj(c, required(c, o, "user", prefix, dict), prefix, ud)
		dn := w.toStr(required(c, uo, "displayName", prefix, ud))
		id := required(c, uo, "id", prefix, ud)
		name := w.toStr(required(c, uo, "name", prefix, ud))
		user := w.rt.NewObject()
		user.DefineDataProperty("displayName", Str(dn), true, true, true)
		user.DefineDataProperty("id", b64Member(c, id, "user.id"), true, true, true)
		user.DefineDataProperty("name", Str(name), true, true, true)
		set("user", user.Value())
	}
	return out
}

func (w *Window) parseRequestJSON(c *Call, v js.Value) *js.Object {
	const prefix = "Failed to execute 'parseRequestOptionsFromJSON' on 'PublicKeyCredential': "
	const dict = "PublicKeyCredentialRequestOptionsJSON"
	o := dictObj(c, v, prefix, dict)
	out := w.rt.NewObject()
	set := func(k string, v js.Value) { out.DefineDataProperty(k, v, true, true, true) }
	set("allowCredentials", descriptorsJSON(c, member(c, o, "allowCredentials"), prefix, "allowCredentials"))
	set("challenge", b64Member(c, required(c, o, "challenge", prefix, dict), "challenge"))
	if e := member(c, o, "extensions"); !e.IsUndefined() {
		set("extensions", extensionsJSON(c, e, prefix).Value())
	}
	set("hints", w.StrArray(strSeq(c, member(c, o, "hints"), webauthn.MaxHints)))
	if id := member(c, o, "rpId"); !id.IsUndefined() {
		set("rpId", Str(w.toStr(id)))
	}
	if t := member(c, o, "timeout"); !t.IsUndefined() {
		set("timeout", Num(float64(toUint32(w.toNum(t)))))
	}
	uv := "preferred"
	if u := member(c, o, "userVerification"); !u.IsUndefined() {
		uv = w.toStr(u)
	}
	set("userVerification", Str(uv))
	return out
}

// ---------------------------------------------------------------------------
// signal methods

// maxAcceptedIDs bounds signalAllAcceptedCredentials' list.
const maxAcceptedIDs = 1024

func (w *Window) credSignal(c *Call, kind string) js.Value {
	prefix := "Failed to execute '" + map[string]string{
		"unknown": "signalUnknownCredential", "accepted": "signalAllAcceptedCredentials", "user": "signalCurrentUserDetails",
	}[kind] + "' on 'PublicKeyCredential': "
	c.Need(1)
	dict := map[string]string{"unknown": "UnknownCredentialOptions", "accepted": "AllAcceptedCredentialsOptions", "user": "CurrentUserDetailsOptions"}[kind]
	o := dictObj(c, c.Arg(0), prefix, dict)
	if o == nil {
		c.TypeError("%sThe provided value is not of type '%s'.", prefix, dict)
	}
	s := webauthn.Signal{Kind: kind}
	dec := func(v js.Value, key string) []byte {
		str := w.toStr(v)
		b, ok := []byte(nil), len(str) <= 2*webauthn.MaxCredentialIDLen
		if ok {
			b, ok = webauthn.ParseB64URL(str)
		}
		if !ok {
			c.TypeError("Invalid base64url string for %s.", key)
		}
		return b
	}
	switch kind {
	case "unknown":
		s.CredentialID = dec(required(c, o, "credentialId", prefix, dict), "credentialId")
		s.RPID = w.toStr(required(c, o, "rpId", prefix, dict))
	case "accepted":
		// one more than the limit: a longer list is ignored as a whole
		// (truncating it would hide accepted credentials)
		c.iterate(required(c, o, "allAcceptedCredentialIds", prefix, dict), maxAcceptedIDs+1, func(x js.Value) {
			s.Accepted = append(s.Accepted, dec(x, "allAcceptedCredentialIds"))
		})
		if len(s.Accepted) > maxAcceptedIDs {
			s.Kind = "ignore"
		}
		s.RPID = w.toStr(required(c, o, "rpId", prefix, dict))
		s.UserID = dec(required(c, o, "userId", prefix, dict), "userId")
	case "user":
		s.DisplayName = w.toStr(required(c, o, "displayName", prefix, dict))
		s.Name = w.toStr(required(c, o, "name", prefix, dict))
		s.RPID = w.toStr(required(c, o, "rpId", prefix, dict))
		s.UserID = dec(required(c, o, "userId", prefix, dict), "userId")
	}
	if !w.fullyActive() {
		c.DOMError("InvalidStateError", "The document is not active.")
	}
	if h := w.credHost(); h != nil {
		if e := h.PasskeySignal(s); e != nil {
			c.Throw(credErr(e))
		}
	} else if strings.TrimSpace(s.RPID) == "" {
		c.DOMError("SecurityError", webauthn.MsgBadRPID)
	}
	return w.ResolvedPromise(js.Undefined)
}
