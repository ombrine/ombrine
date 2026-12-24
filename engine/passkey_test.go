package engine

import (
	"bytes"
	"crypto/x509"
	"encoding/json"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	htmlpkg "browser/html"
	"browser/profile/vault"
	"browser/webauthn"
)

// pkRec records passkey prompts and answers them with its policy.
type pkRec struct {
	mu     sync.Mutex
	reqs   []PasskeyRequest
	answer func(r PasskeyRequest) (PasskeyDecision, string) // decision, password to check first
}

func (r *pkRec) hook(q PasskeyRequest, decide func(PasskeyDecision)) {
	r.mu.Lock()
	r.reqs = append(r.reqs, q)
	ans := r.answer
	r.mu.Unlock()
	if ans == nil {
		return // never answered
	}
	go func() {
		d, pw := ans(q)
		if q.Password {
			for _, try := range strings.Split(pw, "|") {
				if err := q.CheckPassword(try); err == nil {
					break
				}
			}
		}
		decide(d)
	}()
}

func (r *pkRec) kinds() []PasskeyKind {
	r.mu.Lock()
	defer r.mu.Unlock()
	var k []PasskeyKind
	for _, q := range r.reqs {
		k = append(k, q.Kind)
	}
	return k
}

func (r *pkRec) last() PasskeyRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.reqs[len(r.reqs)-1]
}

// approveAll confirms every prompt, choosing the first account.
func approveAll(pw string) func(PasskeyRequest) (PasskeyDecision, string) {
	return func(q PasskeyRequest) (PasskeyDecision, string) {
		d := PasskeyDecision{OK: true}
		if len(q.Accounts) > 0 {
			d.Account = q.Accounts[0].ID
		}
		return d, pw
	}
}

const pkScript = `<!doctype html><title>pk</title><input id=u autocomplete="username webauthn"><pre id=out></pre><script>
function b(s){return Uint8Array.from(s,function(c){return c.charCodeAt(0)})}
window.log=function(k,v){var o=document.getElementById("out");var r=o.textContent?JSON.parse(o.textContent):{};r[k]=v;o.textContent=JSON.stringify(r)};
window.err=function(k){return function(e){log(k,"ERR "+e.name)}};
window.reg=function(k,extra){var o={rp:{name:"Example"},user:{id:b("user-1"),name:"alice@example.com",displayName:"Alice"},challenge:b("create-challenge"),
  pubKeyCredParams:[{type:"public-key",alg:-8},{type:"public-key",alg:-7}],authenticatorSelection:{userVerification:"preferred"},extensions:{credProps:true}};
  for(var x in extra)o[x]=extra[x];
  return navigator.credentials.create({publicKey:o}).then(function(c){var j=c.toJSON();j.ext=c.getClientExtensionResults();j.same=c.rawId===c.rawId&&c.response===c.response;log(k,j);return c},err(k))};
window.auth=function(k,opts,med){var o={challenge:b("get-challenge")};for(var x in opts)o[x]=opts[x];var a={publicKey:o};if(med)a.mediation=med;
  return navigator.credentials.get(a).then(function(c){log(k,c.toJSON())},err(k))};
</script>`

type pkEnv struct {
	*testPage
	rec  *pkRec
	v    *vault.Vault
	base string
}

func newPKEnv(t *testing.T, v *vault.Vault, ans func(PasskeyRequest) (PasskeyDecision, string)) *pkEnv {
	return newPKEnvPages(t, v, ans, nil)
}

func newPKEnvPages(t *testing.T, v *vault.Vault, ans func(PasskeyRequest) (PasskeyDecision, string), pages map[string]string) *pkEnv {
	all := map[string]string{"/": pkScript}
	for k, x := range pages {
		all[k] = x
	}
	srv := newServer(t, all)
	e := &pkEnv{rec: &pkRec{answer: ans}, v: v}
	e.testPage = newTestPage(t, false, func(c *Config) {
		c.ScriptingEnabled = true
		c.Vault = v
		c.OnPasskeyRequest = e.rec.hook
	})
	e.base = strings.Replace(srv.URL, "127.0.0.1", "localhost", 1)
	e.load(e.base + "/")
	return e
}

// run evaluates js and waits for key in the output.
func (e *pkEnv) run(js, key string) json.RawMessage {
	e.t.Helper()
	e.Eval(js)
	var out json.RawMessage
	e.waitFor("result "+key, func(d *Doc) bool {
		el := d.Document().GetElementByID("out")
		if el == nil || el.TextContent() == "" {
			return false
		}
		var m map[string]json.RawMessage
		if json.Unmarshal([]byte(el.TextContent()), &m) != nil {
			return false
		}
		out = m[key]
		return out != nil
	})
	return out
}

func (e *pkEnv) runErr(js, key string) string {
	e.t.Helper()
	var s string
	json.Unmarshal(e.run(js, key), &s)
	return s
}

type regJSON struct {
	ID       string `json:"id"`
	RawID    string `json:"rawId"`
	Type     string `json:"type"`
	Attach   string `json:"authenticatorAttachment"`
	Same     bool   `json:"same"`
	Response struct {
		ClientDataJSON    string   `json:"clientDataJSON"`
		AttestationObject string   `json:"attestationObject"`
		AuthenticatorData string   `json:"authenticatorData"`
		PublicKey         string   `json:"publicKey"`
		PublicKeyAlg      int64    `json:"publicKeyAlgorithm"`
		Transports        []string `json:"transports"`
		Signature         string   `json:"signature"`
		UserHandle        string   `json:"userHandle"`
	} `json:"response"`
	Ext map[string]any `json:"ext"`
}

func dec(t *testing.T, s string) []byte {
	t.Helper()
	b, ok := webauthn.ParseB64URL(s)
	if !ok {
		t.Fatalf("bad base64url %q", s)
	}
	return b
}

// TestPasskeyCreateAndGet is the whole round trip through the real
// bindings, checked like a relying party would.
func TestPasskeyCreateAndGet(t *testing.T) {
	v := vault.OpenMemory(vault.Options{})
	e := newPKEnv(t, v, approveAll(""))
	var reg regJSON
	if err := json.Unmarshal(e.run(`reg("r")`, "r"), &reg); err != nil {
		t.Fatal(err)
	}
	if reg.Type != "public-key" || reg.Attach != "platform" || reg.ID != reg.RawID || !reg.Same || reg.Response.PublicKeyAlg != webauthn.AlgEdDSA {
		t.Fatalf("registration %+v", reg)
	}
	if rk, _ := reg.Ext["credProps"].(map[string]any); rk["rk"] != true {
		t.Fatalf("credProps %v", reg.Ext)
	}
	cd, ok := webauthn.ParseClientData(dec(t, reg.Response.ClientDataJSON))
	if !ok || cd.Type != "webauthn.create" || string(cd.Challenge) != "create-challenge" || cd.Origin != e.base || cd.CrossOrigin {
		t.Fatalf("client data %+v (origin want %s)", cd, e.base)
	}
	fmtName, _, ad, err := webauthn.ParseAttestationObject(dec(t, reg.Response.AttestationObject))
	if err != nil || fmtName != "none" {
		t.Fatal(fmtName, err)
	}
	a, err := webauthn.ParseAuthData(ad)
	if err != nil {
		t.Fatal(err)
	}
	if a.RPIDHash != webauthn.RPIDHash("localhost") || a.Flags != webauthn.FlagUP|webauthn.FlagBE|webauthn.FlagAT || !bytes.Equal(a.CredentialID, dec(t, reg.ID)) {
		t.Fatalf("auth data %+v", a)
	}
	pub, err := x509.ParsePKIXPublicKey(dec(t, reg.Response.PublicKey))
	if err != nil {
		t.Fatal(err)
	}
	if got := e.rec.kinds(); len(got) != 1 || got[0] != PasskeyCreate || e.rec.last().UserName != "alice@example.com" || e.rec.last().RPID != "localhost" || e.rec.last().Password {
		t.Fatalf("prompts %v %+v", got, e.rec.last())
	}
	if ks := v.Passkeys(); len(ks) != 1 || ks[0].RPID != "localhost" || ks[0].UserName != "alice@example.com" {
		t.Fatalf("stored %+v", ks)
	}

	var as regJSON
	json.Unmarshal(e.run(`auth("a",{userVerification:"discouraged"})`, "a"), &as)
	if as.ID != reg.ID || string(dec(t, as.Response.UserHandle)) != "user-1" {
		t.Fatalf("assertion %+v", as)
	}
	gad := dec(t, as.Response.AuthenticatorData)
	if err := webauthn.VerifySignature(pub, webauthn.AlgEdDSA, gad, dec(t, as.Response.ClientDataJSON), dec(t, as.Response.Signature)); err != nil {
		t.Fatal(err)
	}
	if pa, _ := webauthn.ParseAuthData(gad); pa.Flags != webauthn.FlagUP|webauthn.FlagBE || pa.SignCount != 0 {
		t.Fatalf("assertion flags %#x", pa.Flags)
	}
	if k := v.Passkeys()[0]; k.TimesUsed != 1 {
		t.Fatal("use not recorded")
	}
	// excluded credential: a notice, then InvalidStateError
	if s := e.runErr(`reg("x",{excludeCredentials:[{type:"public-key",id:b(atob("`+strings.NewReplacer("-", "+", "_", "/").Replace(reg.ID)+`".padEnd(Math.ceil(`+itoa(len(reg.ID))+`/4)*4,"=")))}]})`, "x"); s != "ERR InvalidStateError" {
		t.Fatalf("excluded: %s", s)
	}
	if e.rec.last().Kind != PasskeyNotice {
		t.Fatal("no notice before InvalidStateError")
	}
	// allowCredentials that match nothing: notice, NotAllowedError
	if s := e.runErr(`auth("n",{allowCredentials:[{type:"public-key",id:b("nope")}]})`, "n"); s != "ERR NotAllowedError" {
		t.Fatalf("no credential: %s", s)
	}
	// RP ID rules
	if s := e.runErr(`auth("s",{rpId:"example.com"})`, "s"); s != "ERR SecurityError" {
		t.Fatalf("foreign rpId: %s", s)
	}
	// unsupported algorithms only
	if s := e.runErr(`reg("alg",{pubKeyCredParams:[{type:"public-key",alg:-257}]})`, "alg"); s != "ERR NotSupportedError" {
		t.Fatalf("alg: %s", s)
	}
	// user.id length
	if s := e.runErr(`reg("uid",{user:{id:new Uint8Array(65),name:"a",displayName:"a"}})`, "uid"); s != "ERR TypeError" {
		t.Fatalf("user.id: %s", s)
	}
}

func TestPasskeyCancelAndAbort(t *testing.T) {
	v := vault.OpenMemory(vault.Options{})
	e := newPKEnv(t, v, func(q PasskeyRequest) (PasskeyDecision, string) { return PasskeyDecision{}, "" })
	if s := e.runErr(`reg("c")`, "c"); s != "ERR NotAllowedError" {
		t.Fatalf("cancel: %s", s)
	}
	if v.PasskeyCount() != 0 {
		t.Fatal("saved after cancel")
	}
	// an unanswered prompt: a second ceremony is refused, the page's
	// abort rejects with the signal's reason and withdraws the prompt
	e.rec.mu.Lock()
	e.rec.answer = nil
	e.rec.mu.Unlock()
	n := len(e.rec.kinds())
	e.Eval(`window.ac=new AbortController();navigator.credentials.get({signal:ac.signal,publicKey:{challenge:b("c")}}).catch(err("ab"))`)
	e.waitFor("prompt", func(*Doc) bool { return len(e.rec.kinds()) > n })
	if s := e.runErr(`auth("second")`, "second"); s != "ERR NotAllowedError" {
		t.Fatalf("second ceremony: %s", s)
	}
	cancel := e.rec.last().Cancel
	if s := e.runErr(`ac.abort()`, "ab"); s != "ERR AbortError" {
		t.Fatalf("abort: %s", s)
	}
	select {
	case <-cancel:
	case <-time.After(testTimeout):
		t.Fatal("prompt not withdrawn")
	}
	n = len(e.rec.kinds())
	e.Eval(`auth("after")`)
	e.waitFor("a new prompt", func(*Doc) bool { return len(e.rec.kinds()) > n })
}

func TestPasskeyPrimaryPassword(t *testing.T) {
	dir := t.TempDir()
	v := vault.Open(dir, vault.Options{Iterations: 100000})
	if err := v.SetPrimaryPassword("", "correct horse"); err != nil {
		t.Fatal(err)
	}
	e := newPKEnv(t, v, approveAll("wrong|correct horse"))
	var uv bool
	e.do(func(d *Doc) { uv, _ = webHost{d.ds.h}.PasskeyAvailability() })
	if !uv {
		t.Fatal("UVPAA false with a primary password")
	}
	var reg regJSON
	json.Unmarshal(e.run(`reg("r")`, "r"), &reg)
	a, err := webauthn.ParseAuthData(func() []byte {
		_, _, ad, _ := webauthn.ParseAttestationObject(dec(t, reg.Response.AttestationObject))
		return ad
	}())
	if err != nil || a.Flags&webauthn.FlagUV == 0 {
		t.Fatalf("UV not set: %#x %v", a.Flags, err)
	}
	if !e.rec.last().Password {
		t.Fatal("no password asked")
	}
	// locked vault: unlock prompt first, then the account
	v.Lock()
	var as regJSON
	json.Unmarshal(e.run(`auth("a")`, "a"), &as)
	if as.ID != reg.ID {
		t.Fatalf("assertion after unlock: %+v", as)
	}
	k := e.rec.kinds()
	if k[len(k)-2] != PasskeyUnlock || k[len(k)-1] != PasskeyGet {
		t.Fatalf("prompts %v", k)
	}
	// wrong passwords only: NotAllowedError
	e.rec.mu.Lock()
	e.rec.answer = approveAll("a|b|c|d|e|f")
	e.rec.mu.Unlock()
	if s := e.runErr(`auth("w")`, "w"); s != "ERR NotAllowedError" {
		t.Fatalf("wrong passwords: %s", s)
	}
}

func TestPasskeyNoUV(t *testing.T) {
	v := vault.OpenMemory(vault.Options{})
	e := newPKEnv(t, v, approveAll(""))
	if s := e.runErr(`reg("r",{authenticatorSelection:{userVerification:"required"}})`, "r"); s != "ERR NotAllowedError" {
		t.Fatalf("required UV without a verifier: %s", s)
	}
	if e.rec.last().Kind != PasskeyNotice {
		t.Fatal("no notice")
	}
	if s := e.runErr(`reg("x",{authenticatorSelection:{authenticatorAttachment:"cross-platform"}})`, "x"); s != "ERR NotAllowedError" {
		t.Fatalf("cross-platform: %s", s)
	}
}

func TestPasskeyConditional(t *testing.T) {
	v := vault.OpenMemory(vault.Options{})
	e := newPKEnv(t, v, approveAll(""))
	e.run(`reg("r")`, "r")
	n := len(e.rec.kinds())
	e.Eval(`auth("c",{},"conditional")`)
	var id string
	e.waitFor("conditional request", func(d *Doc) bool {
		rows := d.ds.pkRows(true)
		if len(rows) == 1 {
			id = rows[0].id
		}
		return id != ""
	})
	e.do(func(d *Doc) {
		if rows := d.ds.pkRows(false); len(rows) != 0 {
			t.Error("rows for a field without the webauthn token")
		}
		if !pkWantsWebAuthn(d.Document().GetElementByID("u")) {
			t.Error("webauthn token not seen")
		}
		d.ds.pkChoose(id)
	})
	var as regJSON
	json.Unmarshal(e.run(`void 0`, "c"), &as)
	if as.ID == "" || len(e.rec.kinds()) != n {
		t.Fatalf("conditional assertion %+v, prompts %v", as, e.rec.kinds())
	}
}

func TestPasskeyIPOriginRefused(t *testing.T) {
	srv := newServer(t, map[string]string{"/": pkScript})
	rec := &pkRec{answer: approveAll("")}
	tp := newTestPage(t, false, func(c *Config) {
		c.ScriptingEnabled = true
		c.Vault = vault.OpenMemory(vault.Options{})
		c.OnPasskeyRequest = rec.hook
	})
	tp.load(srv.URL + "/")
	e := &pkEnv{testPage: tp, rec: rec}
	if s := e.runErr(`reg("r")`, "r"); s != "ERR SecurityError" {
		t.Fatalf("IP origin: %s", s)
	}
	if len(rec.kinds()) != 0 {
		t.Fatal("prompt for an IP origin")
	}
}

// TestAboutPasskeys: list, rename, delete behind the confirmation; the
// page never carries private keys.
func TestAboutPasskeys(t *testing.T) {
	v := vault.OpenMemory(vault.Options{})
	c, err := webauthn.NewCredential(nil, webauthn.AlgES256, "example.com", webauthn.UserEntity{ID: []byte("u"), Name: "alice", DisplayName: "Alice"})
	if err != nil {
		t.Fatal(err)
	}
	k, err := v.SavePasskey(vault.Passkey{CredentialID: c.ID, RPID: c.RPID, UserHandle: c.UserHandle, UserName: "alice", DisplayName: "Alice", Alg: c.Alg, PrivateKey: c.PrivateKey})
	if err != nil {
		t.Fatal(err)
	}
	tp := newTestPage(t, false, func(cfg *Config) { cfg.Vault = v })
	tp.load("about:passkeys")
	if s := docText(tp); !strings.Contains(s, "example.com") || !strings.Contains(s, "alice") {
		t.Fatalf("list: %q", s)
	}
	var html string
	tp.do(func(d *Doc) { html = htmlpkg.SerializeChildren(&d.Document().Node) })
	if strings.Contains(html, webauthn.B64URL(c.PrivateKey)) || strings.Contains(html, webauthn.B64URL(c.ID)) {
		t.Fatal("key material in the page")
	}
	ipAct(tp, withButton("do", "edit"), nil, "do=edit")
	ipAct(tp, withButton("do", "rename"), map[string]string{"label": "work \u202eaccount"}, "do=rename")
	if got, _ := v.Passkey(k.ID); got.Label != "work account" && got.Label != "work \u202eaccount" || got.Name() == "alice" {
		t.Fatalf("renamed to %q", got.Label)
	}
	if got, _ := v.Passkey(k.ID); strings.ContainsRune(got.Label, '\u202e') {
		t.Fatal("bidi override kept")
	}
	ipAct(tp, withButton("do", "ask"), nil, "do=ask")
	if v.PasskeyCount() != 1 {
		t.Fatal("deleted without confirmation")
	}
	ipAct(tp, withButton("do", "delete"), nil, "do=delete")
	if v.PasskeyCount() != 0 {
		t.Fatal("not deleted")
	}
}

// --- Neon review regressions (nx4-passkey) ---

// TestNeonPasskeyFramesPolicyAndMicrotasks: F3, the Permissions Policy
// applies to same-origin frames too; F5, a frame's promise settles
// without any other task in the frame.
func TestNeonPasskeyFramesPolicyAndMicrotasks(t *testing.T) {
	frame := `<!doctype html><script>
function b(s){return Uint8Array.from(s,function(c){return c.charCodeAt(0)})}
navigator.credentials.create({publicKey:{rp:{name:"x"},user:{id:b("f"),name:"f",displayName:"f"},challenge:b("c"),pubKeyCredParams:[{type:"public-key",alg:-7}]}})
 .then(function(c){parent.log(name,"ok")},function(e){parent.log(name,"ERR "+e.name)});
</script>`
	e := newPKEnvPages(t, vault.OpenMemory(vault.Options{}), approveAll(""), map[string]string{"/f": frame})
	e.Eval(`var f=document.createElement("iframe");f.name="denied";f.allow="publickey-credentials-create 'none'";f.src="/f";document.body.appendChild(f)`)
	if s := e.runErr(`void 0`, "denied"); s != "ERR NotAllowedError" {
		t.Fatalf("same-origin frame with allow='none': %s", s)
	}
	e.Eval(`var g=document.createElement("iframe");g.name="allowed";g.src="/f";document.body.appendChild(g)`)
	if s := e.runErr(`void 0`, "allowed"); s != "ok" {
		t.Fatalf("same-origin frame: %s", s)
	}
}

// TestNeonPasskeyExcludeCancelAndMediation: F6, dismissing the
// "already saved" notice looks like no credential; F10, mediation
// "silent" fails at once; F11, conditional with allowCredentials fails.
func TestNeonPasskeyExcludeCancelAndMediation(t *testing.T) {
	v := vault.OpenMemory(vault.Options{})
	e := newPKEnv(t, v, approveAll(""))
	var reg regJSON
	json.Unmarshal(e.run(`reg("r")`, "r"), &reg)
	e.rec.mu.Lock()
	e.rec.answer = func(q PasskeyRequest) (PasskeyDecision, string) { return PasskeyDecision{}, "" } // Escape
	e.rec.mu.Unlock()
	js := `window.cid=Uint8Array.from(atob("` + strings.NewReplacer("-", "+", "_", "/").Replace(reg.ID) + `".padEnd(Math.ceil(` + itoa(len(reg.ID)) + `/4)*4,"=")),function(c){return c.charCodeAt(0)});reg("x",{excludeCredentials:[{type:"public-key",id:cid}]})`
	if s := e.runErr(js, "x"); s != "ERR NotAllowedError" {
		t.Fatalf("excluded credential, user cancelled: %s", s)
	}
	n := len(e.rec.kinds())
	if s := e.runErr(`auth("s",{},"silent")`, "s"); s != "ERR NotAllowedError" || len(e.rec.kinds()) != n {
		t.Fatalf("mediation silent: %s, prompts %d -> %d", s, n, len(e.rec.kinds()))
	}
	if s := e.runErr(`auth("c",{allowCredentials:[{type:"public-key",id:cid}]},"conditional")`, "c"); s != "ERR NotAllowedError" {
		t.Fatalf("conditional with allowCredentials: %s", s)
	}
}

// TestNeonPasskeyUVNeedsRightPassword: F7, user verification is never
// granted for a wrong password, also when the vault is already open or
// has no primary password.
func TestNeonPasskeyUVNeedsRightPassword(t *testing.T) {
	v := vault.Open(t.TempDir(), vault.Options{Iterations: 100000})
	if err := v.SetPrimaryPassword("", "correct horse"); err != nil {
		t.Fatal(err)
	}
	tp := newTestPage(t, false, func(c *Config) { c.Vault = v })
	if v.Unlock("WRONG") != nil {
		t.Skip("Unlock verifies on an open vault now: the race is gone at its source")
	}
	ce := &pkCeremony{p: tp.Page}
	if err := ce.checkPassword("WRONG"); err == nil || ce.verified.Load() {
		t.Fatal("wrong password verified on an open vault")
	}
	if err := ce.checkPassword("correct horse"); err != nil || !ce.verified.Load() {
		t.Fatalf("right password: %v", err)
	}
	plain := vault.OpenMemory(vault.Options{})
	tp2 := newTestPage(t, false, func(c *Config) { c.Vault = plain })
	ce2 := &pkCeremony{p: tp2.Page}
	if err := ce2.checkPassword("anything"); err == nil || ce2.verified.Load() {
		t.Fatal("verified without a primary password")
	}
}

// TestNeonPasskeySignalsInOrder: F13, signals apply in call order.
func TestNeonPasskeySignalsInOrder(t *testing.T) {
	v := vault.OpenMemory(vault.Options{})
	e := newPKEnv(t, v, approveAll(""))
	e.run(`reg("r")`, "r")
	e.Eval(`var uid=btoa("user-1").replace(/=+$/,"").replace(/\+/g,"-").replace(/\//g,"_");
for(var i=0;i<50;i++)PublicKeyCredential.signalCurrentUserDetails({rpId:"localhost",userId:uid,name:"n-"+i,displayName:"d"});`)
	deadline := time.Now().Add(testTimeout)
	for time.Now().Before(deadline) {
		if k := v.Passkeys(); len(k) == 1 && k[0].UserName == "n-49" {
			time.Sleep(100 * time.Millisecond)
			if k := v.Passkeys(); k[0].UserName != "n-49" {
				t.Fatalf("a stale signal landed last: %q", k[0].UserName)
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("final name %q, want n-49", v.Passkeys()[0].UserName)
}

// TestNeonPasskeyPageCloseWithdrawsPrompt: F17, closing the page closes
// the prompt.
func TestNeonPasskeyPageCloseWithdrawsPrompt(t *testing.T) {
	e := newPKEnv(t, vault.OpenMemory(vault.Options{}), nil)
	e.Eval(`reg("r")`)
	e.waitFor("prompt", func(*Doc) bool { return len(e.rec.kinds()) > 0 })
	cancel := e.rec.last().Cancel
	e.Close()
	select {
	case <-cancel:
	case <-time.After(testTimeout):
		t.Fatal("prompt still open after the page closed")
	}
}

// TestNeonPasskeyWebAuthnToken: S2, "webauthn" must be the last token.
func TestNeonPasskeyWebAuthnToken(t *testing.T) {
	for ac, want := range map[string]bool{"username webauthn": true, "webauthn": true, "WEBAUTHN": true, "webauthn username": false, "off webauthn ": true, "": false} {
		if got := pkWantsWebAuthn(attrs{"autocomplete": ac}); got != want {
			t.Errorf("%q: %v", ac, got)
		}
	}
}

type attrs map[string]string

func (a attrs) GetAttr(k string) string { return a[k] }

// TestNeonPasskeyBoundedInputs: F2, a BufferSource member is copied only
// up to its limit (one 1 MiB buffer passed 256 times must not cost
// 256 MiB), JSON helpers bound base64url strings before decoding, and an
// over-long allAcceptedCredentialIds list is ignored, not truncated.
func TestNeonPasskeyBoundedInputs(t *testing.T) {
	v := vault.OpenMemory(vault.Options{})
	e := newPKEnv(t, v, approveAll(""))
	e.run(`reg("r")`, "r")
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	if s := e.runErr(`var big=new Uint8Array(1<<20),ex=[];for(var i=0;i<256;i++)ex.push({type:"public-key",id:big});
reg("x",{excludeCredentials:ex,challenge:big})`, "x"); s != "ERR TypeError" {
		t.Fatalf("1 MiB challenge: %s", s)
	}
	runtime.ReadMemStats(&after)
	if d := after.TotalAlloc - before.TotalAlloc; d > 96<<20 {
		t.Errorf("256 views of one 1 MiB buffer allocated %d MiB", d>>20)
	}
	if s := e.runErr(`try{PublicKeyCredential.parseRequestOptionsFromJSON({challenge:"A".repeat(1<<22)});log("j","parsed")}catch(x){log("j","ERR "+x.name)}`, "j"); s != "ERR EncodingError" {
		t.Fatalf("4 MiB base64url challenge: %s", s)
	}
	if s := e.runErr(`try{PublicKeyCredential.parseRequestOptionsFromJSON({challenge:"AQ=="});log("p","parsed")}catch(x){log("p","ERR "+x.name)}`, "p"); s != "ERR EncodingError" {
		t.Fatalf("padded base64url: %s", s)
	}
	accepted := func(key string, n int) {
		e.Eval(`var ids=[];for(var i=0;i<` + itoa(n) + `;i++)ids.push("AAAA"+i.toString(36).padStart(4,"A"));
PublicKeyCredential.signalAllAcceptedCredentials({rpId:"localhost",userId:btoa("user-1").replace(/=+$/,""),allAcceptedCredentialIds:ids}).then(function(){log("` + key + `","ok")},err("` + key + `"))`)
		if s := e.runErr(`void 0`, key); s != "ok" {
			t.Fatalf("signal with %d ids: %s", n, s)
		}
		time.Sleep(200 * time.Millisecond)
	}
	accepted("s1", 1025)
	if k := v.Passkeys(); len(k) != 1 || k[0].Hidden {
		t.Fatalf("an over-long accepted list hid the passkey: %+v", k)
	}
	accepted("s2", 1024) // control: a list within the limit applies
	if k := v.Passkeys(); len(k) != 1 || !k[0].Hidden {
		t.Fatalf("a full accepted list without the passkey kept it shown: %+v", k)
	}
}
