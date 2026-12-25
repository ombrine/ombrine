package srtp

import (
	"encoding/binary"
	"errors"
	"testing"
)

// TestSecTXTableNoEvictionNonceReuse verifies that ProtectRTP and ProtectRTCP
// never LRU-evict TX SSRC entries and reset ROC/SRTCP index to 0 (which would
// cause AES-GCM nonce reuse or AES-CM keystream reuse on SSRC reuse) for both
// AEAD and non-AEAD profiles.
func TestSecTXTableNoEvictionNonceReuse(t *testing.T) {
	for _, prof := range []uint16{AEAD_AES_128_GCM, AES128_CM_HMAC_SHA1_80} {
		t.Run(ProfileName(prof), func(t *testing.T) {
			kl, sl := KeyLen(prof)
			key := make([]byte, kl)
			salt := make([]byte, sl)
			for i := range key {
				key[i] = byte(i + 1)
			}
			for i := range salt {
				salt[i] = byte(i + 0x20)
			}
			sess, err := NewSession(prof, key, salt, key, salt, Limits{MaxSSRCs: 2})
			if err != nil {
				t.Fatal(err)
			}

			makeRTCP := func(ssrc uint32) []byte {
				b := make([]byte, 12)
				b[0] = 0x80
				b[1] = 200
				binary.BigEndian.PutUint16(b[2:], 2)
				binary.BigEndian.PutUint32(b[4:], ssrc)
				return b
			}

			// Fill TX SRTCP table to its cap (2 SSRCs).
			if _, err := sess.ProtectRTCP(nil, makeRTCP(1)); err != nil {
				t.Fatalf("ssrc 1: %v", err)
			}
			if _, err := sess.ProtectRTCP(nil, makeRTCP(2)); err != nil {
				t.Fatalf("ssrc 2: %v", err)
			}
			// A 3rd distinct TX SSRC must fail with ErrExhausted rather than evicting
			// SSRC 1 and resetting SSRC 1's SRTCP index back to 0.
			if _, err := sess.ProtectRTCP(nil, makeRTCP(3)); !errors.Is(err, ErrExhausted) {
				t.Fatalf("expected ErrExhausted on 3rd TX SRTCP SSRC beyond MaxSSRCs=2, got %v", err)
			}

			// Same invariant for TX SRTP, including when existing SSRCs have
			// roc==0 and high sequence numbers (where eviction would lose s_l
			// and reuse ROC=0 keystream on 16-bit wraparound to seq=0).
			makeRTP := func(ssrc uint32, seq uint16) []byte {
				b := make([]byte, 16)
				b[0] = 0x80
				b[1] = 96
				binary.BigEndian.PutUint16(b[2:], seq)
				binary.BigEndian.PutUint32(b[8:], ssrc)
				return b
			}
			if _, err := sess.ProtectRTP(nil, makeRTP(10, 65535)); err != nil {
				t.Fatalf("rtp ssrc 10: %v", err)
			}
			if _, err := sess.ProtectRTP(nil, makeRTP(20, 1)); err != nil {
				t.Fatalf("rtp ssrc 20: %v", err)
			}
			if _, err := sess.ProtectRTP(nil, makeRTP(30, 1)); !errors.Is(err, ErrExhausted) {
				t.Fatalf("expected ErrExhausted on 3rd TX SRTP SSRC beyond MaxSSRCs=2, got %v", err)
			}
			// SSRC 10 must retain s_l=65535 so wrapping to seq=0 advances ROC to 1.
			if _, err := sess.ProtectRTP(nil, makeRTP(10, 0)); err != nil {
				t.Fatalf("rtp ssrc 10 wrap: %v", err)
			}
			if st := sess.txS.get(10); st == nil || st.roc != 1 {
				t.Fatalf("ssrc 10 ROC after wraparound = %+v, want roc=1", st)
			}
		})
	}
}
