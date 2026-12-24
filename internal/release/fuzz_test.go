package release

import (
	"encoding/json"
	"testing"

	"browser/internal/fuzzcheck"
)

func manifestSeeds(t testing.TB) (payload, envelope []byte, keys []PublicKey) {
	priv, pub := testKey(t, 3)
	m := testManifest()
	m.HSTSPreload = &DataFile{URL: "https://example.org/h.json", SHA256: sha([]byte("h")), Size: 10, Released: t0}
	payload, _ = json.Marshal(m)
	envelope, _ = Sign(ManifestType, payload, priv)
	return payload, envelope, []PublicKey{pub}
}

// FuzzOpenManifest feeds signed-manifest files: everything up to and
// including the signature check and the payload parse must be bounded.
func FuzzOpenManifest(f *testing.F) {
	payload, env, keys := manifestSeeds(f)
	f.Add(env)
	f.Add(payload)
	f.Add([]byte(`{"payloadType":"` + ManifestType + `","payload":"e30=","signatures":[{"sig":"AAAA"}]}`))
	f.Add([]byte(`[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[`))
	f.Fuzz(func(t *testing.T, b []byte) {
		fuzzcheck.Run(t, func() {
			m, err := OpenManifest(b, keys)
			if err == nil {
				if err := m.Validate(); err != nil {
					t.Fatalf("accepted an invalid manifest: %v", err)
				}
			}
		}, b)
	})
}

// FuzzParseManifest feeds manifest payloads directly (past the
// signature, as if a release key signed garbage).
func FuzzParseManifest(f *testing.F) {
	payload, _, _ := manifestSeeds(f)
	f.Add(payload)
	f.Add([]byte(`{"schema":1,"product":"ombrine","channel":"stable","version":"1.0.0","released":"2026-01-01T00:00:00Z","expires":"2026-02-01T00:00:00Z","assets":[]}`))
	f.Add([]byte(`{"schema":1,"released":"99999-01-01T00:00:00Z"}`))
	f.Fuzz(func(t *testing.T, b []byte) {
		fuzzcheck.Run(t, func() {
			m, err := ParseManifest(b)
			if err != nil {
				return
			}
			for _, a := range m.Assets {
				if a.Name != "" && SafeFileName(a.Name) != a.Name {
					t.Fatalf("unsafe file name %q", a.Name)
				}
			}
		}, b)
	})
}

func FuzzParseHSTSList(f *testing.F) {
	l := &HSTSList{Schema: 1, Released: t0, Entries: []HSTSEntry{{Host: "example.com", IncludeSubdomains: true}, {Host: "dev"}}}
	b, _ := json.Marshal(l)
	f.Add(b)
	priv, pub := testKey(f, 4)
	env, _ := Sign(HSTSType, b, priv)
	f.Add(env)
	keys := []PublicKey{pub}
	f.Fuzz(func(t *testing.T, b []byte) {
		fuzzcheck.Run(t, func() {
			if l, err := ParseHSTSList(b); err == nil {
				for _, e := range l.Entries {
					if !ValidHSTSHost(e.Host) {
						t.Fatalf("accepted host %q", e.Host)
					}
				}
			}
			_, _ = OpenHSTSList(b, keys)
			_, _ = HSTSListFromText(string(b), t0)
		}, b)
	})
}
