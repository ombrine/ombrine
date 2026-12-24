package ui

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"browser/assistant"
	"browser/internal/i18n"
	"browser/platform/keyring"
	"browser/profile"
)

// AI assistant (package assistant): the run's assistant state shared by
// its windows: settings (prefs extra section "assistant"), the encrypted
// API key store and cached model lists. The side panel of each window is
// in assistant_panel.go, a run of the agent loop in assistant_run.go, the
// about:settings section in assistant_settings.go and the window-scoped
// tool host in assistant_host.go. The assistant is off until the user
// configures a provider; nothing is sent anywhere before that.

const assistPrefsKey = "assistant"

type assistApp struct {
	a    *app
	prof *profile.Profile

	mu     sync.Mutex
	keys   *assistant.KeyStore // nil until loaded
	keysCh chan struct{}       // closed when keys is set
	opened bool
	chats  *assistant.ChatStore // saved chats (assistant_extras.go)
	chatN  int                  // cached count (-1: unknown)
}

var assistReg struct {
	mu     sync.Mutex
	byProf map[*profile.Profile]*assistApp
}

// testAssistKeyring replaces the OS keyring in tests (nil: keyring.Open).
var testAssistKeyring func() assistant.Protector

// assistAppFor returns the assistant state of profile prof (one per
// profile: the regular profile and the private windows' profile).
func assistAppFor(a *app, prof *profile.Profile) *assistApp {
	if prof == nil {
		return nil
	}
	assistReg.mu.Lock()
	defer assistReg.mu.Unlock()
	if assistReg.byProf == nil {
		assistReg.byProf = map[*profile.Profile]*assistApp{}
	}
	if x := assistReg.byProf[prof]; x != nil {
		return x
	}
	x := &assistApp{a: a, prof: prof, keysCh: make(chan struct{})}
	assistReg.byProf[prof] = x
	return x
}

// releaseAssistApp drops the assistant state of prof when the run of a
// ends (or its private windows' profile goes away): the entry holds the
// run, its windows and their pages.
func releaseAssistApp(a *app, prof *profile.Profile) {
	assistReg.mu.Lock()
	if x := assistReg.byProf[prof]; x != nil && x.a == a {
		delete(assistReg.byProf, prof)
	}
	assistReg.mu.Unlock()
}

// lookupAssistApp returns the assistant state of a regular profile
// (about:settings); nil for private windows' profiles.
func lookupAssistApp(prof *profile.Profile) *assistApp {
	if prof == nil {
		return nil
	}
	assistReg.mu.Lock()
	x := assistReg.byProf[prof]
	assistReg.mu.Unlock()
	if x != nil {
		return x
	}
	if aa := lookupAgentApp(prof); aa != nil && aa.a != nil && aa.a.prof == prof {
		return assistAppFor(aa.a, prof)
	}
	return nil
}

// settings reads the stored settings.
func (x *assistApp) settings() assistant.Settings {
	return readAssistSettings(x.prof.Prefs())
}

func readAssistSettings(ps *profile.PrefStore) assistant.Settings {
	if ps == nil {
		return assistant.Settings{}
	}
	return assistant.ParseSettings(ps.Extra(assistPrefsKey))
}

func writeAssistSettings(ps *profile.PrefStore, s assistant.Settings) error {
	if ps == nil {
		return errors.New("no profile")
	}
	b, err := s.Marshal()
	if err != nil {
		return err
	}
	return ps.SetExtra(assistPrefsKey, json.RawMessage(b))
}

// openKeys starts loading the key store in the background (the keyring
// may show an unlock prompt).
func (x *assistApp) openKeys() {
	x.mu.Lock()
	if x.opened {
		x.mu.Unlock()
		return
	}
	x.opened = true
	x.mu.Unlock()
	go func() {
		var ks *assistant.KeyStore
		if x.prof.InMemory() {
			ks = assistant.NewMemoryKeyStore()
		} else {
			var prot assistant.Protector
			if testAssistKeyring != nil {
				prot = testAssistKeyring()
			} else if p, err := keyring.Open(); err == nil && p != nil {
				prot = p
			}
			ks = assistant.OpenKeyStore(x.prof.Dir(), prot)
		}
		x.mu.Lock()
		x.keys = ks
		x.mu.Unlock()
		close(x.keysCh)
		x.changed() // panels showing "Loading…" repaint
	}()
}

// keyStore returns the key store, waiting up to d for it to load (nil if
// it is not ready).
func (x *assistApp) keyStore(d time.Duration) *assistant.KeyStore {
	x.openKeys()
	if d > 0 {
		t := time.NewTimer(d)
		select {
		case <-x.keysCh:
		case <-t.C:
		}
		t.Stop()
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.keys
}

// key returns the API key of provider id ("" if none or not loaded).
func (x *assistApp) key(id string) string {
	ks := x.keyStore(5 * time.Second)
	if ks == nil {
		return ""
	}
	k, _ := ks.Get(id)
	return k
}

// configured reports whether a usable provider exists (the assistant is
// off otherwise).
func (x *assistApp) configured(s assistant.Settings) bool {
	for _, p := range s.Providers {
		pre := assistant.PresetByID(p.Preset)
		if pre == nil {
			continue
		}
		if !pre.NeedsKey {
			return true
		}
		if ks := x.keyStore(0); ks != nil && ks.Has(p.ID) {
			return true
		}
	}
	return false
}

// refreshModels fetches provider id's model list and stores it.
func (x *assistApp) refreshModels(ctx context.Context, id string) (int, error) {
	s := x.settings()
	pc, ok := s.Provider(id)
	if !ok {
		return 0, errors.New(i18n.T("assistant_app.unknown_provider", "unknown provider"))
	}
	pc = x.withHeaders(pc)
	lister, err := assistant.ModelLister(pc, x.key(id))
	if err != nil {
		return 0, err
	}
	ms, err := lister.ListModels(ctx)
	if err != nil {
		return 0, err
	}
	var ids []string
	for _, m := range ms {
		ids = append(ids, m.ID)
	}
	if len(ids) == 0 {
		return 0, errors.New(i18n.T("assistant_app.no_models", "the provider returned no chat models"))
	}
	ids = pc.OrderModels(ids)
	// re-read: the settings may have changed meanwhile
	s = x.settings()
	for i := range s.Providers {
		if s.Providers[i].ID == id {
			s.Providers[i].Models = ids
		}
	}
	return len(ids), writeAssistSettings(x.prof.Prefs(), s)
}

// modelChoices lists "provider/model" choices for the panel's picker.
type modelChoice struct {
	provider, model, label string
}

func (x *assistApp) modelChoices(s assistant.Settings) []modelChoice {
	var out []modelChoice
	for _, p := range s.Providers {
		name := p.DisplayName()
		for _, m := range p.ModelList() {
			out = append(out, modelChoice{provider: p.ID, model: m, label: name + " · " + m})
			if len(out) >= 400 {
				return out
			}
		}
	}
	return out
}

// defaultChoice is the model new chats use.
func (x *assistApp) defaultChoice(s assistant.Settings) (modelChoice, bool) {
	cs := x.modelChoices(s)
	for _, c := range cs {
		if c.provider == s.DefaultProvider && (s.DefaultModel == "" || c.model == s.DefaultModel) {
			return c, true
		}
	}
	if s.DefaultProvider != "" && s.DefaultModel != "" {
		if p, ok := s.Provider(s.DefaultProvider); ok {
			return modelChoice{provider: p.ID, model: s.DefaultModel, label: p.DisplayName() + " · " + s.DefaultModel}, true
		}
	}
	if len(cs) > 0 {
		return cs[0], true
	}
	return modelChoice{}, false
}

// providerName is a provider's display name ("" if unknown).
func providerName(s assistant.Settings, id string) string {
	if p, ok := s.Provider(id); ok {
		return p.DisplayName()
	}
	return ""
}

// providerHost is the host requests go to (shown in the privacy note).
func providerHost(s assistant.Settings, id string) string {
	p, ok := s.Provider(id)
	if !ok {
		return ""
	}
	b := p.Base()
	b = strings.TrimPrefix(strings.TrimPrefix(b, "https://"), "http://")
	if i := strings.IndexByte(b, '/'); i >= 0 {
		b = b[:i]
	}
	return b
}

// withHeaders fills in a custom provider's secret header values (stored
// like its key).
func (x *assistApp) withHeaders(pc assistant.ProviderConfig) assistant.ProviderConfig {
	if len(pc.SecretHeaders) > 0 {
		pc.HeaderValues = assistant.ParseHeaderValues(x.key(assistant.HeaderKeyID(pc.ID)))
	}
	return pc
}
