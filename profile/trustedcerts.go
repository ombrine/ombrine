package profile

import (
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"sync"

	"browser/netload"
)

// Trusted certificates: certificate authorities the user added in
// about:settings (Advanced > Trusted certificates) for a home lab or an
// intranet. They are kept in the prefs section TrustedCertsKey as PEM and
// installed on the profile's NetworkState (netload/trust.go: added to the
// system roots, never replacing them). Only the settings page (a trusted
// user action) changes them; agents and pages cannot.

// TrustedCertsKey is the prefs section of the added roots.
const TrustedCertsKey = "trustedCerts"

// MaxTrustedCerts bounds the added roots of a profile.
const MaxTrustedCerts = 16

type trustedCertsJSON struct {
	PEM []string `json:"pem"`
}

type trustedCertsState struct {
	once   sync.Once
	mu     sync.Mutex
	closed bool
	cancel func()
}

// parseTrustedCerts decodes the section, skipping bad entries.
func parseTrustedCerts(raw json.RawMessage) []*x509.Certificate {
	var tc trustedCertsJSON
	if len(raw) == 0 || json.Unmarshal(raw, &tc) != nil {
		return nil
	}
	var out []*x509.Certificate
	for _, s := range tc.PEM {
		if cs, err := netload.ParsePEMCertificates([]byte(s)); err == nil && len(cs) == 1 && len(out) < MaxTrustedCerts {
			out = append(out, cs[0])
		}
	}
	return out
}

// TrustedCertificates returns the profile's added roots.
func (p *Profile) TrustedCertificates() []*x509.Certificate {
	if p.prefs == nil {
		return nil
	}
	return parseTrustedCerts(p.prefs.Extra(TrustedCertsKey))
}

func (p *Profile) saveTrustedCerts(cs []*x509.Certificate) error {
	var tc trustedCertsJSON
	for _, c := range cs {
		tc.PEM = append(tc.PEM, string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.Raw})))
	}
	if len(tc.PEM) == 0 {
		return p.prefs.SetExtra(TrustedCertsKey, nil)
	}
	b, err := json.Marshal(tc)
	if err != nil {
		return err
	}
	return p.prefs.SetExtra(TrustedCertsKey, b)
}

// AddTrustedCertificates adds the certificates of a PEM bundle to the
// profile's trusted roots and returns how many were new.
func (p *Profile) AddTrustedCertificates(pemData []byte) (int, error) {
	if p.prefs == nil {
		return 0, errors.New("profile: no settings")
	}
	add, err := netload.ParsePEMCertificates(pemData)
	if err != nil {
		return 0, err
	}
	cur := p.TrustedCertificates()
	seen := map[string]bool{}
	for _, c := range cur {
		seen[netload.CertFingerprint(c)] = true
	}
	n := 0
	for _, c := range add {
		fp := netload.CertFingerprint(c)
		if seen[fp] {
			continue
		}
		if len(cur) >= MaxTrustedCerts {
			return n, errors.New("too many trusted certificates")
		}
		seen[fp] = true
		cur = append(cur, c)
		n++
	}
	if n == 0 {
		return 0, nil
	}
	return n, p.saveTrustedCerts(cur)
}

// RemoveTrustedCertificate removes the added root with the SHA-256
// fingerprint fp (netload.CertFingerprint).
func (p *Profile) RemoveTrustedCertificate(fp string) error {
	if p.prefs == nil {
		return nil
	}
	cur := p.TrustedCertificates()
	out := cur[:0]
	for _, c := range cur {
		if netload.CertFingerprint(c) != fp {
			out = append(out, c)
		}
	}
	return p.saveTrustedCerts(out)
}

// attachTrustedCerts installs the added roots on the profile's network
// state and follows changes.
func (p *Profile) attachTrustedCerts() {
	if p.prefs == nil || p.net == nil {
		return
	}
	p.tcerts.once.Do(func() {
		p.tcerts.mu.Lock()
		closed := p.tcerts.closed
		p.tcerts.mu.Unlock()
		if closed {
			return
		}
		if cs := p.TrustedCertificates(); len(cs) > 0 {
			p.net.SetExtraRoots(cs)
		}
		cancel := p.prefs.Subscribe(func(c PrefsChange) {
			if c.Extra == TrustedCertsKey {
				p.net.SetExtraRoots(p.TrustedCertificates())
			}
		})
		p.tcerts.mu.Lock()
		if p.tcerts.closed {
			p.tcerts.mu.Unlock()
			cancel()
			return
		}
		p.tcerts.cancel = cancel
		p.tcerts.mu.Unlock()
	})
}
