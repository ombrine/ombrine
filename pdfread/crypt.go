package pdfread

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/md5"
	"crypto/rc4"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/binary"
	"fmt"
)

// Standard security handler (PDF 32000-1 7.6.3, ISO 32000-2 7.6.4):
// RC4 40-128 bit (V1/V2, R2/R3), crypt filters with RC4 or AES-128
// (V4, R4), AES-256 (V5, R5 and R6).

type cryptMethod uint8

const (
	cmNone cryptMethod = iota
	cmRC4
	cmAESV2
	cmAESV3
)

type security struct {
	key        []byte
	stm, str   cryptMethod
	eff        cryptMethod // embedded file streams (/EFF)
	locked     bool        // no key: only /EFF or /Crypt-filtered streams are encrypted
	filters    map[Name]cryptMethod
	encRef     Ref // the Encrypt dictionary itself is never decrypted
	encryptMD  bool
	keyLenByte int
}

var passwordPad = []byte{
	0x28, 0xBF, 0x4E, 0x5E, 0x4E, 0x75, 0x8A, 0x41, 0x64, 0x00, 0x4E, 0x56, 0xFF, 0xFA, 0x01, 0x08,
	0x2E, 0x2E, 0x00, 0xB6, 0xD0, 0x68, 0x3E, 0x80, 0x2F, 0x0C, 0xA9, 0xFE, 0x64, 0x53, 0x69, 0x7A,
}

func padPassword(pw []byte) []byte {
	out := make([]byte, 32)
	n := copy(out, pw)
	copy(out[n:], passwordPad)
	return out
}

func (d *Document) setupSecurity(password string) error {
	encObj := d.trailer["Encrypt"]
	encRef, _ := encObj.(Ref)
	enc := d.Dict(encObj) // not decrypted: d.crypt is still nil
	if enc == nil {
		return fmt.Errorf("%w: bad Encrypt dictionary", ErrEncrypt)
	}
	if f := enc.Name("Filter"); f != "Standard" {
		return fmt.Errorf("%w: security handler %q", ErrEncrypt, f)
	}
	v, _ := d.Int(enc["V"])
	r, _ := d.Int(enc["R"])
	length := 40
	if l, ok := d.Int(enc["Length"]); ok && l >= 40 && l <= 256 && l%8 == 0 {
		length = l
	}
	o, _ := d.Resolve(enc["O"]).(String)
	u, _ := d.Resolve(enc["U"]).(String)
	pv, _ := d.Int(enc["P"])
	p := uint32(int32(pv))
	encMD := true
	if b, ok := d.Resolve(enc["EncryptMetadata"]).(bool); ok {
		encMD = b
	}
	var id0 []byte
	if ids := d.Array(d.trailer["ID"]); len(ids) > 0 {
		if s, ok := d.Resolve(ids[0]).(String); ok {
			id0 = []byte(s)
		}
	}
	sec := &security{encRef: encRef, encryptMD: encMD, filters: map[Name]cryptMethod{"Identity": cmNone}}
	switch v {
	case 1, 2:
		sec.stm, sec.str = cmRC4, cmRC4
		if v == 1 {
			length = 40
		}
	case 4, 5:
		cf := d.Dict(enc["CF"])
		for name, fo := range cf {
			fd := d.Dict(fo)
			switch d.Name(fd["CFM"]) {
			case "V2":
				sec.filters[name] = cmRC4
				if l, ok := d.Int(fd["Length"]); ok && v == 4 {
					// Length is in bytes here (some writers use bits)
					if l >= 5 && l <= 16 {
						length = l * 8
					} else if l >= 40 && l <= 128 && l%8 == 0 {
						length = l
					}
				}
			case "AESV2":
				sec.filters[name] = cmAESV2
				if v == 4 {
					length = 128
				}
			case "AESV3":
				sec.filters[name] = cmAESV3
			default:
				sec.filters[name] = cmNone
			}
		}
		sec.stm = sec.filterMethod(d.Name(enc["StmF"]))
		sec.str = sec.filterMethod(d.Name(enc["StrF"]))
		sec.eff = sec.stm
		if n := d.Name(enc["EFF"]); n != "" {
			sec.eff = sec.filterMethod(n)
		}
	default:
		return fmt.Errorf("%w: V=%d", ErrEncrypt, v)
	}
	if v == 5 || r >= 5 {
		length = 256
	}
	sec.keyLenByte = length / 8
	if r < 5 && sec.keyLenByte > 16 {
		// RC4/AESV2 keys come from a 16-byte MD5 digest (Algorithm 2);
		// a larger /Length (V=2 Length=256) would slice past it.
		sec.keyLenByte = 16
	}
	// Streams and strings in the clear (/StmF and /StrF /Identity: only
	// embedded files are encrypted, /AuthEvent /EFOpen): the document
	// opens without its password, as in Poppler and PDFium; streams that
	// need the key then fail to decode with ErrPassword.
	openLocked := func(why error) error {
		if sec.stm != cmNone || sec.str != cmNone {
			return why
		}
		d.warn("encrypted attachments are not readable: %v", why)
		sec.locked = true
		d.crypt = sec
		return nil
	}
	var key []byte
	var ok bool
	if r >= 5 {
		oe, _ := d.Resolve(enc["OE"]).(String)
		ue, _ := d.Resolve(enc["UE"]).(String)
		for _, pw := range uniqPasswords(password) {
			if key, ok = aes256Key(r, []byte(pw), []byte(o), []byte(u), []byte(oe), []byte(ue)); ok {
				break
			}
		}
	} else {
		if r < 2 || len(o) < 32 || len(u) < 16 {
			return openLocked(fmt.Errorf("%w: bad R/O/U", ErrEncrypt))
		}
		for _, pw := range uniqPasswords(password) {
			if key, ok = rc4UserKey(r, sec.keyLenByte, []byte(pw), []byte(o), []byte(u), p, id0, encMD); ok {
				break
			}
			if key, ok = rc4OwnerKey(r, sec.keyLenByte, []byte(pw), []byte(o), []byte(u), p, id0, encMD); ok {
				break
			}
		}
	}
	if !ok {
		return openLocked(ErrPassword)
	}
	sec.key = key
	d.crypt = sec
	return nil
}

func uniqPasswords(pw string) []string {
	if len(pw) > 127 {
		pw = pw[:127]
	}
	if pw == "" {
		return []string{""}
	}
	return []string{"", pw}
}

func (s *security) filterMethod(n Name) cryptMethod {
	if n == "" {
		return cmNone // default /Identity
	}
	if m, ok := s.filters[n]; ok {
		return m
	}
	return cmNone
}

// rc4FileKey is Algorithm 2.
func rc4FileKey(r, n int, pw, o []byte, p uint32, id0 []byte, encMD bool) []byte {
	h := md5.New()
	h.Write(padPassword(pw))
	h.Write(o[:32])
	var pb [4]byte
	binary.LittleEndian.PutUint32(pb[:], p)
	h.Write(pb[:])
	h.Write(id0)
	if r >= 4 && !encMD {
		h.Write([]byte{0xff, 0xff, 0xff, 0xff})
	}
	sum := h.Sum(nil)
	if r >= 3 {
		for i := 0; i < 50; i++ {
			s := md5.Sum(sum[:n])
			sum = s[:]
		}
	}
	if n > len(sum) {
		n = len(sum)
	}
	return sum[:n]
}

func rc4UserKey(r, n int, pw, o, u []byte, p uint32, id0 []byte, encMD bool) ([]byte, bool) {
	if r == 2 {
		n = 5
	}
	key := rc4FileKey(r, n, pw, o, p, id0, encMD)
	if r == 2 {
		c, _ := rc4.NewCipher(key)
		out := make([]byte, 32)
		c.XORKeyStream(out, passwordPad)
		return key, bytes.Equal(out, u[:min(32, len(u))])
	}
	h := md5.New()
	h.Write(passwordPad)
	h.Write(id0)
	x := h.Sum(nil)
	for i := 0; i < 20; i++ {
		k := make([]byte, len(key))
		for j := range key {
			k[j] = key[j] ^ byte(i)
		}
		c, _ := rc4.NewCipher(k)
		c.XORKeyStream(x, x)
	}
	return key, bytes.Equal(x[:16], u[:16])
}

// rc4OwnerKey is Algorithm 7: recover the user password from O with the
// owner password, then authenticate it.
func rc4OwnerKey(r, n int, pw, o, u []byte, p uint32, id0 []byte, encMD bool) ([]byte, bool) {
	if r == 2 {
		n = 5
	}
	sum := md5.Sum(padPassword(pw))
	k := sum[:]
	if r >= 3 {
		for i := 0; i < 50; i++ {
			s := md5.Sum(k)
			k = s[:]
		}
	}
	k = k[:n]
	user := append([]byte(nil), o[:32]...)
	if r == 2 {
		c, _ := rc4.NewCipher(k)
		c.XORKeyStream(user, user)
	} else {
		for i := 19; i >= 0; i-- {
			kk := make([]byte, len(k))
			for j := range k {
				kk[j] = k[j] ^ byte(i)
			}
			c, _ := rc4.NewCipher(kk)
			c.XORKeyStream(user, user)
		}
	}
	// user is the padded user password; strip the padding for re-use
	return rc4UserKey(r, n, unpadPassword(user), o, u, p, id0, encMD)
}

func unpadPassword(b []byte) []byte {
	for i := 0; i < len(b); i++ {
		if bytes.HasPrefix(passwordPad, b[i:]) || bytes.HasPrefix(b[i:], passwordPad[:min(len(passwordPad), len(b)-i)]) {
			return b[:i]
		}
	}
	return b
}

// aes256Key authenticates pw as the user or owner password (R5/R6)
// and returns the file key.
func aes256Key(r int, pw, o, u, oe, ue []byte) ([]byte, bool) {
	if len(u) < 48 || len(o) < 48 {
		return nil, false
	}
	if len(pw) > 127 {
		pw = pw[:127]
	}
	// user password
	if bytes.Equal(hash2B(r, pw, u[32:40], nil), u[:32]) && len(ue) >= 32 {
		k := hash2B(r, pw, u[40:48], nil)
		return aesNoIV(k, ue[:32]), true
	}
	// owner password
	if bytes.Equal(hash2B(r, pw, o[32:40], u[:48]), o[:32]) && len(oe) >= 32 {
		k := hash2B(r, pw, o[40:48], u[:48])
		return aesNoIV(k, oe[:32]), true
	}
	return nil, false
}

func aesNoIV(key, data []byte) []byte {
	b, err := aes.NewCipher(key)
	if err != nil {
		return nil
	}
	out := make([]byte, len(data))
	cipher.NewCBCDecrypter(b, make([]byte, 16)).CryptBlocks(out, data)
	return out
}

// hash2B is the R6 hash (ISO 32000-2 Algorithm 2.B); for R5 it is plain
// SHA-256.
func hash2B(r int, pw, salt, udata []byte) []byte {
	h := sha256.New()
	h.Write(pw)
	h.Write(salt)
	h.Write(udata)
	k := h.Sum(nil)
	if r < 6 {
		return k
	}
	round := 0
	for {
		k1 := make([]byte, 0, 64*(len(pw)+len(k)+len(udata)))
		for j := 0; j < 64; j++ {
			k1 = append(k1, pw...)
			k1 = append(k1, k...)
			k1 = append(k1, udata...)
		}
		b, _ := aes.NewCipher(k[:16])
		e := make([]byte, len(k1))
		cipher.NewCBCEncrypter(b, k[16:32]).CryptBlocks(e, k1)
		sum := 0
		for _, c := range e[:16] {
			sum += int(c)
		}
		switch sum % 3 {
		case 0:
			s := sha256.Sum256(e)
			k = s[:]
		case 1:
			s := sha512.Sum384(e)
			k = s[:]
		case 2:
			s := sha512.Sum512(e)
			k = s[:]
		}
		round++
		if round >= 64 && int(e[len(e)-1]) <= round-32 {
			break
		}
		if round > 2000 { // the algorithm ends long before; never loop forever
			break
		}
	}
	return k[:32]
}

// objectKey derives the per-object key (Algorithm 1).
func (s *security) objectKey(ref Ref, m cryptMethod) []byte {
	if m == cmAESV3 {
		return s.key
	}
	h := md5.New()
	h.Write(s.key)
	h.Write([]byte{byte(ref.Num), byte(ref.Num >> 8), byte(ref.Num >> 16), byte(ref.Gen), byte(ref.Gen >> 8)})
	if m == cmAESV2 {
		h.Write([]byte("sAlT"))
	}
	k := h.Sum(nil)
	n := min(len(s.key)+5, 16)
	return k[:n]
}

func (s *security) decryptBytes(data []byte, ref Ref, m cryptMethod) []byte {
	switch m {
	case cmRC4:
		c, err := rc4.NewCipher(s.objectKey(ref, m))
		if err != nil {
			return data
		}
		out := make([]byte, len(data))
		c.XORKeyStream(out, data)
		return out
	case cmAESV2, cmAESV3:
		if len(data) < 16 {
			return nil
		}
		b, err := aes.NewCipher(s.objectKey(ref, m))
		if err != nil {
			return data
		}
		iv := data[:16]
		body := data[16:]
		body = body[:len(body)/16*16]
		out := make([]byte, len(body))
		cipher.NewCBCDecrypter(b, iv).CryptBlocks(out, body)
		// PKCS#5 padding (tolerate a missing or broken one)
		if n := len(out); n > 0 {
			pad := int(out[n-1])
			if pad >= 1 && pad <= 16 && pad <= n {
				okPad := true
				for _, c := range out[n-pad:] {
					if int(c) != pad {
						okPad = false
						break
					}
				}
				if okPad {
					out = out[:n-pad]
				}
			}
		}
		return out
	}
	return data
}

// decryptObject decrypts the strings in o (an object of indirect object
// ref). Bounded by the parser's nesting limit.
func (s *security) decryptObject(o Object, ref Ref) Object {
	if ref == s.encRef || s.str == cmNone {
		return o
	}
	return s.decryptStrings(o, ref, 0)
}

func (s *security) decryptStrings(o Object, ref Ref, depth int) Object {
	if depth > maxNesting+2 {
		return o
	}
	switch v := o.(type) {
	case String:
		return String(s.decryptBytes([]byte(v), ref, s.str))
	case Array:
		out := make(Array, len(v))
		for i, e := range v {
			out[i] = s.decryptStrings(e, ref, depth+1)
		}
		return out
	case Dict:
		out := make(Dict, len(v))
		for k, e := range v {
			out[k] = s.decryptStrings(e, ref, depth+1)
		}
		return out
	}
	return o
}

// streamMethod returns how stream s is encrypted.
func (d *Document) streamMethod(s *Stream) cryptMethod {
	c := d.crypt
	if c == nil || s.plain || s.ref.Num == 0 || s.ref == c.encRef {
		return cmNone
	}
	switch d.Name(s.Dict["Type"]) {
	case "XRef":
		return cmNone
	case "Metadata":
		if !c.encryptMD {
			return cmNone
		}
	}
	m := c.stm
	if d.Name(s.Dict["Type"]) == "EmbeddedFile" {
		m = c.eff
	}
	// an explicit /Crypt filter selects the crypt filter
	filters := filterList(d, s.Dict)
	for _, f := range filters {
		if f.name == "Crypt" {
			n := d.Name(f.parms["Name"])
			if n == "" {
				n = "Identity"
			}
			return c.filterMethod(n)
		}
	}
	return m
}
