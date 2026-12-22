package webapi

import (
	"context"
	"math/rand"
	"testing"
	"time"
)

// TestSubtleMalformedImports feeds random and mutated key data to every
// import path: errors are fine, panics and hangs are not.
func TestSubtleMalformedImports(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	params := []*algParams{
		{name: algAESGCM}, {name: algAESKW}, {name: algHMAC, hash: algSHA256}, {name: algHKDF}, {name: algPBKDF2},
		{name: algRSAPSS, hash: algSHA256}, {name: algRSAOAEP, hash: algSHA1},
		{name: algECDSA, namedCurve: "P-256"}, {name: algECDH, namedCurve: "P-521"},
		{name: algEd25519}, {name: algX25519},
	}
	// valid exports to mutate
	var seeds [][]byte
	for _, g := range []*algParams{
		{name: algRSASSA, hash: algSHA256, modulusLength: 1024, publicExponent: []byte{1, 0, 1}},
		{name: algECDSA, namedCurve: "P-384"}, {name: algEd25519}, {name: algX25519},
	} {
		u := useSign | useVerify
		if g.name == algX25519 {
			u = useDeriveBits
		}
		res, err := doGenerate(g, true, u)
		if err != nil {
			t.Fatalf("generate %s: %v", g.name, err)
		}
		kp := res.(keyPair)
		for _, f := range []string{"spki", "pkcs8"} {
			k := kp.pub
			if f == "pkcs8" {
				k = kp.priv
			}
			b, err := doExport(f, k)
			if err != nil {
				t.Fatalf("export %s %s: %v", g.name, f, err)
			}
			seeds = append(seeds, b.([]byte))
		}
	}
	deadline := time.Now().Add(20 * time.Second)
	for i := 0; i < 3000 && time.Now().Before(deadline); i++ {
		var data []byte
		if i%2 == 0 {
			data = make([]byte, rng.Intn(200))
			rng.Read(data)
		} else {
			s := seeds[rng.Intn(len(seeds))]
			data = append([]byte{}, s...)
			switch rng.Intn(3) {
			case 0:
				data = data[:rng.Intn(len(data))]
			case 1:
				for j := 0; j < 1+rng.Intn(4); j++ {
					data[rng.Intn(len(data))] ^= byte(1 + rng.Intn(255))
				}
			case 2:
				data = append(data, data...)
			}
		}
		p := params[rng.Intn(len(params))]
		for _, f := range []string{"raw", "spki", "pkcs8"} {
			k, err := doImport(p, f, data, nil, false, 0)
			if err == nil && k == nil {
				t.Fatalf("nil key without error")
			}
		}
	}
	for _, s := range []string{"", "{", "null", "[]", `{"kty":1}`, `{"kty":"RSA","n":"AQAB","e":"AQAB","d":"AQ"}`, `{"kty":"EC","crv":"P-256","x":"","y":""}`, `{"kty":"oct","k":"` + string(make([]byte, 10)) + `"}`, `{"kty":"OKP","crv":"X25519","x":"AAAA","oth":[]}`} {
		j, err := parseJWKBytes([]byte(s))
		if err != nil {
			continue
		}
		for _, p := range params {
			doImport(p, "jwk", nil, j, false, 0)
		}
	}
}

// TestSubtleBounds checks the documented limits.
func TestSubtleBounds(t *testing.T) {
	ctx := context.Background()
	key := &cryptoKey{typ: keySecret, secret: []byte("pw"), alg: keyAlgorithm{name: algPBKDF2}}
	p := &algParams{name: algPBKDF2, hash: algSHA256, salt: []byte("s"), iterations: subtleMaxPBKDF2Iterations + 1}
	if _, err := doDeriveBits(ctx, p, key, 256, true); err == nil {
		t.Error("PBKDF2 iteration bound not enforced")
	}
	p.iterations = 1000
	if _, err := doDeriveBits(ctx, p, key, 8*subtleMaxPBKDF2Bytes+8, true); err == nil {
		t.Error("PBKDF2 length bound not enforced")
	}
	// a canceled context stops PBKDF2
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	p.iterations = 50_000_000
	start := time.Now()
	if _, err := doDeriveBits(cctx, p, key, 256, true); err == nil {
		t.Error("canceled PBKDF2 succeeded")
	}
	if d := time.Since(start); d > time.Second {
		t.Errorf("canceled PBKDF2 took %v", d)
	}
	if _, err := doGenerate(&algParams{name: algRSAPSS, hash: algSHA256, modulusLength: 8200, publicExponent: []byte{1, 0, 1}}, true, useSign); err == nil {
		t.Error("RSA modulus bound not enforced")
	}
	if _, err := doGenerate(&algParams{name: algHMAC, hash: algSHA256, length: subtleMaxHMACBits + 1, hasLength: true}, true, useSign); err == nil {
		t.Error("HMAC length bound not enforced")
	}
}
