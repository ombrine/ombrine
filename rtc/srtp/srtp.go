package srtp

import "crypto/subtle"

// Per-SSRC state.

// txState tracks the rollover counter of a stream we send.
type txState struct {
	roc     uint32
	s_l     uint16 // highest sequence number protected
	started bool
}

// rxState tracks a stream we receive: rollover counter estimation (RFC
// 3711 appendix A) and the replay window over the 48-bit index.
type rxState struct {
	roc uint32
	s_l uint16
	win window
}

type txRTCPState struct {
	index uint32 // last SRTCP index used
	used  bool
}

type rxRTCPState struct {
	win window
}

// guessROC returns the rollover counter to use with seq given the highest
// sequence number s_l seen with counter roc (RFC 3711 appendix A). ok is
// false when the packet would precede the stream's first rollover period.
func guessROC(s_l uint16, roc uint32, seq uint16) (v uint32, ok bool) {
	switch {
	case s_l < 32768:
		if int(seq)-int(s_l) > 32768 {
			if roc == 0 {
				return 0, false
			}
			return roc - 1, true
		}
	default:
		if int(s_l)-32768 > int(seq) {
			if roc == ^uint32(0) {
				return 0, false
			}
			return roc + 1, true
		}
	}
	return roc, true
}

func index48(roc uint32, seq uint16) uint64 { return uint64(roc)<<16 | uint64(seq) }

// ProtectRTP appends the protected packet to dst[:0] and returns it. dst
// may be pkt[:0] (in-place protection) or a buffer disjoint from pkt; with
// enough capacity no allocation happens. The RTP header is validated
// (version, CSRC count and extension length within the packet).
func (s *Session) ProtectRTP(dst, pkt []byte) ([]byte, error) {
	h, ok := rtpHeaderLen(pkt)
	if !ok {
		return nil, ErrMalformed
	}
	ssrc := be32(pkt[8:])
	seq := uint16(pkt[2])<<8 | uint16(pkt[3])

	s.txMu.Lock()
	defer s.txMu.Unlock()
	st := s.txS.get(ssrc)
	if st == nil {
		var ev bool
		st, ev = s.txS.add(ssrc)
		if st == nil {
			return nil, ErrExhausted
		}
		if ev {
			s.txStats.Evictions++
		}
	}
	var roc uint32
	if !st.started {
		st.started, st.s_l, st.roc = true, seq, 0
	} else {
		v, ok := guessROC(st.s_l, st.roc, seq)
		if !ok {
			return nil, ErrExhausted
		}
		roc = v
		if index48(v, seq) > index48(st.roc, st.s_l) {
			st.roc, st.s_l = v, seq
		}
	}
	n := len(pkt)
	k := &s.tx.rtp
	if s.aead {
		out := grow(dst, n+16)
		copy(out, pkt[:h])
		k.setRTPNonce(ssrc, roc, seq)
		out = k.gcm.Seal(out[:h], k.nonce[:], pkt[h:n], out[:h])
		s.txStats.RTPProtected++
		return out, nil
	}
	out := grow(dst, n+s.rtpTag)
	copy(out, pkt)
	k.setCTR(ssrc, index48(roc, seq))
	k.ctrXOR(out[h:n])
	put32(k.roc[:], roc)
	tag := k.authTag(out[:n], k.roc[:])
	copy(out[n:], tag[:s.rtpTag])
	s.txStats.RTPProtected++
	return out, nil
}

// UnprotectRTP authenticates and replay-checks pkt before anything else
// looks at it, then appends the decrypted RTP packet to dst[:0]. dst may
// be pkt[:0] (in-place) or disjoint from pkt. With the AEAD profiles a
// failed packet may leave dst's storage overwritten.
func (s *Session) UnprotectRTP(dst, pkt []byte) ([]byte, error) {
	s.rxMu.Lock()
	defer s.rxMu.Unlock()
	tagLen := s.rtpTag
	n := len(pkt) - tagLen
	if n < 12 {
		s.rxStats.Malformed++
		return nil, ErrMalformed
	}
	h, ok := rtpHeaderLen(pkt[:n])
	if !ok {
		s.rxStats.Malformed++
		return nil, ErrMalformed
	}
	ssrc := be32(pkt[8:])
	seq := uint16(pkt[2])<<8 | uint16(pkt[3])

	st := s.rxS.get(ssrc)
	roc := uint32(0)
	if st != nil {
		v, ok := guessROC(st.s_l, st.roc, seq)
		if !ok {
			s.rxStats.Replays++
			return nil, ErrReplay
		}
		roc = v
		if !st.win.check(index48(roc, seq)) {
			s.rxStats.Replays++
			return nil, ErrReplay
		}
	}
	k := &s.rx.rtp
	var out []byte
	if s.aead {
		out = grow(dst, len(pkt))
		copy(out, pkt[:h])
		k.setRTPNonce(ssrc, roc, seq)
		var err error
		out, err = k.gcm.Open(out[:h], k.nonce[:], pkt[h:], out[:h])
		if err != nil {
			s.rxStats.AuthFailures++
			return nil, ErrAuth
		}
	} else {
		put32(k.roc[:], roc)
		tag := k.authTag(pkt[:n], k.roc[:])
		if subtle.ConstantTimeCompare(tag[:tagLen], pkt[n:]) != 1 {
			s.rxStats.AuthFailures++
			return nil, ErrAuth
		}
		out = grow(dst, n)
		copy(out, pkt[:n])
		k.setCTR(ssrc, index48(roc, seq))
		k.ctrXOR(out[h:n])
	}
	// Authenticated: update (or create) the stream state.
	idx := index48(roc, seq)
	if st == nil {
		var ev bool
		st, ev = s.rxS.add(ssrc)
		if ev {
			s.rxStats.Evictions++
		}
		st.win = newWindow(s.lim.RTPReplayWindow)
		st.roc, st.s_l = roc, seq
	} else if idx > index48(st.roc, st.s_l) {
		st.roc, st.s_l = roc, seq
	}
	st.win.accept(idx)
	s.rxStats.RTPUnprotected++
	return out, nil
}

// ProtectRTCP appends the protected (encrypted, E=1) compound packet to
// dst[:0]. The SRTCP index of the first packet's SSRC is incremented per
// call; ErrExhausted after 2^31 packets.
func (s *Session) ProtectRTCP(dst, pkt []byte) ([]byte, error) {
	if len(pkt) < 8 || pkt[0]>>6 != 2 {
		return nil, ErrMalformed
	}
	ssrc := be32(pkt[4:])
	s.txMu.Lock()
	defer s.txMu.Unlock()
	st := s.txC.get(ssrc)
	if st == nil {
		var ev bool
		st, ev = s.txC.add(ssrc)
		if st == nil {
			return nil, ErrExhausted
		}
		if ev {
			s.txStats.Evictions++
		}
	}
	idx := uint32(0)
	if st.used {
		if st.index >= 1<<31-1 {
			return nil, ErrExhausted
		}
		idx = st.index + 1
	}
	st.index, st.used = idx, true
	e := idx | 1<<31
	n := len(pkt)
	k := &s.tx.rtcp
	if s.aead {
		out := grow(dst, n+16+4)
		copy(out, pkt[:8])
		copy(k.aad12[:8], pkt[:8])
		put32(k.aad12[8:], e)
		k.setRTCPNonce(ssrc, idx)
		sealed := k.gcm.Seal(out[:8], k.nonce[:], pkt[8:n], k.aad12[:])
		out = out[:len(sealed)+4]
		put32(out[len(sealed):], e)
		s.txStats.RTCPProtected++
		return out, nil
	}
	out := grow(dst, n+4+10)
	copy(out, pkt)
	k.setCTR(ssrc, uint64(idx))
	k.ctrXOR(out[8:n])
	put32(out[n:], e)
	tag := k.authTag(out[:n+4], nil)
	copy(out[n+4:], tag[:10])
	s.txStats.RTCPProtected++
	return out, nil
}

// UnprotectRTCP authenticates and replay-checks an SRTCP packet, then
// appends the RTCP compound packet (decrypted when E=1) to dst[:0]. dst may
// be pkt[:0] or disjoint from pkt.
func (s *Session) UnprotectRTCP(dst, pkt []byte) ([]byte, error) {
	s.rxMu.Lock()
	defer s.rxMu.Unlock()
	tagLen := 10
	if s.aead {
		tagLen = 16
	}
	if len(pkt) < 8+4+tagLen || pkt[0]>>6 != 2 {
		s.rxStats.Malformed++
		return nil, ErrMalformed
	}
	ssrc := be32(pkt[4:])
	var e uint32
	var body int // end of the RTCP part (header + payload or ciphertext)
	if s.aead {
		e = be32(pkt[len(pkt)-4:])
		body = len(pkt) - 4
	} else {
		e = be32(pkt[len(pkt)-tagLen-4:])
		body = len(pkt) - tagLen - 4
	}
	idx := e & 0x7fffffff
	encrypted := e>>31 == 1
	st := s.rxC.get(ssrc)
	if st != nil && !st.win.check(uint64(idx)) {
		s.rxStats.Replays++
		return nil, ErrReplay
	}
	k := &s.rx.rtcp
	var out []byte
	if s.aead {
		k.setRTCPNonce(ssrc, idx)
		if encrypted {
			copy(k.aad12[:8], pkt[:8])
			put32(k.aad12[8:], e)
			out = grow(dst, body)
			copy(out, pkt[:8])
			var err error
			out, err = k.gcm.Open(out[:8], k.nonce[:], pkt[8:body], k.aad12[:])
			if err != nil {
				s.rxStats.AuthFailures++
				return nil, ErrAuth
			}
		} else {
			// Tagged only: AAD is everything but the tag, ESRTCP word last.
			plain := body - 16
			k.aad = append(append(k.aad[:0], pkt[:plain]...), pkt[body:]...)
			if _, err := k.gcm.Open(k.tag[:0], k.nonce[:], pkt[plain:body], k.aad); err != nil {
				s.rxStats.AuthFailures++
				return nil, ErrAuth
			}
			out = grow(dst, plain)
			copy(out, pkt[:plain])
		}
	} else {
		tag := k.authTag(pkt[:len(pkt)-tagLen], nil)
		if subtle.ConstantTimeCompare(tag[:tagLen], pkt[len(pkt)-tagLen:]) != 1 {
			s.rxStats.AuthFailures++
			return nil, ErrAuth
		}
		out = grow(dst, body)
		copy(out, pkt[:body])
		if encrypted {
			k.setCTR(ssrc, uint64(idx))
			k.ctrXOR(out[8:body])
		}
	}
	if st == nil {
		var ev bool
		st, ev = s.rxC.add(ssrc)
		if ev {
			s.rxStats.Evictions++
		}
		st.win = newWindow(s.lim.RTCPReplayWindow)
	}
	st.win.accept(uint64(idx))
	s.rxStats.RTCPUnprotected++
	return out, nil
}

// RemoveSSRC forgets the state of ssrc in both directions (for example when
// a stream ends). A later packet of that SSRC starts a fresh context; its
// replay protection restarts, so call this only for streams that are gone.
func (s *Session) RemoveSSRC(ssrc uint32) {
	s.txMu.Lock()
	s.txS.remove(ssrc)
	s.txC.remove(ssrc)
	s.txMu.Unlock()
	s.rxMu.Lock()
	s.rxS.remove(ssrc)
	s.rxC.remove(ssrc)
	s.rxMu.Unlock()
}

// ROC returns the rollover counter of a received stream (ok false when the
// SSRC has no context), for diagnostics and stats.
func (s *Session) ROC(ssrc uint32) (roc uint32, ok bool) {
	s.rxMu.Lock()
	defer s.rxMu.Unlock()
	if e := s.rxS.m[ssrc]; e != nil {
		return e.v.roc, true
	}
	return 0, false
}
