package engine

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/html"
	"browser/profile/vault"
)

// vpAnswerer stands in for the browser's primary-password prompt: it
// tries its passwords in order through CheckPassword, then confirms (or
// cancels when none was right). With hold set it never answers.
type vpAnswerer struct {
	mu   sync.Mutex
	pws  []string
	hold bool
	reqs []PasskeyRequest
}

func (a *vpAnswerer) set(pws ...string) {
	a.mu.Lock()
	a.pws, a.hold = pws, false
	a.mu.Unlock()
}

func (a *vpAnswerer) last() (PasskeyRequest, int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.reqs) == 0 {
		return PasskeyRequest{}, 0
	}
	return a.reqs[len(a.reqs)-1], len(a.reqs)
}

func (a *vpAnswerer) hook(r PasskeyRequest, decide func(PasskeyDecision)) {
	a.mu.Lock()
	a.reqs = append(a.reqs, r)
	pws, hold := a.pws, a.hold
	a.mu.Unlock()
	if hold {
		return
	}
	go func() {
		for _, pw := range pws {
			if r.CheckPassword(pw) == nil {
				decide(PasskeyDecision{OK: true})
				return
			}
		}
		decide(PasskeyDecision{})
	}()
}

func docText0(d *Doc) string {
	if b := d.Document().Body(); b != nil {
		return b.TextContent()
	}
	return ""
}

func newVPPage(t *testing.T) (*testPage, *vault.Vault, *vpAnswerer) {
	v := vault.Open(t.TempDir(), vault.Options{Iterations: 100000})
	if err := v.SetPrimaryPassword("", "correct horse"); err != nil {
		t.Fatal(err)
	}
	if err := v.SaveLogin("https://example.com", "yuri", "vp-secret-7", false); err != nil {
		t.Fatal(err)
	}
	a := &vpAnswerer{}
	tp := newTestPage(t, false, func(c *Config) { c.Vault = v; c.OnPasskeyRequest = a.hook })
	tp.load("about:passwords")
	return tp, v, a
}

// TestVaultPromptNoPasswordFieldInPage: about:passwords never has a
// field for the primary password once one is set, and a "pp" value in
// the form is ignored.
func TestVaultPromptNoPasswordFieldInPage(t *testing.T) {
	tp, v, a := newVPPage(t)
	src := func() string {
		var s string
		tp.do(func(d *Doc) { s = html.SerializeChildren(&d.Document().Node) })
		return s
	}
	if s := src(); strings.Contains(s, `name="pp"`) || strings.Contains(s, `name="old"`) || strings.Contains(s, "current-password") {
		t.Fatal("primary password field in the page")
	}
	v.Lock()
	tp.load("about:passwords")
	if s := src(); strings.Contains(s, `type="password"`) || !strings.Contains(docText(tp), "browser's prompt") {
		t.Fatalf("locked page: %q", docText(tp))
	}
	a.mu.Lock()
	a.hold = true
	a.mu.Unlock()
	postFromPage(tp, "about:passwords", map[string]string{"do": "unlock", "pp": "correct horse", "token": formToken(tp)})
	if st, _ := v.State(); st != vault.StateLocked {
		t.Fatal("the page's pp field unlocked the vault")
	}
	r, n := a.last()
	if n != 1 || r.Kind != PasskeyPrimary || !r.Password || r.Origin != "about:passwords" || r.Title != "Unlock saved passwords" {
		t.Fatalf("prompt %+v", r)
	}
	if !strings.Contains(docText(tp), "browser's prompt") {
		t.Fatalf("page does not point to the prompt: %q", docText(tp))
	}
	// leaving the page closes the prompt
	tp.load("about:blank")
	select {
	case <-r.Cancel:
	case <-time.After(testTimeout):
		t.Fatal("prompt not closed after leaving about:passwords")
	}
}

// TestVaultPromptRevealGrant: the reveal is shown once, on the grant
// load; reload and a replayed grant URL show the masked list.
func TestVaultPromptRevealGrant(t *testing.T) {
	tp, _, a := newVPPage(t)
	a.set("correct horse")
	postFromPage(tp, "about:passwords", map[string]string{"do": "reveal", "confirm": "on", "token": formToken(tp)})
	tp.waitFor("revealed", func(d *Doc) bool { return strings.Contains(html.SerializeChildren(&d.Document().Node), "vp-secret-7") })
	grant := tp.url()
	if !strings.Contains(grant, "grant=") {
		t.Fatalf("grant URL %q", grant)
	}
	tp.Reload()
	tp.idle()
	if strings.Contains(docText(tp), "vp-secret-7") {
		t.Fatal("reload revealed again")
	}
	navFromPage(tp, grant)
	if strings.Contains(docText(tp), "vp-secret-7") || !strings.Contains(docText(tp), "expired") {
		t.Fatalf("replayed grant: %q", docText(tp))
	}
	// too many wrong passwords
	a.set("a", "b", "c", "d", "e", "f", "g")
	postFromPage(tp, "about:passwords", map[string]string{"do": "reveal", "confirm": "on", "token": formToken(tp)})
	tp.waitFor("refused", func(d *Doc) bool { return strings.Contains(docText0(d), "Too many wrong primary passwords") })
}

// TestVaultPromptExportAndChange: export and the primary-password change
// take the current password from the prompt.
func TestVaultPromptExportAndChange(t *testing.T) {
	tp, v, a := newVPPage(t)
	out := filepath.Join(t.TempDir(), "out.csv")
	a.set("correct horse")
	postFromPage(tp, "about:passwords", map[string]string{"do": "export", "path": out, "confirm": "on", "token": formToken(tp)})
	tp.waitFor("exported", func(d *Doc) bool { return strings.Contains(docText0(d), "Exported 1 password") })
	if data, err := os.ReadFile(out); err != nil || !strings.Contains(string(data), "vp-secret-7") {
		t.Fatalf("export: %v", err)
	}
	postFromPage(tp, "about:passwords", map[string]string{"do": "setpp", "new": "battery staple", "new2": "battery stapler", "token": formToken(tp)})
	if !strings.Contains(docText(tp), "do not match") {
		t.Fatalf("mismatch: %q", docText(tp))
	}
	postFromPage(tp, "about:passwords", map[string]string{"do": "setpp", "new": "battery staple", "new2": "battery staple", "token": formToken(tp)})
	tp.waitFor("changed", func(d *Doc) bool { return strings.Contains(docText0(d), "Primary password set") })
	if v.CheckPrimaryPassword("battery staple") != nil {
		t.Fatal("primary password not changed")
	}
}

// TestVaultPromptNeedsBrowserWindow: without the browser's prompt (no
// UI) the primary password cannot be entered at all.
func TestVaultPromptNeedsBrowserWindow(t *testing.T) {
	v := vault.Open(t.TempDir(), vault.Options{Iterations: 100000})
	if err := v.SetPrimaryPassword("", "correct horse"); err != nil {
		t.Fatal(err)
	}
	v.Lock()
	tp := newTestPage(t, false, func(c *Config) { c.Vault = v })
	tp.load("about:passwords")
	postFromPage(tp, "about:passwords", map[string]string{"do": "unlock", "pp": "correct horse", "token": formToken(tp)})
	if st, _ := v.State(); st != vault.StateLocked || !strings.Contains(docText(tp), "browser window") {
		t.Fatalf("state %v: %q", st, docText(tp))
	}
}
