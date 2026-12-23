package webapi

// Web Crypto: JSON Web Keys (RFC 7517/7518/8037).

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"strings"

	"browser/js"
)

// jwkKey is a JsonWebKey dictionary (only the members Web Crypto uses).
type jwkKey struct {
	Alg, Crv, D, DP, DQ, E, K, Kty, N, P, Priv, Pub, Q, QI, Use, X, Y string
	has                                                               map[string]bool
	Ext                                                               bool
	KeyOps                                                            []string
	HasOth                                                            bool
}

// jwkStringMembers lists the DOMString members (WebIDL order).
var jwkStringMembers = []string{"alg", "crv", "d", "dp", "dq", "e", "k", "kty", "n", "p", "priv", "pub", "q", "qi", "use", "x", "y"}

func (j *jwkKey) field(name string) *string {
	switch name {
	case "alg":
		return &j.Alg
	case "crv":
		return &j.Crv
	case "d":
		return &j.D
	case "dp":
		return &j.DP
	case "dq":
		return &j.DQ
	case "e":
		return &j.E
	case "k":
		return &j.K
	case "kty":
		return &j.Kty
	case "n":
		return &j.N
	case "p":
		return &j.P
	case "priv":
		return &j.Priv
	case "pub":
		return &j.Pub
	case "q":
		return &j.Q
	case "qi":
		return &j.QI
	case "use":
		return &j.Use
	case "x":
		return &j.X
	case "y":
		return &j.Y
	}
	return nil
}

// jwkFromJS converts a JS value to a JsonWebKey dictionary (members read
// in lexicographic order, as WebIDL does).
func (s *subtleState) jwkFromJS(c *Call, v js.Value) *jwkKey {
	j := &jwkKey{has: map[string]bool{}}
	if v.IsNullish() {
		return j
	}
	o := v.Object()
	if o == nil {
		c.Throw(TypeErr("Failed to execute '%s' on 'SubtleCrypto': Key data must be an object for JWK import", s.method))
	}
	members := []string{"alg", "crv", "d", "dp", "dq", "e", "ext", "k", "key_ops", "kty", "n", "oth", "p", "priv", "pub", "q", "qi", "use", "x", "y"}
	for _, m := range members {
		mv := c.Get(o, m)
		if mv.IsUndefined() {
			continue
		}
		j.has[m] = true
		switch m {
		case "ext":
			j.Ext = s.w.toBool(mv)
		case "key_ops":
			j.KeyOps = []string{}
			c.iterate(mv, 1<<16, func(x js.Value) { j.KeyOps = append(j.KeyOps, s.w.toStr(x)) })
		case "oth":
			j.HasOth = true
			if !mv.IsObject() {
				c.Throw(TypeErr("Failed to execute '%s' on 'SubtleCrypto': JsonWebKey: oth: not a sequence", s.method))
			}
		default:
			*j.field(m) = s.w.toStr(mv)
		}
	}
	return j
}

// parseJWKBytes is "parse a JWK" for unwrapKey.
func parseJWKBytes(b []byte) (*jwkKey, error) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(b, &raw); err != nil || raw == nil {
		return nil, dataErr("The JWK could not be parsed as JSON")
	}
	j := &jwkKey{has: map[string]bool{}}
	for k, v := range raw {
		switch k {
		case "ext":
			if err := json.Unmarshal(v, &j.Ext); err != nil {
				return nil, dataErr("The JWK member \"ext\" must be a boolean")
			}
		case "key_ops":
			if err := json.Unmarshal(v, &j.KeyOps); err != nil || j.KeyOps == nil {
				return nil, dataErr("The JWK member \"key_ops\" must be an array of strings")
			}
		case "oth":
			j.HasOth = true
		default:
			f := j.field(k)
			if f == nil {
				continue
			}
			if err := json.Unmarshal(v, f); err != nil {
				return nil, dataErr("The JWK member \"" + k + "\" must be a string")
			}
		}
		j.has[k] = true
	}
	if !j.has["kty"] {
		return nil, dataErr("The JWK member \"kty\" is missing")
	}
	return j, nil
}

// check performs the checks common to every JWK import: kty, use,
// key_ops and ext.
func (j *jwkKey) check(kty string, usages keyUsages, use string, extractable bool) error {
	if j.Kty != kty {
		return dataErr("The JWK \"kty\" member was not \"" + kty + "\"")
	}
	if usages != 0 && j.has["use"] && j.Use != use {
		return dataErr("The JWK \"use\" member was not \"" + use + "\"")
	}
	if j.has["key_ops"] {
		var ops keyUsages
		for _, op := range j.KeyOps {
			b, ok := usageBit(op)
			if !ok {
				continue
			}
			if ops&b != 0 {
				return dataErr("The \"key_ops\" member of the JWK dictionary contains duplicate usages.")
			}
			ops |= b
		}
		if usages&^ops != 0 {
			return dataErr("The JWK \"key_ops\" member was inconsistent with that specified by the Web Crypto call. The JWK usage must be a superset of those requested")
		}
	}
	if j.has["ext"] && !j.Ext && extractable {
		return dataErr("The JWK \"ext\" member was inconsistent with that specified by the Web Crypto call")
	}
	return nil
}

// checkAlg fails unless alg is absent or equal to want.
func (j *jwkKey) checkAlg(want ...string) error {
	if !j.has["alg"] {
		return nil
	}
	for _, w := range want {
		if j.Alg == w {
			return nil
		}
	}
	return dataErr("The JWK \"alg\" member was not \"" + want[0] + "\"")
}

// bytesOf decodes a required base64url member.
func (j *jwkKey) bytesOf(name string) ([]byte, error) {
	if !j.has[name] {
		return nil, dataErr("The required JWK member \"" + name + "\" was missing")
	}
	return b64urlDecode(*j.field(name), name)
}

func b64urlDecode(s, name string) ([]byte, error) {
	if strings.ContainsAny(s, "+/=") {
		return nil, dataErr("The JWK member \"" + name + "\" could not be base64url decoded or contained padding")
	}
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return nil, dataErr("The JWK member \"" + name + "\" could not be base64url decoded or contained padding")
	}
	return b, nil
}

func b64url(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// jwkOut builds an exported JWK: m plus key_ops and ext, serialized with
// sorted keys (Chromium serializes exported JWKs the same way, so
// wrapKey("jwk") bytes match).
func jwkOut(k *cryptoKey, m map[string]any) (any, error) {
	m["key_ops"] = k.usages.list()
	m["ext"] = k.extractable
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(m); err != nil {
		return nil, opErr("JWK serialization failed")
	}
	return jwkJSON(bytes.TrimRight(buf.Bytes(), "\n")), nil
}
