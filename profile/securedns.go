package profile

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"sync"

	"browser/doh"
	"browser/netload"
)

// Secure DNS (DNS over HTTPS, package doh): the prefs section
// doh.PrefsKey chooses the mode and server; the profile installs the
// matching doh.Resolver on its NetworkState when its first loader is
// configured and replaces it whenever the section changes. Off (the
// default) leaves the system resolver in place.

// secureDNSState is the profile's resolver (Profile.sdns).
type secureDNSState struct {
	once   sync.Once
	mu     sync.Mutex
	closed bool
	res    *doh.Resolver
	err    error  // why the configured secure DNS cannot be used
	raw    []byte // the section last applied
	cancel func()
}

// attachSecureDNS installs the resolver of the prefs and follows them.
func (p *Profile) attachSecureDNS() {
	if p.prefs == nil || p.net == nil {
		return
	}
	p.sdns.once.Do(func() {
		p.applySecureDNS(true)
		cancel := p.prefs.Subscribe(func(c PrefsChange) {
			if c.Extra == doh.PrefsKey || c.Extra == "" {
				p.applySecureDNS(false)
			}
		})
		p.sdns.mu.Lock()
		if p.sdns.closed {
			p.sdns.mu.Unlock()
			cancel()
			return
		}
		p.sdns.cancel = cancel
		p.sdns.mu.Unlock()
	})
}

// applySecureDNS (re)builds the resolver when the section changed.
func (p *Profile) applySecureDNS(first bool) {
	raw := p.prefs.Extra(doh.PrefsKey)
	p.sdns.mu.Lock()
	if p.sdns.closed || (!first && bytes.Equal(raw, p.sdns.raw)) {
		p.sdns.mu.Unlock()
		return
	}
	p.sdns.raw = raw
	prefs := doh.ParsePrefs(raw)
	var res *doh.Resolver
	var nr netload.Resolver
	var cfgErr error
	if prefs.Mode != doh.ModeOff {
		srv, err := prefs.Server()
		if err == nil {
			res, err = doh.New(doh.Config{Mode: prefs.Mode, Server: srv, ECH: !prefs.NoECH, SystemDomains: prefs.SystemDomains})
		}
		cfgErr = err
		switch {
		case res != nil:
			nr = res
		case prefs.Mode == doh.ModeStrict:
			// fail closed: "DNS over HTTPS only" never silently uses the
			// system resolver because the server setting is incomplete
			nr = unusableDNS{srv: srv.Name, err: err}
		}
	}
	old := p.sdns.res
	p.sdns.res, p.sdns.err = res, cfgErr
	if !first || nr != nil {
		// under the lock: concurrent changes install in order
		p.net.SetResolver(nr)
	}
	p.sdns.mu.Unlock()
	if old != nil {
		old.Close()
	}
}

// NetworkState returns the profile's network state with its secure DNS
// resolver and added root certificates installed. The browser's own
// connections for the profile (filter and threat lists, dictionaries,
// the address bar's host check) use it so they follow the same DNS
// policy as its pages.
func (p *Profile) NetworkState() *netload.NetworkState {
	if p == nil || p.net == nil {
		return nil
	}
	p.attachSecureDNS()
	p.attachTrustedCerts()
	return p.net
}

// SecureDNS returns the profile's DNS over HTTPS resolver (nil when off
// or misconfigured; err then says what is missing).
func (p *Profile) SecureDNS() (*doh.Resolver, error) {
	p.sdns.mu.Lock()
	defer p.sdns.mu.Unlock()
	return p.sdns.res, p.sdns.err
}

// unusableDNS fails every lookup (strict mode without a usable server).
type unusableDNS struct {
	srv string
	err error
}

func (u unusableDNS) Resolve(ctx context.Context, host string) (netload.Resolution, error) {
	return netload.Resolution{}, &netload.SecureDNSError{Provider: u.srv, Err: u.err}
}

// ReadExtra reads one feature section of the prefs of the profile in dir
// without opening it (ReadPrefs for doh.PrefsKey and the like); nil if
// absent.
func ReadExtra(dir, key string) json.RawMessage {
	if dir == "" {
		if dir = defaultDirForRead(); dir == "" {
			return nil
		}
	}
	data, err := readFileLimited(filepath.Join(dir, prefsFileName), maxPrefsFile)
	if err != nil || data == nil {
		return nil
	}
	_, _, raw, _ := decodePrefs(data)
	if v, ok := raw[key]; ok && len(v) <= maxExtraBytes {
		return append(json.RawMessage(nil), v...)
	}
	return nil
}

// inheritedSections are the feature sections a private or temporary
// in-memory profile takes from the regular profile: its network trust
// settings, which must not quietly fall back to less (a private window
// going back to the system resolver) or break (an intranet CA missing).
var inheritedSections = []string{doh.PrefsKey, TrustedCertsKey}

// InheritSecureDNS copies the secure DNS settings and the trusted
// certificates of from (the regular profile) into p (a private or
// temporary in-memory profile), whose prefs otherwise start without
// feature sections. Call it before p's first loader.
func (p *Profile) InheritSecureDNS(from *Profile) {
	if from == nil || from.prefs == nil || p.prefs == nil {
		return
	}
	for _, k := range inheritedSections {
		if v := from.prefs.Extra(k); v != nil {
			p.prefs.SetExtra(k, v)
		}
	}
}

// InheritSecureDNSFromDir is InheritSecureDNS from the prefs file of the
// profile in dir ("" for the default profile), which stays closed.
func (p *Profile) InheritSecureDNSFromDir(dir string) {
	if p.prefs == nil {
		return
	}
	for _, k := range inheritedSections {
		if v := ReadExtra(dir, k); v != nil {
			p.prefs.SetExtra(k, v)
		}
	}
}
