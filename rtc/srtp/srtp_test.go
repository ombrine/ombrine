package srtp

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"strings"
	"testing"

	"browser/rtc"
)

func unhex(t testing.TB, s string) []byte {
	t.Helper()
	s = strings.Map(func(r rune) rune {
		if r == ' ' || r == '\n' || r == '\t' {
			return -1
		}
		return r
	}, s)
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// RFC 3711 appendix B.3: key derivation.
func TestKDFVectorRFC3711(t *testing.T) {
	mk := unhex(t, "E1F97A0D3E018BE0D64FA32C06DE4139")
	ms := unhex(t, "0EC675AD498AFEEBB6960B3AABE6")
	b, _ := aes.NewCipher(mk)
	enc := make([]byte, 16)
	kdf(b, ms, labelRTPEnc, enc)
	if want := unhex(t, "C61E7A93744F39EE10734AFE3FF7A087"); !bytes.Equal(enc, want) {
		t.Errorf("cipher key %x, want %x", enc, want)
	}
	salt := make([]byte, 14)
	kdf(b, ms, labelRTPSalt, salt)
	if want := unhex(t, "30CBBC08863D8C85D49DB34A9AE1"); !bytes.Equal(salt, want) {
		t.Errorf("cipher salt %x, want %x", salt, want)
	}
	auth := make([]byte, 94)
	kdf(b, ms, labelRTPAuth, auth)
	want := unhex(t, `CEBE321F6FF7716B6FD4AB49AF256A15 6D38BAA48F0A0ACF3C34E2359E6CDBCE
		E049646C43D9327AD175578EF7227098 6371C10C9A369AC2F94A8C5FBCDDDC25
		6D6E919A48B610EF17C2041E47403576 6B68642C59BBFC2F34DB60DBDFB2`)
	if !bytes.Equal(auth, want) {
		t.Errorf("auth key %x, want %x", auth, want)
	}
}

// RFC 3711 appendix B.2: AES-CM keystream, first and last blocks of the
// 65282-block segment.
func TestAESCMKeystreamRFC3711(t *testing.T) {
	b, _ := aes.NewCipher(unhex(t, "2B7E151628AED2A6ABF7158809CF4F3C"))
	k := &keys{block: b}
	copy(k.salt[:], unhex(t, "F0F1F2F3F4F5F6F7F8F9FAFBFCFD"))
	k.setCTR(0, 0)
	ks := make([]byte, 65282*16)
	k.ctrXOR(ks)
	check := func(block int, want string) {
		t.Helper()
		if got := ks[block*16 : block*16+16]; !bytes.Equal(got, unhex(t, want)) {
			t.Errorf("block %d: %x, want %s", block, got, want)
		}
	}
	check(0, "E03EAD0935C95E80E166B16DD92B4EB4")
	check(1, "D23513162B02D0F72A43A2FE4A5F97AB")
	check(2, "41E95B3BB0A2E8DD477901E4FCA894C0")
	check(0xfeff, "EC8CDF7398607CB0F2D21675EA9EA1E4")
	check(0xff00, "362B7C3C6773516318A077D7FC5073AE")
	check(0xff01, "6A2CC3787889374FBEB4C81B17BA6C44")
}

// sessionWithSessionKeys builds a session whose tx and rx directions use
// the given session (not master) keys, for the RFC 7714 vectors.
func sessionWithSessionKeys(t *testing.T, profile uint16, key, salt []byte) *Session {
	t.Helper()
	s := &Session{profile: profile, aead: true, rtpTag: 16, lim: Limits{}.withDefaults()}
	for _, d := range []*direction{&s.tx, &s.rx} {
		for _, k := range []*keys{&d.rtp, &d.rtcp} {
			b, err := aes.NewCipher(key)
			if err != nil {
				t.Fatal(err)
			}
			g, _ := cipher.NewGCM(b)
			k.gcm = g
			copy(k.gsalt[:], salt)
		}
	}
	s.txS.init(16)
	s.txC.init(16)
	s.rxS.init(16)
	s.rxC.init(16)
	return s
}

const rfc7714RTP = "8040f17b 8041f8d3 5501a0b2 47616c6c 69612065 7374206f 6d6e6973 20646976 69736120 696e2070 61727465 73207472 6573"
const rfc7714RTCP = "81c8000d 4d617273 4e545031 4e545032 52545020 0000042a 0000e930 4c756e61 deadbeef deadbeef deadbeef deadbeef deadbeef"

func TestGCMVectorsRFC7714(t *testing.T) {
	salt := unhex(t, "517569642070726f2071756f")
	k128 := unhex(t, "000102030405060708090a0b0c0d0e0f")
	k256 := unhex(t, "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f")
	cases := []struct {
		name      string
		profile   uint16
		key       []byte
		srtp      string
		srtcp     string // E=1, index 0x5d4
		srtcpTagd string // E=0 (tagged only)
	}{
		{"128", AEAD_AES_128_GCM, k128,
			"8040f17b 8041f8d3 5501a0b2 f24de3a3 fb34de6c acba861c 9d7e4bca be633bd5 0d294e6f 42a5f47a 51c7d19b 36de3adf 8833899d 7f27beb1 6a9152cf 765ee439 0cce",
			"81c8000d 4d617273 63e94885 dcdab67c a727d766 2f6b7e99 7ff5c0f7 6c06f32d c676a5f1 730d6fda 4ce09b46 86303ded 0bb9275b c84aa458 96cf4d2f c5abf872 45d9eade 800005d4",
			"81c8000d 4d617273 4e545031 4e545032 52545020 0000042a 0000e930 4c756e61 deadbeef deadbeef deadbeef deadbeef deadbeef 841dd968 3dd78ec9 2ae58790 125f62b3 000005d4"},
		{"256", AEAD_AES_256_GCM, k256,
			"8040f17b 8041f8d3 5501a0b2 32b1de78 a822fe12 ef9f78fa 332e33aa b1801238 9a58e2f3 b50b2a02 76ffae0f 1ba63799 b87b7aa3 db36dfff d6b0f9bb 7878d7a7 6c13",
			"81c8000d 4d617273 d50ae4d1 f5ce5d30 4ba297e4 7d470c28 2c3ece5d bffe0a50 a2eaa5c1 110555be 8415f658 c61de047 6f1b6fad 1d1eb30c 4446839f 57ff6f6c b26ac3be 800005d4",
			"81c8000d 4d617273 4e545031 4e545032 52545020 0000042a 0000e930 4c756e61 deadbeef deadbeef deadbeef deadbeef deadbeef 91db4afb feee5a97 8fab4393 ed2615fe 000005d4"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := sessionWithSessionKeys(t, c.profile, c.key, salt)
			plain := unhex(t, rfc7714RTP)
			got, err := s.ProtectRTP(nil, plain)
			if err != nil || !bytes.Equal(got, unhex(t, c.srtp)) {
				t.Fatalf("ProtectRTP = %x, %v\nwant %s", got, err, c.srtp)
			}
			dec, err := s.UnprotectRTP(nil, unhex(t, c.srtp))
			if err != nil || !bytes.Equal(dec, plain) {
				t.Fatalf("UnprotectRTP = %x, %v", dec, err)
			}
			// SRTCP: the vector uses index 0x5d4.
			s.txC.add(0x4d617273)
			st := s.txC.get(0x4d617273)
			st.index, st.used = 0x5d3, true
			rtcp := unhex(t, rfc7714RTCP)
			got, err = s.ProtectRTCP(nil, rtcp)
			if err != nil || !bytes.Equal(got, unhex(t, c.srtcp)) {
				t.Fatalf("ProtectRTCP = %x, %v\nwant %s", got, err, c.srtcp)
			}
			dec, err = s.UnprotectRTCP(nil, unhex(t, c.srtcp))
			if err != nil || !bytes.Equal(dec, rtcp) {
				t.Fatalf("UnprotectRTCP = %x, %v", dec, err)
			}
			// Tagged-only (E=0) packet; a fresh session so the index is new.
			s2 := sessionWithSessionKeys(t, c.profile, c.key, salt)
			dec, err = s2.UnprotectRTCP(nil, unhex(t, c.srtcpTagd))
			if err != nil || !bytes.Equal(dec, rtcp) {
				t.Fatalf("UnprotectRTCP(E=0) = %x, %v", dec, err)
			}
			bad := unhex(t, c.srtcpTagd)
			bad[10] ^= 1
			if _, err := sessionWithSessionKeys(t, c.profile, c.key, salt).UnprotectRTCP(nil, bad); !errors.Is(err, ErrAuth) {
				t.Fatalf("tampered E=0 packet: %v", err)
			}
		})
	}
}

// libsrtp's srtp_driver reference packets for AES_CM_128_HMAC_SHA1_80
// (master key and salt from RFC 3711 B.3), checked independently against
// a straightforward implementation below.
func TestAESCMHMACReference(t *testing.T) {
	mk := unhex(t, "E1F97A0D3E018BE0D64FA32C06DE4139")
	ms := unhex(t, "0EC675AD498AFEEBB6960B3AABE6")
	s, err := NewSession(AES128_CM_HMAC_SHA1_80, mk, ms, mk, ms, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	plain := unhex(t, "800f1234decafbadcafebabe abababababababababababababababab")
	got, err := s.ProtectRTP(nil, plain)
	if err != nil {
		t.Fatal(err)
	}
	want := unhex(t, "800f1234decafbadcafebabe 4e55dc4ce79978d88ca4d215949d2402 b78d6acc99ea179b8dbb")
	if !bytes.Equal(got, want) {
		t.Errorf("SRTP = %x\nwant  %x", got, want)
	}
	if ref := refProtectRTP(t, mk, ms, plain, 0); !bytes.Equal(got, ref) {
		t.Errorf("SRTP = %x\nref   %x", got, ref)
	}
	dec, err := s.UnprotectRTP(nil, got)
	if err != nil || !bytes.Equal(dec, plain) {
		t.Fatalf("unprotect: %x %v", dec, err)
	}
	rtcp := unhex(t, "81c8000bcafebabe abababababababababababababababab")
	gotc, err := s.ProtectRTCP(nil, rtcp)
	if err != nil {
		t.Fatal(err)
	}
	if ref := refProtectRTCP(t, mk, ms, rtcp, 0); !bytes.Equal(gotc, ref) {
		t.Errorf("SRTCP = %x\nref    %x", gotc, ref)
	}
	decc, err := s.UnprotectRTCP(nil, gotc)
	if err != nil || !bytes.Equal(decc, rtcp) {
		t.Fatalf("unprotect rtcp: %x %v", decc, err)
	}
}

// refProtectRTP is a direct transcription of RFC 3711 with crypto/cipher's
// CTR mode, used to cross-check the zero-allocation implementation.
func refProtectRTP(t *testing.T, mk, ms, pkt []byte, roc uint32) []byte {
	b, _ := aes.NewCipher(mk)
	ek, sk, ak := make([]byte, 16), make([]byte, 14), make([]byte, 20)
	kdf(b, ms, 0, ek)
	kdf(b, ms, 2, sk)
	kdf(b, ms, 1, ak)
	h, _ := rtpHeaderLen(pkt)
	idx := uint64(roc)<<16 | uint64(pkt[2])<<8 | uint64(pkt[3])
	iv := make([]byte, 16)
	copy(iv, sk)
	for i := 0; i < 4; i++ {
		iv[4+i] ^= pkt[8+i]
	}
	for i := 0; i < 6; i++ {
		iv[8+i] ^= byte(idx >> (40 - 8*i))
	}
	eb, _ := aes.NewCipher(ek)
	out := append([]byte(nil), pkt...)
	cipher.NewCTR(eb, iv).XORKeyStream(out[h:], out[h:])
	m := hmac.New(sha1.New, ak)
	m.Write(out)
	m.Write([]byte{byte(roc >> 24), byte(roc >> 16), byte(roc >> 8), byte(roc)})
	return append(out, m.Sum(nil)[:10]...)
}

func refProtectRTCP(t *testing.T, mk, ms, pkt []byte, index uint32) []byte {
	b, _ := aes.NewCipher(mk)
	ek, sk, ak := make([]byte, 16), make([]byte, 14), make([]byte, 20)
	kdf(b, ms, 3, ek)
	kdf(b, ms, 5, sk)
	kdf(b, ms, 4, ak)
	iv := make([]byte, 16)
	copy(iv, sk)
	for i := 0; i < 4; i++ {
		iv[4+i] ^= pkt[4+i]
		iv[10+i] ^= byte(index >> (24 - 8*i))
	}
	eb, _ := aes.NewCipher(ek)
	out := append([]byte(nil), pkt...)
	cipher.NewCTR(eb, iv).XORKeyStream(out[8:], out[8:])
	e := index | 1<<31
	out = append(out, byte(e>>24), byte(e>>16), byte(e>>8), byte(e))
	m := hmac.New(sha1.New, ak)
	m.Write(out)
	return append(out, m.Sum(nil)[:10]...)
}

var allProfiles = []uint16{AES128_CM_HMAC_SHA1_80, AES128_CM_HMAC_SHA1_32, AEAD_AES_128_GCM, AEAD_AES_256_GCM}

func pair(t testing.TB, profile uint16, l Limits) (a, b *Session) {
	t.Helper()
	kl, sl := KeyLen(profile)
	k1, s1, k2, s2 := make([]byte, kl), make([]byte, sl), make([]byte, kl), make([]byte, sl)
	for i := range k1 {
		k1[i], k2[i] = byte(i+1), byte(0x80+i)
	}
	for i := range s1 {
		s1[i], s2[i] = byte(0x40+i), byte(0xc0+i)
	}
	a, err := NewSession(profile, k1, s1, k2, s2, l)
	if err != nil {
		t.Fatal(err)
	}
	b, err = NewSession(profile, k2, s2, k1, s1, l)
	if err != nil {
		t.Fatal(err)
	}
	return a, b
}

func rtpPacket(ssrc uint32, seq uint16, payload int) []byte {
	p := make([]byte, 12+payload)
	p[0], p[1] = 0x80, 96
	p[2], p[3] = byte(seq>>8), byte(seq)
	put32(p[8:], ssrc)
	for i := 12; i < len(p); i++ {
		p[i] = byte(i * 7)
	}
	return p
}

func TestRoundTripAllProfiles(t *testing.T) {
	for _, prof := range allProfiles {
		t.Run(ProfileName(prof), func(t *testing.T) {
			a, b := pair(t, prof, Limits{})
			ovRTP, ovRTCP := Overhead(prof)
			for i := 0; i < 100; i++ {
				// With CSRCs and a header extension.
				p := rtpPacket(0x1234, uint16(65500+i), i*13)
				p[0] |= 0x12 // X + 2 CSRCs
				p = append(p[:12], append([]byte{0, 0, 0, 1, 0, 0, 0, 2, 0xbe, 0xde, 0, 1, 0x10, 0xaa, 0, 0}, p[12:]...)...)
				enc, err := a.ProtectRTP(nil, p)
				if err != nil || len(enc) != len(p)+ovRTP {
					t.Fatalf("protect %d: %v len %d", i, err, len(enc))
				}
				dec, err := b.UnprotectRTP(nil, enc)
				if err != nil || !bytes.Equal(dec, p) {
					t.Fatalf("unprotect %d: %v", i, err)
				}
				rtcp := []byte{0x80, 200, 0, 1, 0, 0, 0x12, 0x34, byte(i), 1, 2, 3}
				encc, err := a.ProtectRTCP(nil, rtcp)
				if err != nil || len(encc) != len(rtcp)+ovRTCP {
					t.Fatalf("protect rtcp %d: %v", i, err)
				}
				decc, err := b.UnprotectRTCP(nil, encc)
				if err != nil || !bytes.Equal(decc, rtcp) {
					t.Fatalf("unprotect rtcp %d: %v", i, err)
				}
				if _, err := b.UnprotectRTCP(nil, encc); !errors.Is(err, ErrReplay) {
					t.Fatalf("rtcp replay accepted: %v", err)
				}
			}
			if roc, ok := b.ROC(0x1234); !ok || roc != 1 {
				t.Errorf("ROC after wrap = %d %v, want 1", roc, ok)
			}
		})
	}
}

func TestInPlace(t *testing.T) {
	for _, prof := range allProfiles {
		a, b := pair(t, prof, Limits{})
		p := rtpPacket(7, 1, 100)
		want := append([]byte(nil), p...)
		buf := make([]byte, len(p), len(p)+32)
		copy(buf, p)
		enc, err := a.ProtectRTP(buf[:0], buf)
		if err != nil || &enc[0] != &buf[0] {
			t.Fatalf("%s: in-place protect: %v", ProfileName(prof), err)
		}
		dec, err := b.UnprotectRTP(enc[:0], enc)
		if err != nil || !bytes.Equal(dec, want) || &dec[0] != &buf[0] {
			t.Fatalf("%s: in-place unprotect: %v", ProfileName(prof), err)
		}
		c := []byte{0x81, 201, 0, 7, 0, 0, 0, 7, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24, 25, 26, 27, 28, 29, 30, 31, 32}
		wantc := append([]byte(nil), c...)
		cbuf := make([]byte, len(c), len(c)+32)
		copy(cbuf, c)
		encc, err := a.ProtectRTCP(cbuf[:0], cbuf)
		if err != nil {
			t.Fatal(err)
		}
		decc, err := b.UnprotectRTCP(encc[:0], encc)
		if err != nil || !bytes.Equal(decc, wantc) {
			t.Fatalf("%s: in-place rtcp: %v", ProfileName(prof), err)
		}
	}
}

func TestTamperAndReplay(t *testing.T) {
	for _, prof := range allProfiles {
		a, b := pair(t, prof, Limits{})
		enc, _ := a.ProtectRTP(nil, rtpPacket(9, 100, 50))
		for i := range enc {
			bad := append([]byte(nil), enc...)
			bad[i] ^= 0x40
			if _, err := b.UnprotectRTP(nil, bad); err == nil {
				t.Fatalf("%s: flipped byte %d accepted", ProfileName(prof), i)
			}
		}
		if _, err := b.UnprotectRTP(nil, enc); err != nil {
			t.Fatalf("%s: %v", ProfileName(prof), err)
		}
		if _, err := b.UnprotectRTP(nil, enc); !errors.Is(err, ErrReplay) {
			t.Fatalf("%s: replay: %v", ProfileName(prof), err)
		}
		// Truncations never panic and never authenticate.
		for n := 0; n < len(enc); n++ {
			if _, err := b.UnprotectRTP(nil, enc[:n]); err == nil {
				t.Fatalf("%s: truncated to %d accepted", ProfileName(prof), n)
			}
			if _, err := b.UnprotectRTCP(nil, enc[:n]); err == nil {
				t.Fatalf("%s: rtcp truncated to %d accepted", ProfileName(prof), n)
			}
		}
		st := b.Stats()
		if st.AuthFailures == 0 || st.Replays == 0 || st.RTPUnprotected != 1 {
			t.Errorf("%s: stats %+v", ProfileName(prof), st)
		}
	}
}

func TestReplayWindow(t *testing.T) {
	a, b := pair(t, AEAD_AES_128_GCM, Limits{RTPReplayWindow: 1024})
	var pkts [][]byte
	for i := 0; i < 3000; i++ {
		e, _ := a.ProtectRTP(nil, rtpPacket(5, uint16(i), 4))
		pkts = append(pkts, e)
	}
	if _, err := b.UnprotectRTP(nil, pkts[2000]); err != nil {
		t.Fatal(err)
	}
	// 1023 behind the top: accepted once; 1024 behind: too old.
	if _, err := b.UnprotectRTP(nil, pkts[2000-1023]); err != nil {
		t.Fatalf("edge of window: %v", err)
	}
	if _, err := b.UnprotectRTP(nil, pkts[2000-1023]); !errors.Is(err, ErrReplay) {
		t.Fatalf("replay at edge: %v", err)
	}
	if _, err := b.UnprotectRTP(nil, pkts[2000-1024]); !errors.Is(err, ErrReplay) {
		t.Fatalf("beyond window: %v", err)
	}
	// Reordering inside the window: every packet exactly once.
	for i := 1999; i > 2000-1000; i-- {
		if _, err := b.UnprotectRTP(nil, pkts[i]); err != nil {
			t.Fatalf("reordered %d: %v", i, err)
		}
	}
	for i := 2999; i > 2000; i -= 3 {
		if _, err := b.UnprotectRTP(nil, pkts[i]); err != nil {
			t.Fatalf("ahead %d: %v", i, err)
		}
		if _, err := b.UnprotectRTP(nil, pkts[i]); !errors.Is(err, ErrReplay) {
			t.Fatalf("dup %d: %v", i, err)
		}
	}
}

func TestWindowShift(t *testing.T) {
	for _, size := range []int{64, 100, 1024} {
		w := newWindow(size)
		seen := map[uint64]bool{}
		x := uint64(12345)
		top := uint64(0)
		for i := 0; i < 20000; i++ {
			x = x*6364136223846793005 + 1442695040888963407
			var idx uint64
			if i%7 == 0 {
				idx = top + x%300 // jumps forward, sometimes far
			} else {
				idx = top - x%uint64(size+50) // mostly inside the window
				if idx > top {
					idx = 0
				}
			}
			want := !seen[idx] && (i == 0 || idx > top || top-idx < uint64(size))
			if got := w.check(idx); got != want {
				t.Fatalf("size %d step %d idx %d top %d: check %v want %v", size, i, idx, top, got, want)
			}
			if want {
				w.accept(idx)
				seen[idx] = true
				if idx > top || i == 0 {
					top = idx
				}
			}
		}
	}
}

func TestROCEstimation(t *testing.T) {
	cases := []struct {
		sl   uint16
		roc  uint32
		seq  uint16
		want uint32
		ok   bool
	}{
		{100, 0, 101, 0, true},
		{100, 0, 65000, 0, false}, // before the stream's first period
		{100, 3, 65000, 2, true},
		{65000, 3, 10, 4, true},
		{65000, 3, 64000, 3, true},
		{40000, 0, 7232, 0, true},
		{40000, 0, 7231, 1, true},
		{40000, 0, 1000, 1, true},
		{32768, 5, 0, 5, true},
		{32766, 5, 65535, 4, true},
		{32767, 5, 65535, 5, true},
		{32767, 5, 65534, 5, true},
	}
	for _, c := range cases {
		v, ok := guessROC(c.sl, c.roc, c.seq)
		if v != c.want || ok != c.ok {
			t.Errorf("guessROC(%d,%d,%d) = %d %v, want %d %v", c.sl, c.roc, c.seq, v, ok, c.want, c.ok)
		}
	}
}

// Many sequence wraps with reordering and loss on both sides keep the ROC
// in step.
func TestROCAcrossWraps(t *testing.T) {
	for _, prof := range []uint16{AES128_CM_HMAC_SHA1_80, AEAD_AES_128_GCM} {
		a, b := pair(t, prof, Limits{})
		seq := uint16(65000)
		var held [][]byte
		x := uint32(1)
		for i := 0; i < 3*65536+1000; i++ {
			e, err := a.ProtectRTP(nil, rtpPacket(0xabc, seq, 0))
			if err != nil {
				t.Fatal(err)
			}
			seq++
			x = x*1103515245 + 12345
			switch {
			case x>>28 == 0: // ~6%: lost
			case x>>28 == 1: // ~6%: delayed by a few packets
				held = append(held, e)
			default:
				if _, err := b.UnprotectRTP(nil, e); err != nil {
					t.Fatalf("%s: packet %d: %v", ProfileName(prof), i, err)
				}
			}
			if len(held) > 0 && x>>24&7 == 0 {
				for _, h := range held {
					if _, err := b.UnprotectRTP(nil, h); err != nil {
						t.Fatalf("%s: delayed packet: %v", ProfileName(prof), err)
					}
				}
				held = held[:0]
			}
		}
		// Wraps at packets 536, 536+65536, ... : four within the run.
		if roc, _ := b.ROC(0xabc); roc != 4 {
			t.Errorf("%s: roc %d, want 4", ProfileName(prof), roc)
		}
	}
}

func TestSSRCTableEviction(t *testing.T) {
	// Sender has room for all test SSRCs (TX never evicts to prevent ROC reset /
	// keystream reuse); receiver tests RX LRU eviction with MaxSSRCs=8.
	a, _ := pair(t, AES128_CM_HMAC_SHA1_80, Limits{MaxSSRCs: 256})
	_, b := pair(t, AES128_CM_HMAC_SHA1_80, Limits{MaxSSRCs: 8})
	keep, _ := a.ProtectRTP(nil, rtpPacket(1, 10, 4))
	if _, err := b.UnprotectRTP(nil, keep); err != nil {
		t.Fatal(err)
	}
	for ssrc := uint32(100); ssrc < 200; ssrc++ {
		e, err := a.ProtectRTP(nil, rtpPacket(ssrc, 1, 4))
		if err != nil {
			t.Fatalf("protect ssrc %d: %v", ssrc, err)
		}
		if _, err := b.UnprotectRTP(nil, e); err != nil {
			t.Fatal(err)
		}
		if b.rxS.len() > 8 {
			t.Fatalf("rx table grew to %d", b.rxS.len())
		}
		// Keep SSRC 1 recently used: it must survive.
		e1, err := a.ProtectRTP(nil, rtpPacket(1, uint16(11+ssrc), 4))
		if err != nil {
			t.Fatalf("protect ssrc 1 after %d: %v", ssrc, err)
		}
		if _, err := b.UnprotectRTP(nil, e1); err != nil {
			t.Fatalf("ssrc 1 after %d: %v", ssrc, err)
		}
	}
	if _, ok := b.ROC(1); !ok {
		t.Error("recently used SSRC evicted")
	}
	if _, ok := b.ROC(100); ok {
		t.Error("old SSRC not evicted")
	}
	if b.Stats().Evictions == 0 {
		t.Error("no evictions counted")
	}
	// Garbage with fresh SSRCs never creates contexts.
	before := b.rxS.len()
	for ssrc := uint32(1000); ssrc < 1100; ssrc++ {
		p := rtpPacket(ssrc, 1, 30)
		b.UnprotectRTP(nil, p)
	}
	if b.rxS.len() != before {
		t.Error("unauthenticated packets created SSRC contexts")
	}
}

func TestBadInputs(t *testing.T) {
	if _, err := NewSession(0x99, nil, nil, nil, nil, Limits{}); err == nil {
		t.Error("unknown profile accepted")
	}
	if _, err := NewSession(AEAD_AES_128_GCM, make([]byte, 16), make([]byte, 14), make([]byte, 16), make([]byte, 12), Limits{}); err == nil {
		t.Error("wrong salt length accepted")
	}
	a, _ := pair(t, AES128_CM_HMAC_SHA1_80, Limits{})
	for _, p := range [][]byte{nil, {0x80}, make([]byte, 11), {0x40, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}, {0x8f, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}, {0x90, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0xbe, 0xde, 0xff, 0xff}} {
		if _, err := a.ProtectRTP(nil, p); !errors.Is(err, rtc.ErrCorrupt) {
			t.Errorf("ProtectRTP(%x) = %v", p, err)
		}
	}
	if _, err := a.ProtectRTCP(nil, []byte{0x80, 200, 0}); err == nil {
		t.Error("short rtcp accepted")
	}
}

func TestSRTCPIndexExhaustion(t *testing.T) {
	a, _ := pair(t, AES128_CM_HMAC_SHA1_80, Limits{})
	rtcp := []byte{0x80, 200, 0, 1, 0, 0, 0, 1}
	if _, err := a.ProtectRTCP(nil, rtcp); err != nil {
		t.Fatal(err)
	}
	a.txC.get(1).index = 1<<31 - 1
	if _, err := a.ProtectRTCP(nil, rtcp); !errors.Is(err, ErrExhausted) {
		t.Fatalf("index wrap: %v", err)
	}
}

func TestZeroAllocs(t *testing.T) {
	for _, prof := range allProfiles {
		a, b := pair(t, prof, Limits{})
		p := rtpPacket(42, 0, 1000)
		buf := make([]byte, 0, 1200)
		dec := make([]byte, 0, 1200)
		seq := uint16(0)
		// Warm up the SSRC contexts.
		e, _ := a.ProtectRTP(buf, p)
		b.UnprotectRTP(dec, e)
		allocs := testing.AllocsPerRun(200, func() {
			seq++
			p[2], p[3] = byte(seq>>8), byte(seq)
			e, err := a.ProtectRTP(buf, p)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := b.UnprotectRTP(dec, e); err != nil {
				t.Fatal(err)
			}
		})
		if allocs != 0 {
			t.Errorf("%s: RTP %v allocs per packet", ProfileName(prof), allocs)
		}
		rtcp := make([]byte, 80)
		rtcp[0], rtcp[1], rtcp[7] = 0x80, 200, 42
		ec, _ := a.ProtectRTCP(buf, rtcp)
		b.UnprotectRTCP(dec, ec)
		allocs = testing.AllocsPerRun(200, func() {
			e, err := a.ProtectRTCP(buf, rtcp)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := b.UnprotectRTCP(dec, e); err != nil {
				t.Fatal(err)
			}
		})
		if allocs != 0 {
			t.Errorf("%s: RTCP %v allocs per packet", ProfileName(prof), allocs)
		}
	}
}

func BenchmarkProtectRTP(b *testing.B) {
	for _, prof := range allProfiles {
		b.Run(ProfileName(prof), func(b *testing.B) {
			a, _ := pair(b, prof, Limits{})
			p := rtpPacket(42, 0, 1100)
			buf := make([]byte, 0, 1200)
			b.SetBytes(int64(len(p)))
			for i := 0; i < b.N; i++ {
				p[3] = byte(i)
				p[2] = byte(i >> 8)
				a.ProtectRTP(buf, p)
			}
		})
	}
}

// Protect and unprotect run on different goroutines (sender and receive
// path); Stats may be read from a third. Run with -race.
func TestConcurrentSides(t *testing.T) {
	a, b := pair(t, AES128_CM_HMAC_SHA1_80, Limits{MaxSSRCs: 4})
	_, c := pair(t, AES128_CM_HMAC_SHA1_80, Limits{MaxSSRCs: 16})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 2000; i++ {
			e, err := a.ProtectRTP(nil, rtpPacket(uint32(i%4), uint16(i), 20))
			if err != nil {
				t.Errorf("a.ProtectRTP: %v", err)
				return
			}
			c.UnprotectRTP(nil, e)
		}
	}()
	for i := 0; i < 2000; i++ {
		e, err := c.ProtectRTP(nil, rtpPacket(uint32(i%7), uint16(i), 20))
		if err != nil {
			t.Fatalf("c.ProtectRTP: %v", err)
		}
		a.UnprotectRTP(nil, e)
		b.Stats()
		a.Stats()
	}
	<-done
	if st := a.Stats(); st.RTPProtected != 2000 || st.Evictions == 0 {
		t.Errorf("stats %+v", st)
	}
}
