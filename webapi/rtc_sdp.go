package webapi

// WebRTC bindings: RTCSessionDescription and RTCIceCandidate, including
// the RFC 8839 candidate-attribute parser behind the RTCIceCandidate
// attributes.

import (
	"strconv"
	"strings"

	"browser/js"
)

// rtcMaxSDPString bounds SDP strings and candidate strings taken from
// script before they reach the core (the core applies its own limits
// again: rtc.Limits.MaxSDPBytes).
const (
	rtcMaxCandidateString = 4096
)

var rtcSdpTypes = map[string]bool{"offer": true, "pranswer": true, "answer": true, "rollback": true}

// rtcDescription is the host of RTCSessionDescription objects.
type rtcDescription struct {
	typ    string // "" when not given (type is then null)
	hasTyp bool
	sdp    string
}

func (w *Window) newRTCDescription(typ, sdp string) js.Value {
	return w.rt.NewHostObject(w.classes["RTCSessionDescription"].JS, &rtcDescription{typ: typ, hasTyp: typ != "", sdp: sdp}).Value()
}

// rtcReadDescriptionInit reads an RTCSessionDescriptionInit (or an
// RTCLocalSessionDescriptionInit when typeOptional) from v. what names
// the operation for error messages ("Failed to execute ... ").
func (w *Window) rtcReadDescriptionInit(c *Call, v js.Value, prefix, dictName string, typeOptional bool) (typ string, hasTyp bool, sdp string) {
	if v.IsNullish() {
		if typeOptional {
			return "", false, ""
		}
		c.TypeError(prefix+"Failed to read the 'type' property from '%s': Required member is undefined.", dictName)
	}
	o := v.Object()
	if o == nil {
		c.TypeError(prefix+"The provided value is not of type '%s'.", dictName)
	}
	sv := c.Get(o, "sdp")
	if !sv.IsUndefined() {
		sdp = w.toStr(sv)
	}
	tv := c.Get(o, "type")
	if tv.IsUndefined() {
		if !typeOptional {
			c.TypeError(prefix+"Failed to read the 'type' property from '%s': Required member is undefined.", dictName)
		}
		return "", false, sdp
	}
	typ = w.toStr(tv)
	if !rtcSdpTypes[typ] {
		c.TypeError(prefix+"Failed to read the 'type' property from '%s': The provided value '%s' is not a valid enum value of type RTCSdpType.", dictName, rtcClip(typ))
	}
	return typ, true, sdp
}

// rtcClip shortens script-provided strings echoed into messages.
func rtcClip(s string) string {
	if len(s) > 100 {
		return s[:100] + "..."
	}
	return s
}

func (w *Window) installRTCDescriptions() {
	sd := w.DefineClass("RTCSessionDescription", "", func(c *Call) js.Value {
		const pfx = "Failed to construct 'RTCSessionDescription': "
		d := &rtcDescription{}
		if c.Has(0) && !c.Arg(0).IsNull() {
			d.typ, d.hasTyp, d.sdp = w.rtcReadDescriptionInit(c, c.Arg(0), pfx, "RTCSessionDescriptionInit", true)
		}
		c.This.Object().SetHost(d)
		return js.Undefined
	}, 0)
	dh := func(c *Call) *rtcDescription { return HostAs[*rtcDescription](c) }
	typeVal := func(d *rtcDescription) js.Value {
		if !d.hasTyp {
			return js.Null
		}
		return Str(d.typ)
	}
	sd.Getter("type", func(c *Call) js.Value { return typeVal(dh(c)) })
	sd.Getter("sdp", func(c *Call) js.Value { return Str(dh(c).sdp) })
	sd.Method("toJSON", 0, func(c *Call) js.Value {
		d := dh(c)
		o := w.rt.NewObject()
		o.Set(w.rt, "type", typeVal(d))
		o.Set(w.rt, "sdp", Str(d.sdp))
		return o.Value()
	})

	ic := w.DefineClass("RTCIceCandidate", "", func(c *Call) js.Value {
		const pfx = "Failed to construct 'RTCIceCandidate': "
		cand := &rtcCandidate{}
		var o *js.Object
		if v := c.Arg(0); !v.IsNullish() {
			o = v.Object()
			if o == nil {
				c.TypeError(pfx + "The provided value is not of type 'RTCIceCandidateInit'.")
			}
		}
		w.rtcReadCandidateInit(c, o, pfx, cand, true)
		if cand.sdpMid == nil && cand.sdpMLineIndex == nil {
			c.TypeError(pfx + "sdpMid and sdpMLineIndex are both null.")
		}
		cand.parsed = parseICECandidate(cand.candidate)
		c.This.Object().SetHost(cand)
		return js.Undefined
	}, 0)
	ch := func(c *Call) *rtcCandidate { return HostAs[*rtcCandidate](c) }
	strOrNull := func(p *string) js.Value {
		if p == nil {
			return js.Null
		}
		return Str(*p)
	}
	pf := func(c *Call) *rtcCandidateFields { return ch(c).parsed }
	ic.Getter("candidate", func(c *Call) js.Value { return Str(ch(c).candidate) })
	ic.Getter("sdpMid", func(c *Call) js.Value { return strOrNull(ch(c).sdpMid) })
	ic.Getter("sdpMLineIndex", func(c *Call) js.Value {
		if p := ch(c).sdpMLineIndex; p != nil {
			return Int(int(*p))
		}
		return js.Null
	})
	pstr := func(get func(f *rtcCandidateFields) string) Fn {
		return func(c *Call) js.Value {
			f := pf(c)
			if f == nil {
				return js.Null
			}
			if s := get(f); s != "" {
				return Str(s)
			}
			return js.Null
		}
	}
	pnum := func(get func(f *rtcCandidateFields) (int64, bool)) Fn {
		return func(c *Call) js.Value {
			f := pf(c)
			if f == nil {
				return js.Null
			}
			if n, ok := get(f); ok {
				return Num(float64(n))
			}
			return js.Null
		}
	}
	ic.Getter("foundation", pstr(func(f *rtcCandidateFields) string { return f.foundation }))
	ic.Getter("component", pstr(func(f *rtcCandidateFields) string { return f.component }))
	ic.Getter("priority", pnum(func(f *rtcCandidateFields) (int64, bool) { return f.priority, true }))
	ic.Getter("address", pstr(func(f *rtcCandidateFields) string { return f.address }))
	ic.Getter("protocol", pstr(func(f *rtcCandidateFields) string { return f.protocol }))
	ic.Getter("port", pnum(func(f *rtcCandidateFields) (int64, bool) { return int64(f.port), true }))
	ic.Getter("type", pstr(func(f *rtcCandidateFields) string { return f.typ }))
	ic.Getter("tcpType", pstr(func(f *rtcCandidateFields) string { return f.tcpType }))
	ic.Getter("relatedAddress", pstr(func(f *rtcCandidateFields) string { return f.relAddr }))
	ic.Getter("relatedPort", pnum(func(f *rtcCandidateFields) (int64, bool) { return int64(f.relPort), f.hasRelPort }))
	ic.Getter("usernameFragment", func(c *Call) js.Value { return strOrNull(ch(c).ufrag) })
	ic.Getter("relayProtocol", func(c *Call) js.Value { return strOrNull(ch(c).relayProtocol) })
	ic.Getter("url", func(c *Call) js.Value { return strOrNull(ch(c).url) })
	ic.Method("toJSON", 0, func(c *Call) js.Value {
		cand := ch(c)
		o := w.rt.NewObject()
		// Chromium: null sdpMid/sdpMLineIndex are left out and a null
		// usernameFragment serializes as ""
		o.Set(w.rt, "candidate", Str(cand.candidate))
		if cand.sdpMid != nil {
			o.Set(w.rt, "sdpMid", Str(*cand.sdpMid))
		}
		if p := cand.sdpMLineIndex; p != nil {
			o.Set(w.rt, "sdpMLineIndex", Int(int(*p)))
		}
		uf := ""
		if cand.ufrag != nil {
			uf = *cand.ufrag
		}
		o.Set(w.rt, "usernameFragment", Str(uf))
		return o.Value()
	})
}

// rtcCandidate is the host of RTCIceCandidate objects (and the parsed
// form of an RTCIceCandidateInit handed to addIceCandidate).
type rtcCandidate struct {
	candidate     string
	sdpMid        *string
	sdpMLineIndex *uint16
	ufrag         *string
	relayProtocol *string // RTCIceCandidate only (not signalled)
	url           *string
	parsed        *rtcCandidateFields // nil when candidate does not parse
}

// rtcReadCandidateInit reads an RTCIceCandidateInit dictionary (members in
// lexicographic order, as WebIDL converts them). extra also reads the
// non-signalled relayProtocol and url members of the constructor.
func (w *Window) rtcReadCandidateInit(c *Call, o *js.Object, pfx string, cand *rtcCandidate, extra bool) {
	const dict = "RTCIceCandidateInit"
	if o == nil {
		return
	}
	if v := c.Get(o, "candidate"); !v.IsUndefined() {
		cand.candidate = w.toStr(v)
		if len(cand.candidate) > rtcMaxCandidateString {
			c.TypeError("%s", pfx+"The candidate string is too long.")
		}
	}
	if extra {
		if v := c.Get(o, "relayProtocol"); !v.IsNullish() {
			s := w.toStr(v)
			if s != "udp" && s != "tcp" && s != "tls" {
				c.TypeError(pfx+"Failed to read the 'relayProtocol' property from '%s': The provided value '%s' is not a valid enum value of type RTCIceServerTransportProtocol.", dict, rtcClip(s))
			}
			cand.relayProtocol = &s
		}
	}
	if v := c.Get(o, "sdpMLineIndex"); !v.IsNullish() {
		f := w.toNum(v)
		// [EnforceRange]? no: unsigned short with the usual modulo
		n := uint16(toUint32(f))
		cand.sdpMLineIndex = &n
	}
	if v := c.Get(o, "sdpMid"); !v.IsNullish() {
		s := w.toStr(v)
		cand.sdpMid = &s
	}
	if extra {
		if v := c.Get(o, "url"); !v.IsNullish() {
			s := w.toStr(v)
			cand.url = &s
		}
	}
	if v := c.Get(o, "usernameFragment"); !v.IsNullish() {
		s := w.toStr(v)
		cand.ufrag = &s
	}
}

// rtcCandidateFields are the attributes parsed from a candidate-attribute
// (RFC 8839 section 5.1, RFC 6544 for tcptype).
type rtcCandidateFields struct {
	foundation string
	component  string // "rtp", "rtcp" or "" (other component ids)
	priority   int64
	address    string
	protocol   string // "udp", "tcp" or "" (other transports)
	port       int
	typ        string
	relAddr    string
	relPort    int
	hasRelPort bool
	tcpType    string
}

// parseICECandidate parses s strictly; nil when it does not conform.
func parseICECandidate(s string) *rtcCandidateFields {
	if len(s) > rtcMaxCandidateString || !strings.HasPrefix(s, "candidate:") {
		return nil
	}
	toks := strings.Split(s[len("candidate:"):], " ")
	if len(toks) > 64 {
		return nil
	}
	for _, t := range toks {
		if t == "" {
			return nil // leading, trailing or doubled spaces
		}
	}
	if len(toks) < 8 {
		return nil
	}
	f := &rtcCandidateFields{}
	if !iceFoundation(toks[0]) {
		return nil
	}
	f.foundation = toks[0]
	comp, ok := iceDigits(toks[1], 3)
	if !ok || comp < 1 || comp > 256 {
		return nil
	}
	switch comp {
	case 1:
		f.component = "rtp"
	case 2:
		f.component = "rtcp"
	}
	tr := strings.ToLower(toks[2])
	if !iceToken(tr) {
		return nil
	}
	if tr == "udp" || tr == "tcp" {
		f.protocol = tr
	}
	prio, ok := iceDigits(toks[3], 10)
	if !ok || prio < 1 || prio > 1<<31-1 {
		return nil
	}
	f.priority = prio
	if !iceAddress(toks[4]) {
		return nil
	}
	f.address = toks[4]
	port, ok := iceDigits(toks[5], 5)
	if !ok || port > 65535 {
		return nil
	}
	f.port = int(port)
	if toks[6] != "typ" {
		return nil
	}
	f.typ = strings.ToLower(toks[7])
	switch f.typ {
	case "host", "srflx", "prflx", "relay":
	default:
		return nil
	}
	rest := toks[8:]
	if f.typ != "host" {
		// rel-addr and rel-port are required for non-host candidates
		if len(rest) < 4 || rest[0] != "raddr" || rest[2] != "rport" || !iceAddress(rest[1]) {
			return nil
		}
		rp, ok := iceDigits(rest[3], 5)
		if !ok || rp > 65535 {
			return nil
		}
		f.relAddr, f.relPort, f.hasRelPort = rest[1], int(rp), true
		rest = rest[4:]
	} else if len(rest) > 0 && (rest[0] == "raddr" || rest[0] == "rport") {
		if len(rest) < 4 || rest[0] != "raddr" || rest[2] != "rport" || !iceAddress(rest[1]) {
			return nil
		}
		rp, ok := iceDigits(rest[3], 5)
		if !ok || rp > 65535 {
			return nil
		}
		f.relAddr, f.relPort, f.hasRelPort = rest[1], int(rp), true
		rest = rest[4:]
	}
	if tr == "tcp" {
		// RFC 6544: tcp-type-ext follows rel-addr/rel-port, before any
		// generic extension; required for non-relay TCP candidates
		if len(rest) >= 1 && rest[0] == "tcptype" {
			if len(rest) < 2 {
				return nil
			}
			tt := strings.ToLower(rest[1])
			if tt != "active" && tt != "passive" && tt != "so" {
				return nil
			}
			f.tcpType = tt
			rest = rest[2:]
		} else if f.typ != "relay" {
			return nil
		}
	}
	// extension-att-name SP extension-att-value pairs
	if len(rest)%2 != 0 {
		return nil
	}
	for i := 0; i < len(rest); i += 2 {
		if !iceToken(rest[i]) {
			return nil
		}
	}
	return f
}

// iceFoundation: 1*32ice-char (ALPHA / DIGIT / "+" / "/").
func iceFoundation(s string) bool {
	if len(s) < 1 || len(s) > 32 {
		return false
	}
	for i := 0; i < len(s); i++ {
		b := s[i]
		if !(b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '+' || b == '/') {
			return false
		}
	}
	return true
}

// iceDigits parses 1*max DIGIT.
func iceDigits(s string, max int) (int64, bool) {
	if len(s) < 1 || len(s) > max {
		return 0, false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.ParseInt(s, 10, 64)
	return n, err == nil
}

// iceToken is an RFC 8866 token (visible ASCII minus a few separators).
func iceToken(s string) bool {
	if s == "" || len(s) > 256 {
		return false
	}
	for i := 0; i < len(s); i++ {
		b := s[i]
		if b <= 0x20 || b >= 0x7f || strings.IndexByte("\"(),/:;<=>?@[\\]{}", b) >= 0 {
			return false
		}
	}
	return true
}

// iceAddress accepts an IPv4 or IPv6 literal or an FQDN (RFC 8839
// connection-address); the core decides what it may use.
func iceAddress(s string) bool {
	if s == "" || len(s) > 255 {
		return false
	}
	for i := 0; i < len(s); i++ {
		b := s[i]
		if !(b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '.' || b == ':' || b == '-' || b == '_' || b == '%') {
			return false
		}
	}
	return true
}
