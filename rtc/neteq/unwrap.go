package neteq

// seqUnwrapper extends 16-bit RTP sequence numbers to int64, relative to
// the highest value seen so far (older values unwrap below it).
type seqUnwrapper struct {
	last int64
	init bool
}

func (u *seqUnwrapper) unwrap(v uint16) int64 {
	if !u.init {
		u.init, u.last = true, int64(v)
		return u.last
	}
	r := u.last + int64(int16(v-uint16(u.last)))
	if r > u.last {
		u.last = r
	}
	return r
}

// tsUnwrapper extends 32-bit RTP timestamps the same way.
type tsUnwrapper struct {
	last int64
	init bool
}

func (u *tsUnwrapper) unwrap(v uint32) int64 {
	if !u.init {
		u.init, u.last = true, int64(v)
		return u.last
	}
	r := u.last + int64(int32(v-uint32(u.last)))
	if r > u.last {
		u.last = r
	}
	return r
}
