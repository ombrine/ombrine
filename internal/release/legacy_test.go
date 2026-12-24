package release

import (
	"encoding/json"
	"errors"
	"testing"
)

// Files signed before the product was renamed (browser-go payload types
// and product name) are still accepted; new files use the new names.
func TestLegacyPayloadTypes(t *testing.T) {
	if ManifestType == LegacyManifestType || HSTSType == LegacyHSTSType || Product == LegacyProduct {
		t.Fatal("legacy names equal the current ones")
	}
	priv, pub := testKey(t, 7)
	keys := []PublicKey{pub}
	m := testManifest()
	m.Product = LegacyProduct
	mb, _ := json.Marshal(m)
	for _, typ := range []string{ManifestType, LegacyManifestType} {
		env, err := Sign(typ, mb, priv)
		if err != nil {
			t.Fatal(err)
		}
		got, err := OpenManifest(env, keys)
		if err != nil || got.Version != m.Version {
			t.Errorf("manifest signed as %s: %v", typ, err)
		}
		// a manifest is never accepted as an HSTS list, and the reverse
		if _, err := OpenHSTSList(env, keys); !errors.Is(err, ErrWrongType) {
			t.Errorf("manifest %s opened as HSTS list: %v", typ, err)
		}
	}
	l := &HSTSList{Schema: 1, Released: t0, Entries: []HSTSEntry{{Host: "example.com"}}}
	lb, _ := json.Marshal(l)
	for _, typ := range []string{HSTSType, LegacyHSTSType} {
		env, _ := Sign(typ, lb, priv)
		if _, err := OpenHSTSList(env, keys); err != nil {
			t.Errorf("HSTS list signed as %s: %v", typ, err)
		}
		if _, err := OpenManifest(env, keys); !errors.Is(err, ErrWrongType) {
			t.Errorf("HSTS list %s opened as manifest: %v", typ, err)
		}
	}
	// other payload types have no legacy alias (an empty type included)
	env, _ := Sign(LegacyManifestType, mb, priv)
	if _, _, err := Open(env, "t/x", keys, MaxManifestSize); !errors.Is(err, ErrWrongType) {
		t.Errorf("legacy type accepted for t/x: %v", err)
	}
	var e Envelope
	json.Unmarshal(env, &e)
	e.PayloadType = ""
	empty, _ := json.Marshal(e)
	if _, _, err := Open(empty, "t/x", keys, MaxManifestSize); !errors.Is(err, ErrWrongType) {
		t.Errorf("empty type: %v", err)
	}
	m.Product = "other"
	if err := m.Validate(); err == nil {
		t.Error("unknown product accepted")
	}
}
