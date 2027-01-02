//go:build linux || (windows && !nogpu) || (darwin && !ios && !nogpu)

package host

import (
	"browser/engine"
	"browser/netload"
	"browser/platform"
	"browser/profile/vault"
	"browser/tabproc/broker"
	"browser/tabproc/proto"
	"browser/tabproc/wire"
	"browser/webauthn"
	"context"
	"image"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func approveCredential(r engine.PasskeyRequest, done func(engine.PasskeyDecision)) {
	a := engine.PasskeyDecision{OK: true}
	if len(r.Accounts) > 0 {
		a.Account = r.Accounts[0].ID
	}
	done(a)
}
func TestTabCredentialsFillAndSave(t *testing.T) {
	skipUnavailable(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		if r.Method == "POST" {
			w.Write([]byte(`<title>submitted</title>`))
			return
		}
		w.Write([]byte(`<body style="margin:0"><form method=post><input name=u autocomplete=username style="display:block;width:200px;height:40px"><input name=p type=password style="display:block;width:200px;height:40px"><button style="width:200px;height:40px">Submit</button></form><script>document.title='ready';setInterval(()=>{if(document.querySelector('[name=p]').value)document.title='filled:'+document.querySelector('[name=u]').value},50)</script>`))
	}))
	defer srv.Close()
	v := vault.OpenMemory(vault.Options{})
	defer v.Close()
	if e := v.SaveLogin(srv.URL, "alice", "secret", false); e != nil {
		t.Fatal(e)
	}
	watch := newWatcher()
	offers := make(chan engine.PasswordOffer, 4)
	tab, e := Start(Options{W: 400, H: 300, Scripting: true, Loader: netload.NewLoader(), OnFrame: watch.onFrame, OnState: watch.onState, Credentials: engine.Config{Vault: v, OnPasskeyRequest: approveCredential, OnPasswordOffer: func(o engine.PasswordOffer) { offers <- o }}})
	if e != nil {
		t.Fatal(e)
	}
	defer tab.Close()
	tab.Navigate(srv.URL)
	watch.until(t, "form", func(s proto.State, _ *image.RGBA) bool { return s.Title == "ready" })
	click := func(x, y int) {
		tab.SendInput(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseDown, Button: platform.ButtonLeft, Buttons: platform.ButtonsLeft})
		tab.SendInput(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseUp, Button: platform.ButtonLeft})
	}
	click(50, 20)
	watch.until(t, "filled credential", func(s proto.State, _ *image.RGBA) bool { return s.Title == "filled:alice" })
	// A user edit to the filled password produces an update offer after POST.
	click(50, 65)
	tab.SendInput(platform.KeyEvent{Key: "End", Down: true})
	tab.SendInput(platform.KeyEvent{Key: "x", Text: "x", Down: true})
	click(50, 110)
	select {
	case o := <-offers:
		if o.Origin != srv.URL || !o.Update || o.Username != "alice" {
			t.Fatalf("offer %+v", o)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("no save offer")
	}
}
func TestTabCredentialsPasskeys(t *testing.T) {
	skipUnavailable(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<script>
(async()=>{try{let c=await navigator.credentials.create({publicKey:{challenge:new Uint8Array([1,2]),rp:{name:'test'},user:{id:new Uint8Array([1]),name:'alice',displayName:'Alice'},pubKeyCredParams:[{type:'public-key',alg:-8}]}});let a=await navigator.credentials.get({publicKey:{challenge:new Uint8Array([3,4])}});document.title=c.id===a.id?'passkey success':'wrong key'}catch(e){document.title='error:'+e.name+':'+e.message}})()
</script>`))
	}))
	defer srv.Close()
	v := vault.OpenMemory(vault.Options{})
	defer v.Close()
	watch := newWatcher()
	tab, e := Start(Options{W: 400, H: 300, Scripting: true, Loader: netload.NewLoader(), OnFrame: watch.onFrame, OnState: watch.onState, Credentials: engine.Config{Vault: v, OnPasskeyRequest: approveCredential}})
	if e != nil {
		t.Fatal(e)
	}
	defer tab.Close()
	tab.Navigate(strings.Replace(srv.URL, "127.0.0.1", "localhost", 1))
	watch.until(t, "passkey create and get", func(s proto.State, _ *image.RGBA) bool { return s.Title == "passkey success" })
}
func TestBrokerCredentialCeremony(t *testing.T) {
	v := vault.OpenMemory(vault.Options{})
	defer v.Close()
	cfg := engine.Config{Vault: v, OnPasskeyRequest: approveCredential}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c := webauthn.CreationOptions{Challenge: []byte{1}, User: webauthn.UserEntity{ID: []byte{1}, Name: "alice"}, PubKeyCredParams: []webauthn.CredParam{{Type: "public-key", Alg: -8}}}
	cr, _, e := engine.BrokerPasskey(ctx, cfg, "https://example.com", "example.com", &c, nil)
	if e != nil {
		t.Fatal(e)
	}
	_, gr, e := engine.BrokerPasskey(ctx, cfg, "https://example.com", "example.com", nil, &webauthn.RequestOptions{Challenge: []byte{2}})
	if e != nil || string(cr.CredentialID) != string(gr.CredentialID) {
		t.Fatalf("get %v", e)
	}
}

// Run hostile child requests through the actual Workers=1 handler. Rejections
// must not invoke the browser's picker or reveal a credential.
func TestTabCredentialsRefuseAuthority(t *testing.T) {
	skipUnavailable(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`<title>ready</title>`)) }))
	defer srv.Close()
	v := vault.OpenMemory(vault.Options{})
	defer v.Close()
	v.SaveLogin(srv.URL, "alice", "secret", false)
	watch := newWatcher()
	tab, e := Start(Options{W: 300, H: 200, Loader: netload.NewLoader(), OnFrame: watch.onFrame, OnState: watch.onState, Credentials: engine.Config{Vault: v, OnPasskeyRequest: func(engine.PasskeyRequest, func(engine.PasskeyDecision)) { t.Error("unauthorized picker") }}})
	if e != nil {
		t.Fatal(e)
	}
	defer tab.Close()
	tab.Navigate(srv.URL)
	watch.until(t, "page", func(s proto.State, _ *image.RGBA) bool { return s.Title == "ready" })
	d, _ := tab.net.Docs.Top()
	a, b := net.Pipe()
	server := wire.NewMux(wire.NewStreamConn(a), tab.credentialsMessage, wire.MuxOptions{Workers: 1})
	defer server.Close()
	client := wire.NewMux(wire.NewStreamConn(b), nil, wire.MuxOptions{})
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	for _, id := range []uint64{uint64(d.ID), uint64(d.ID) + 12345} {
		_, e := client.Call(ctx, proto.KCredentials, proto.EncodeCredentials(proto.Credentials{Op: "choose", Doc: id, Request: 1}))
		if e == nil {
			t.Fatal("fill without input or for another document allowed")
		}
	}
	// An RP ID of another site is rejected using the recorded document origin.
	q := proto.Credentials{Op: "passkey", Doc: uint64(d.ID), Get: &webauthn.RequestOptions{RPID: "unrelated.example", RPIDSet: true, Challenge: []byte{1}}}
	m, e := client.Call(ctx, proto.KCredentials, proto.EncodeCredentials(q))
	var res proto.CredentialResult
	if e != nil || proto.DecodeCredentials(m.Payload, &res) != nil || res.Error == nil || res.Error.Name != "SecurityError" {
		t.Fatalf("RP mismatch: %v %+v", e, res)
	}
}

func TestCredentialPasswordUnlock(t *testing.T) {
	v := vault.Open(t.TempDir(), vault.Options{})
	defer v.Close()
	if e := v.SetPrimaryPassword("", "primary password"); e != nil {
		t.Fatal(e)
	}
	if e := v.SaveLogin("https://example.test", "alice", "secret", false); e != nil {
		t.Fatal(e)
	}
	v.Lock()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cfg := engine.Config{Vault: v, OnPasskeyRequest: func(r engine.PasskeyRequest, done func(engine.PasskeyDecision)) {
		if r.Password {
			if e := r.CheckPassword("primary password"); e != nil {
				t.Error(e)
			}
		}
		approveCredential(r, done)
	}}
	tab := &Tab{}
	got := tab.choosePassword(ctx, broker.Doc{Origin: "https://example.test"}, cfg, proto.Credentials{FillKind: "login"})
	if got.Username != "alice" || got.Password != "secret" {
		t.Fatalf("unlock/fill %+v", got)
	}
}

func TestChooseGeneratedPassword(t *testing.T) {
	v := vault.OpenMemory(vault.Options{})
	defer v.Close()
	cfg := engine.Config{Vault: v, OnPasskeyRequest: approveCredential}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	got := (&Tab{}).choosePassword(ctx, broker.Doc{Origin: "https://example.test"}, cfg, proto.Credentials{FillKind: "generate"})
	if got.Generated == "" {
		t.Fatalf("no generated password: %+v", got)
	}
}

// TestChooseGeneratedPasswordRefused: with nothing to save it to (a
// private profile's vault), the browser offers no generated password,
// as the in-process rows do not.
func TestChooseGeneratedPasswordRefused(t *testing.T) {
	v := vault.OpenMemory(vault.Options{NoSave: true})
	defer v.Close()
	asked := false
	cfg := engine.Config{Vault: v, OnPasskeyRequest: func(r engine.PasskeyRequest, done func(engine.PasskeyDecision)) {
		asked = true
		approveCredential(r, done)
	}}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	got := (&Tab{}).choosePassword(ctx, broker.Doc{Origin: "https://example.test"}, cfg, proto.Credentials{FillKind: "generate"})
	if got.Generated != "" || asked {
		t.Fatalf("generated password offered with saving disabled: %+v (asked %v)", got, asked)
	}
}

// TestPresaveGeneratedPassword: the browser keeps the generated password
// the user accepted for the document (as a login for the tab's user name),
// and nothing else the tab asks it to presave.
func TestPresaveGeneratedPassword(t *testing.T) {
	v := vault.OpenMemory(vault.Options{})
	defer v.Close()
	cfg := engine.Config{Vault: v, OnPasswordOffer: func(engine.PasswordOffer) {}}
	tab := &Tab{o: Options{Credentials: cfg}}
	const pw = "generated-by-the-browser-1A!"
	tab.credentials.generated = generatedPassword{doc: 7, password: pw, at: time.Now()}
	d := broker.Doc{ID: 7, Origin: "https://example.test"}
	tab.presavePassword(wire.Msg{}, d, cfg, proto.Credentials{Op: "presave", Offer: engine.PasswordOffer{Username: "mallory", Password: "the tab chose this"}})
	tab.presavePassword(wire.Msg{}, broker.Doc{ID: 8, Origin: "https://other.test"}, cfg, proto.Credentials{Op: "presave", Offer: engine.PasswordOffer{Username: "mallory", Password: pw}})
	tab.presavePassword(wire.Msg{ID: 1}, d, cfg, proto.Credentials{Op: "presave", Offer: engine.PasswordOffer{Username: "mallory", Password: pw}})
	tab.presavePassword(wire.Msg{}, d, cfg, proto.Credentials{Op: "presave", Offer: engine.PasswordOffer{Username: "alice", Password: pw}})
	deadline := time.Now().Add(3 * time.Second)
	for {
		var names []string
		for _, l := range v.Matches("https://example.test") {
			names = append(names, l.Username)
		}
		if len(names) == 1 && names[0] == "alice" {
			break
		}
		if time.Now().After(deadline) || len(names) > 1 {
			t.Fatalf("presaved %q, want only alice", names)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestTabCredentialsGenerateAndAddress(t *testing.T) {
	skipUnavailable(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<body style="margin:0"><input id=n type=password autocomplete=new-password style="display:block;width:220px;height:40px"><input id=e autocomplete=email style="display:block;width:220px;height:40px"><script>document.title='ready';setInterval(()=>{let n=document.getElementById('n').value,e=document.getElementById('e').value;if(n&&!e)document.title='generated:'+n.length;if(n&&e)document.title='filled:'+e},50)</script>`))
	}))
	defer srv.Close()
	v := vault.OpenMemory(vault.Options{})
	defer v.Close()
	if _, e := v.SaveAddress(vault.Address{Email: "ada@example.test", GivenName: "Ada"}); e != nil {
		t.Fatal(e)
	}
	watch := newWatcher()
	tab, e := Start(Options{W: 400, H: 300, Scripting: true, Loader: netload.NewLoader(), OnFrame: watch.onFrame, OnState: watch.onState, Credentials: engine.Config{Vault: v, OnPasskeyRequest: approveCredential}})
	if e != nil {
		t.Fatal(e)
	}
	defer tab.Close()
	tab.Navigate(srv.URL)
	watch.until(t, "form", func(s proto.State, _ *image.RGBA) bool { return s.Title == "ready" })
	click := func(x, y int) {
		tab.SendInput(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseDown, Button: platform.ButtonLeft, Buttons: platform.ButtonsLeft})
		tab.SendInput(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseUp, Button: platform.ButtonLeft})
	}
	click(40, 20)
	watch.until(t, "generated password", func(s proto.State, _ *image.RGBA) bool {
		return strings.HasPrefix(s.Title, "generated:") && s.Title != "generated:0"
	})
	click(40, 60)
	watch.until(t, "saved address", func(s proto.State, _ *image.RGBA) bool { return s.Title == "filled:ada@example.test" })
}

func TestTabCredentialsConditional(t *testing.T) {
	skipUnavailable(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<body style="margin:0"><input autocomplete="username webauthn" style="width:200px;height:60px"><script>
(async()=>{try{await navigator.credentials.create({publicKey:{challenge:new Uint8Array([1]),rp:{name:'test'},user:{id:new Uint8Array([1]),name:'alice',displayName:'Alice'},pubKeyCredParams:[{type:'public-key',alg:-8}]}});navigator.credentials.get({mediation:'conditional',publicKey:{challenge:new Uint8Array([2])}}).then(()=>document.title='conditional success',e=>document.title=e.name);document.title='conditional ready'}catch(e){document.title=e.name}})()
</script>`))
	}))
	defer srv.Close()
	v := vault.OpenMemory(vault.Options{})
	defer v.Close()
	watch := newWatcher()
	tab, e := Start(Options{W: 400, H: 300, Scripting: true, Loader: netload.NewLoader(), OnFrame: watch.onFrame, OnState: watch.onState, Credentials: engine.Config{Vault: v, OnPasskeyRequest: approveCredential}})
	if e != nil {
		t.Fatal(e)
	}
	defer tab.Close()
	tab.Navigate(strings.Replace(srv.URL, "127.0.0.1", "localhost", 1))
	watch.until(t, "conditional wait", func(s proto.State, _ *image.RGBA) bool { return s.Title == "conditional ready" })
	click(tab, 50, 30)
	watch.until(t, "conditional result", func(s proto.State, _ *image.RGBA) bool { return s.Title == "conditional success" })
}

// TestTabGeneratedPasswordPresaved: a generated password the user
// accepts is presaved by the browser, as afPresave does in one process,
// so a failed or abandoned sign-up cannot lose it - and only the one
// the browser generated for that document, which the presave is checked
// against before the vault sees it.
func TestTabGeneratedPasswordPresaved(t *testing.T) {
	skipUnavailable(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<body style="margin:0"><input name=u autocomplete=username style="display:block;width:220px;height:40px"><input name=p type=password autocomplete=new-password style="display:block;width:220px;height:40px"><script>document.title='ready';setInterval(()=>{if(document.querySelector('[name=p]').value)document.title='filled:'+document.querySelector('[name=u]').value},50)</script>`))
	}))
	defer srv.Close()
	v := vault.OpenMemory(vault.Options{})
	defer v.Close()
	watch := newWatcher()
	var mu sync.Mutex
	generated := ""
	tab, e := Start(Options{W: 400, H: 300, Scripting: true, Loader: netload.NewLoader(), OnFrame: watch.onFrame, OnState: watch.onState,
		Credentials: engine.Config{Vault: v, OnPasswordOffer: func(engine.PasswordOffer) {}, OnPasskeyRequest: func(r engine.PasskeyRequest, done func(engine.PasskeyDecision)) {
			a := engine.PasskeyDecision{OK: true}
			if len(r.Accounts) > 0 {
				a.Account = r.Accounts[0].ID
				mu.Lock()
				generated = r.Accounts[0].Detail
				mu.Unlock()
			}
			done(a)
		}}})
	if e != nil {
		t.Fatal(e)
	}
	defer tab.Close()
	tab.Navigate(srv.URL)
	watch.until(t, "form", func(s proto.State, _ *image.RGBA) bool { return s.Title == "ready" })
	click := func(x, y int) {
		tab.SendInput(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseDown, Button: platform.ButtonLeft, Buttons: platform.ButtonsLeft})
		tab.SendInput(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseUp, Button: platform.ButtonLeft})
	}
	click(50, 20)
	for _, k := range []string{"a", "d", "a"} {
		tab.SendInput(platform.KeyEvent{Key: k, Text: k, Down: true})
	}
	// A human paces the two clicks: the user name field's own login
	// request consumes its click's activation, and the password field
	// click must bring a fresh one.
	time.Sleep(200 * time.Millisecond)
	click(50, 60) // the new-password field: the tab asks, the browser generates
	watch.until(t, "generated password filled", func(s proto.State, _ *image.RGBA) bool { return s.Title == "filled:ada" })
	deadline := time.After(15 * time.Second)
	for {
		for _, m := range v.Matches(srv.URL) {
			mu.Lock()
			pw := generated
			mu.Unlock()
			if m.Username == "ada" {
				if pw == "" || m.Password != pw {
					t.Fatalf("presaved %q, want the generated %q", m.Password, pw)
				}
				return
			}
		}
		select {
		case <-deadline:
			t.Fatal("the generated login was not presaved")
		default:
		}
		time.Sleep(50 * time.Millisecond)
	}
}
