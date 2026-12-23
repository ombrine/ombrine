package srtp

import (
	"bytes"
	"testing"

	"browser/internal/fuzzcheck"
)

// fuzzSeeds returns, per profile, valid SRTP and SRTCP packets from the
// fixed test key pair (so the fuzzer starts from authenticating inputs).
func fuzzSeeds(f *testing.F) (rtp, rtcp [][]byte) {
	for pi, prof := range allProfiles {
		a, _ := pair(f, prof, Limits{})
		for i, seq := range []uint16{0, 1, 2, 65535, 300} {
			p := rtpPacket(uint32(0x100+i), seq, 20+i*30)
			if i == 2 {
				p[0] |= 0x11 // extension + 1 CSRC
				p = append(p[:12], append([]byte{1, 2, 3, 4, 0xbe, 0xde, 0, 1, 0x22, 1, 2, 0}, p[12:]...)...)
			}
			e, _ := a.ProtectRTP(nil, p)
			rtp = append(rtp, append([]byte{byte(pi)}, e...))
		}
		for i := 0; i < 3; i++ {
			c := []byte{0x81, 200, 0, 6, 0, 0, 1, byte(i), 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20}
			e, _ := a.ProtectRTCP(nil, c)
			rtcp = append(rtcp, append([]byte{byte(pi)}, e...))
		}
	}
	return rtp, rtcp
}

// fuzzUnprotect runs data (first byte selects the profile, the rest is a
// sequence of length-prefixed packets so replay and ROC state get
// exercised) through fresh receiving sessions.
func fuzzUnprotect(t *testing.T, data []byte, rtcp bool, seeds [][]byte) {
	if len(data) < 1 {
		return
	}
	prof := allProfiles[int(data[0])%len(allProfiles)]
	_, b := pair(t, prof, Limits{RTPReplayWindow: 128, MaxSSRCs: 4})
	_, c := pair(t, prof, Limits{RTPReplayWindow: 128, MaxSSRCs: 4})
	valid := map[string]bool{}
	for _, s := range seeds {
		if allProfiles[int(s[0])%len(allProfiles)] == prof {
			valid[string(s[1:])] = true
		}
	}
	pkts := [][]byte{data[1:]}
	// Also split: [len16][packet]... when it parses.
	var split [][]byte
	for rest := data[1:]; len(rest) >= 2; {
		n := int(rest[0])<<8 | int(rest[1])
		rest = rest[2:]
		if n > len(rest) {
			break
		}
		split = append(split, rest[:n])
		rest = rest[n:]
	}
	if len(split) > 0 {
		pkts = append(pkts, split...)
	}
	for _, p := range pkts {
		in := append([]byte(nil), p...)
		var out, out2 []byte
		var err, err2 error
		if rtcp {
			out, err = b.UnprotectRTCP(nil, in)
			out2, err2 = c.UnprotectRTCP(in[:0], in) // in place
		} else {
			out, err = b.UnprotectRTP(nil, in)
			out2, err2 = c.UnprotectRTP(in[:0], in)
		}
		if (err == nil) != (err2 == nil) || (err == nil && !bytes.Equal(out, out2)) {
			t.Fatalf("in-place and copying unprotect disagree: %v / %v", err, err2)
		}
		if err == nil && !valid[string(p)] {
			t.Fatalf("forged packet authenticated: %x", p)
		}
	}
}

func FuzzSRTPUnprotect(f *testing.F) {
	rtp, _ := fuzzSeeds(f)
	for _, s := range rtp {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		fuzzcheck.Run(t, func() { fuzzUnprotect(t, data, false, rtp) }, data)
	})
}

func FuzzSRTCPUnprotect(f *testing.F) {
	_, rtcp := fuzzSeeds(f)
	for _, s := range rtcp {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		fuzzcheck.Run(t, func() { fuzzUnprotect(t, data, true, rtcp) }, data)
	})
}

// FuzzSRTPProtect feeds arbitrary "RTP"/"RTCP" packets to the protect side
// and checks the round trip.
func FuzzSRTPProtect(f *testing.F) {
	f.Add(byte(0), rtpPacket(1, 2, 10))
	f.Add(byte(2), []byte{0x90, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0xbe, 0xde, 0, 0})
	f.Fuzz(func(t *testing.T, sel byte, p []byte) {
		fuzzcheck.Run(t, func() {
			prof := allProfiles[int(sel)%len(allProfiles)]
			a, b := pair(t, prof, Limits{})
			if e, err := a.ProtectRTP(nil, p); err == nil {
				d, err := b.UnprotectRTP(nil, e)
				if err != nil || !bytes.Equal(d, p) {
					t.Fatalf("rtp round trip: %v", err)
				}
			}
			if e, err := a.ProtectRTCP(nil, p); err == nil {
				d, err := b.UnprotectRTCP(nil, e)
				if err != nil || !bytes.Equal(d, p) {
					t.Fatalf("rtcp round trip: %v", err)
				}
			}
		}, sel, p)
	})
}
