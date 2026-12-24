package engine

import (
	"context"
	"strings"
	"sync"
	"time"
	"unicode"
	"weak"

	"browser/netload"
	"browser/profile/vault"
)

// HTTP authentication prompts (Basic, Digest; netload/httpauth_fetch.go
// decides which requests may ask and answers what it can without the
// user). The page's prompter runs on the network goroutine of the
// request that was challenged; it rate-limits, fills saved credentials
// from the vault, asks an automation observer or the UI
// (Config.OnAuthPrompt), and offers to save credentials the server
// accepted.
//
// Abuse limits, per page: one dialog at a time (prompts for the same
// server and realm share it, at most authMaxWaiting others wait), at most
// authPerMinute dialogs a minute, and after the user cancels a server's
// prompt it stays quiet for authCancelQuiet unless the user navigates
// (address bar, reload): a server or page answering every cancel with a
// new challenge cannot lock the tab in a dialog loop.

// AuthRequest asks the UI for HTTP authentication credentials
// (Config.OnAuthPrompt).
type AuthRequest struct {
	netload.AuthPrompt
	// Password is a saved password for Username (the vault's exact-origin
	// login), to fill in; "" if none.
	Password string
	// Closed is closed when no answer is needed any more (the navigation
	// or document went away, the page closed): the handler must return.
	Closed <-chan struct{}
}

// AuthResult answers an AuthRequest.
type AuthResult struct {
	Username, Password string
	OK                 bool // false: cancelled
}

// AgentAuthObserver may be implemented by an AgentObserver (MCP) to
// answer the page's HTTP authentication prompts while it drives the
// page; handled=false falls back to Config.OnAuthPrompt. It runs on a
// network goroutine and must return when r.Closed closes.
type AgentAuthObserver interface {
	AgentAuth(r AuthRequest) (res AuthResult, handled bool)
}

// Prompt limits per page.
const (
	authMaxWaiting  = 4
	authPerMinute   = 8
	authCancelQuiet = 20 * time.Second
	authMaxRealm    = 200 // runes of the realm shown or logged
)

// pageAuth is a page's prompt state (Page.httpAuth).
type pageAuth struct {
	mu      sync.Mutex
	slot    chan struct{} // held while a dialog is shown
	waiting int
	shared  map[string]*authShare // in-flight prompt by server+realm
	recent  []time.Time           // dialogs shown in the last minute
	quiet   map[string]time.Time  // server+realm -> no prompts until
	warned  time.Time             // last "suppressed" console message
}

type authShare struct {
	done chan struct{}
	ans  netload.AuthAnswer
}

func authKey(ap *netload.AuthPrompt) string {
	k := ap.Origin + "\x00" + ap.Realm
	if ap.Proxy {
		k = "proxy\x00" + k
	}
	return k
}

// userNavigated lifts the quiet periods: the user asked for a page
// (address bar, reload, history), so its prompt may show again.
func (a *pageAuth) userNavigated() {
	a.mu.Lock()
	a.quiet = nil
	a.mu.Unlock()
}

// authContext adds the page's prompter to ctx (agentapi.go
// agentContext; webapi network requests: webapi_glue.go).
func (p *Page) authContext(ctx context.Context) context.Context {
	// (a weak reference, like the document contexts' values: see
	// withCSPDoc)
	wp := weak.Make(p)
	return netload.WithAuthPrompter(ctx, func(ctx context.Context, ap *netload.AuthPrompt) netload.AuthAnswer {
		if p := wp.Value(); p != nil {
			return p.httpAuthPrompt(ctx, ap)
		}
		return netload.AuthAnswer{}
	})
}

// httpAuthPrompt is the page's netload.AuthPrompter.
func (p *Page) httpAuthPrompt(ctx context.Context, ap *netload.AuthPrompt) netload.AuthAnswer {
	a := &p.httpAuth
	key := authKey(ap)
	now := time.Now()
	a.mu.Lock()
	if a.slot == nil {
		a.slot = make(chan struct{}, 1)
	}
	if until, ok := a.quiet[key]; ok && now.Before(until) {
		a.mu.Unlock()
		p.authSuppressed(ap, "the user cancelled it")
		return netload.AuthAnswer{}
	}
	if sh := a.shared[key]; sh != nil {
		a.mu.Unlock()
		select {
		case <-sh.done:
			ans := sh.ans
			ans.Accepted = nil
			return ans
		case <-ctx.Done():
			return netload.AuthAnswer{}
		case <-p.quit:
			return netload.AuthAnswer{}
		}
	}
	keep := a.recent[:0]
	for _, t := range a.recent {
		if now.Sub(t) < time.Minute {
			keep = append(keep, t)
		}
	}
	a.recent = keep
	if len(a.recent) >= authPerMinute || a.waiting >= authMaxWaiting {
		a.mu.Unlock()
		p.authSuppressed(ap, "too many prompts")
		return netload.AuthAnswer{}
	}
	sh := &authShare{done: make(chan struct{})}
	if a.shared == nil {
		a.shared = map[string]*authShare{}
	}
	a.shared[key] = sh
	a.waiting++
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		delete(a.shared, key)
		a.waiting--
		a.mu.Unlock()
		close(sh.done)
	}()

	select {
	case a.slot <- struct{}{}:
	case <-ctx.Done():
		return netload.AuthAnswer{}
	case <-p.quit:
		return netload.AuthAnswer{}
	}
	defer func() { <-a.slot }()
	a.mu.Lock()
	a.recent = append(a.recent, time.Now())
	a.mu.Unlock()

	ans := p.authAsk(ctx, ap)
	if !ans.OK && ctx.Err() == nil {
		a.mu.Lock()
		if a.quiet == nil {
			a.quiet = map[string]time.Time{}
		}
		if len(a.quiet) < 64 {
			a.quiet[key] = time.Now().Add(authCancelQuiet)
		}
		a.mu.Unlock()
	}
	sh.ans = ans
	return ans
}

// authAsk asks the automation observer or the UI.
func (p *Page) authAsk(ctx context.Context, ap *netload.AuthPrompt) netload.AuthAnswer {
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() { // the page closing ends the prompt too
		select {
		case <-p.quit:
			cancel()
		case <-cctx.Done():
		}
	}()
	req := AuthRequest{AuthPrompt: *ap, Closed: cctx.Done()}
	v := p.cfg.Vault
	if ap.Proxy {
		v = nil // proxy credentials are not site logins
	}
	if v != nil {
		req.Username, req.Password = savedAuthLogin(v, ap.Origin, ap.Username)
		if ap.Failed {
			req.Password = "" // the saved one was just rejected, or the typed one
		}
	}
	var res AuthResult
	handled := false
	if ao, ok := p.agentObserver().(AgentAuthObserver); ok {
		res, handled = ao.AgentAuth(req)
	}
	if !handled {
		if p.cfg.OnAuthPrompt == nil {
			p.authSuppressed(ap, "this window cannot show prompts")
			return netload.AuthAnswer{}
		}
		res = p.cfg.OnAuthPrompt(req)
	}
	if !res.OK || ctx.Err() != nil {
		return netload.AuthAnswer{}
	}
	ans := netload.AuthAnswer{Username: res.Username, Password: res.Password, OK: true}
	if v != nil && res.Password != "" {
		origin, user, pass := ap.Origin, res.Username, res.Password
		ans.Accepted = func() {
			p.post("autofill", func() { p.authOfferSave(v, origin, user, pass) })
		}
	}
	return ans
}

// savedAuthLogin returns the saved login to fill for origin: the one for
// user if given, else the most recently used exact-origin login.
func savedAuthLogin(v *vault.Vault, origin, user string) (string, string) {
	for _, m := range v.Matches(origin) {
		if m.Kind != vault.MatchExact {
			continue
		}
		if user == "" || m.Username == user {
			return m.Username, m.Password
		}
	}
	return user, ""
}

// authOfferSave offers to save (or update) credentials the server
// accepted, through the password manager's offer (autofill.go).
func (p *Page) authOfferSave(v *vault.Vault, origin, user, pass string) {
	kind, old := v.Classify(origin, user, pass)
	switch kind {
	case vault.OfferSave:
		p.afEmit(PasswordOffer{Origin: origin, Username: user, Password: pass})
	case vault.OfferUpdate:
		p.afEmit(PasswordOffer{Origin: origin, Username: user, Password: pass, Update: true, OldUsername: old.Username})
	}
}

// authSuppressed logs a prompt that was not shown (rate-limited at one
// message per 10 s, so a storm does not flood the console either).
func (p *Page) authSuppressed(ap *netload.AuthPrompt, why string) {
	a := &p.httpAuth
	a.mu.Lock()
	if time.Since(a.warned) < 10*time.Second {
		a.mu.Unlock()
		return
	}
	a.warned = time.Now()
	a.mu.Unlock()
	what := "HTTP authentication requested by " + ap.Origin
	if ap.Proxy {
		what = "Proxy authentication requested by " + ap.Origin
	}
	if r := AuthRealmText(ap.Realm); r != "" {
		what += " (realm \"" + r + "\")"
	}
	msg := what + " was not prompted for: " + why + "."
	if why == "this window cannot show prompts" && !ap.Proxy {
		msg += " Navigate to a URL with credentials (scheme://user:password@host/) instead."
	}
	p.post("console", func() { p.console("warning", msg) })
}

// AuthRealmText returns a realm for display: control and bidi formatting
// characters removed, at most authMaxRealm runes.
func AuthRealmText(s string) string {
	var b strings.Builder
	n := 0
	for _, r := range s {
		if n >= authMaxRealm {
			b.WriteString("…")
			break
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) || r == '\u200e' || r == '\u200f' || r == '\u061c' || r == '\u2028' || r == '\u2029' {
			continue
		}
		b.WriteRune(r)
		n++
	}
	return strings.TrimSpace(b.String())
}
