package webapi

// WebRTC bindings: RTCConfiguration and RTCOfferOptions conversion and
// validation (webrtc-pc "set a configuration", RFC 7064/7065 URL syntax),
// with Chromium's exception types and messages, plus the legacy shapes the
// services still pass on their Chrome code paths (the ignored second
// constructor argument of goog* constraints, sdpSemantics,
// offerToReceiveAudio/Video).

import (
	"math"
	"net/netip"
	"strconv"
	"strings"

	"browser/js"
	"browser/rtc/dtls"
	"browser/rtc/ice"
	"browser/rtc/pc"
)

// Configuration limits beyond rtc.Limits.MaxICEServerURLs (design b'
// "Network policy": at most 32 URLs).
const (
	rtcMaxURLLen      = 2048
	rtcMaxUsernameLen = 509 // STUN USERNAME is limited to 509 bytes (RFC 8489 14.3)
	rtcMaxCredLen     = 4096
	rtcMaxCerts       = 8
)

// rtcIceServer is one RTCIceServer as given (normalized urls list).
type rtcIceServer struct {
	urls                 []string
	username, credential string
	hasUser, hasCred     bool
}

// rtcConfig is a validated RTCConfiguration.
type rtcConfig struct {
	iceServers          []rtcIceServer
	iceTransportPolicy  string
	bundlePolicy        string
	rtcpMuxPolicy       string
	iceCandidatePool    int
	certificates        []*rtcCertificate
	certObjs            []js.Value
	encodedInsertable   bool
	alwaysNegotiateData bool
}

func defaultRTCConfig() rtcConfig {
	return rtcConfig{iceTransportPolicy: "all", bundlePolicy: "balanced", rtcpMuxPolicy: "require"}
}

// rtcEnum reads an optional enum member of a dictionary.
func (w *Window) rtcEnum(c *Call, o *js.Object, pfx, dict, key, typ string, vals []string, def string) string {
	v := c.Get(o, key)
	if v.IsUndefined() {
		return def
	}
	s := w.toStr(v)
	for _, x := range vals {
		if s == x {
			return s
		}
	}
	c.TypeError(pfx+"Failed to read the '%s' property from '%s': The provided value '%s' is not a valid enum value of type %s.", key, dict, rtcClip(s), typ)
	return ""
}

// rtcReadConfig converts and validates an RTCConfiguration (v undefined
// or null gives the defaults). maxURLs is the ICE server URL cap.
func (w *Window) rtcReadConfig(c *Call, v js.Value, pfx string, maxURLs int) rtcConfig {
	const dict = "RTCConfiguration"
	cfg := defaultRTCConfig()
	if v.IsNullish() {
		return cfg
	}
	o := v.Object()
	if o == nil {
		c.TypeError("%s", pfx+"The provided value is not of type 'RTCConfiguration'.")
	}
	// Members in lexicographic order, as the WebIDL dictionary conversion
	// reads them (observable through getters).
	if b := c.Get(o, "alwaysNegotiateDataChannels"); !b.IsUndefined() {
		cfg.alwaysNegotiateData = c.RT.ToBoolean(b)
	}
	cfg.bundlePolicy = w.rtcEnum(c, o, pfx, dict, "bundlePolicy", "RTCBundlePolicy", []string{"balanced", "max-compat", "max-bundle"}, "balanced")
	if cv := c.Get(o, "certificates"); !cv.IsUndefined() {
		seq := w.rtcSequence(c, cv, pfx, dict, "certificates", rtcMaxCerts)
		for _, x := range seq {
			cert, ok := rtcCertOf(x)
			if !ok {
				c.TypeError(pfx+"Failed to read the 'certificates' property from '%s': Failed to convert value to 'RTCCertificate'.", dict)
			}
			cfg.certificates = append(cfg.certificates, cert)
			cfg.certObjs = append(cfg.certObjs, x)
		}
	}
	if b := c.Get(o, "encodedInsertableStreams"); !b.IsUndefined() {
		cfg.encodedInsertable = c.RT.ToBoolean(b)
	}
	if pv := c.Get(o, "iceCandidatePoolSize"); !pv.IsUndefined() {
		f := w.toNum(pv)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			c.TypeError(pfx+"Failed to read the 'iceCandidatePoolSize' property from '%s': Value is not a finite number.", dict)
		}
		f = math.Trunc(f)
		if f < 0 || f > 255 {
			c.TypeError(pfx+"Failed to read the 'iceCandidatePoolSize' property from '%s': Value is outside the 'octet' value range.", dict)
		}
		cfg.iceCandidatePool = int(f)
	}
	if sv := c.Get(o, "iceServers"); !sv.IsUndefined() {
		seq := w.rtcSequence(c, sv, pfx, dict, "iceServers", maxURLs)
		urls := 0
		for _, x := range seq {
			so := x.Object()
			if so == nil {
				c.TypeError(pfx+"Failed to read the 'iceServers' property from '%s': The provided value is not of type 'RTCIceServer'.", dict)
			}
			srv := w.rtcReadIceServer(c, so, pfx)
			urls += len(srv.urls)
			if urls > maxURLs {
				c.DOMError("InvalidAccessError", pfx+"Too many ICE server URLs (at most "+strconv.Itoa(maxURLs)+").")
			}
			cfg.iceServers = append(cfg.iceServers, srv)
		}
	}
	cfg.iceTransportPolicy = w.rtcEnum(c, o, pfx, dict, "iceTransportPolicy", "RTCIceTransportPolicy", []string{"relay", "all"}, "all")
	cfg.rtcpMuxPolicy = w.rtcEnum(c, o, pfx, dict, "rtcpMuxPolicy", "RTCRtcpMuxPolicy", []string{"require", "negotiate"}, "require") // Chromium still accepts "negotiate"
	// Chromium still reads sdpSemantics and ignores it (Plan B is gone);
	// an invalid value is a TypeError like any enum.
	w.rtcEnum(c, o, pfx, dict, "sdpSemantics", "SdpSemantics", []string{"plan-b", "unified-plan"}, "unified-plan")

	// Validation after conversion (webrtc-pc "set a configuration").
	for _, srv := range cfg.iceServers {
		w.rtcValidateIceServer(c, srv, pfx)
	}
	return cfg
}

// rtcSequence converts v to a sequence of at most max entries (WebIDL
// sequence conversion with a bound: a hostile iterable cannot make us
// loop forever or allocate without limit).
func (w *Window) rtcSequence(c *Call, v js.Value, pfx, dict, key string, max int) []js.Value {
	if !v.IsObject() {
		c.TypeError(pfx+"Failed to read the '%s' property from '%s': The provided value cannot be converted to a sequence.", key, dict)
	}
	var out []js.Value
	tooMany := false
	c.iterate(v, max+1, func(x js.Value) {
		if len(out) >= max {
			tooMany = true
			return
		}
		out = append(out, x)
	})
	if tooMany {
		c.DOMError("InvalidAccessError", pfx+"Too many entries in '"+key+"' (at most "+strconv.Itoa(max)+").")
	}
	return out
}

func (w *Window) rtcReadIceServer(c *Call, o *js.Object, pfx string) rtcIceServer {
	const dict = "RTCIceServer"
	var srv rtcIceServer
	if v := c.Get(o, "credential"); !v.IsUndefined() {
		srv.credential, srv.hasCred = w.toStr(v), true
	}
	uv := c.Get(o, "urls")
	if uv.IsUndefined() {
		c.TypeError(pfx+"Failed to read the 'urls' property from '%s': Required member is undefined.", dict)
	}
	if uv.IsObject() {
		for _, x := range w.rtcSequence(c, uv, pfx, dict, "urls", 64) {
			srv.urls = append(srv.urls, w.toStr(x))
		}
	} else {
		srv.urls = []string{w.toStr(uv)}
	}
	if v := c.Get(o, "username"); !v.IsUndefined() {
		srv.username, srv.hasUser = w.toStr(v), true
	}
	return srv
}

func (w *Window) rtcValidateIceServer(c *Call, srv rtcIceServer, pfx string) {
	if len(srv.urls) == 0 {
		c.DOMError("SyntaxError", pfx+"ICE server parsing failed: Empty uri.")
	}
	for _, u := range srv.urls {
		scheme, ok := parseICEURL(u)
		if !ok {
			c.DOMError("SyntaxError", pfx+"'"+rtcClip(u)+"' is not a valid stun or turn URL.")
		}
		if scheme == "turn" || scheme == "turns" {
			if !srv.hasUser || !srv.hasCred {
				c.DOMError("InvalidAccessError", pfx+"Both username and credential are required when the URL scheme is \"turn\" or \"turns\".")
			}
			if srv.credential == "" {
				c.DOMError("InvalidAccessError", pfx+"The credential must not be empty when the URL scheme is \"turn\" or \"turns\".")
			}
			if len(srv.username) > rtcMaxUsernameLen {
				c.DOMError("InvalidAccessError", pfx+"Username is longer than 509 bytes.")
			}
			if len(srv.credential) > rtcMaxCredLen {
				c.DOMError("InvalidAccessError", pfx+"Credential is too long.")
			}
		}
	}
}

// parseICEURL checks a stun:, stuns:, turn: or turns: URL against RFC
// 7064 / 7065 (host [":" port], turn URLs with an optional
// "?transport=udp|tcp") and returns the scheme.
func parseICEURL(u string) (string, bool) {
	if len(u) == 0 || len(u) > rtcMaxURLLen {
		return "", false
	}
	i := strings.IndexByte(u, ':')
	if i <= 0 {
		return "", false
	}
	scheme := strings.ToLower(u[:i])
	rest := u[i+1:]
	switch scheme {
	case "stun", "stuns", "turn", "turns":
	default:
		return "", false
	}
	if q := strings.IndexByte(rest, '?'); q >= 0 {
		if scheme == "stun" || scheme == "stuns" {
			return "", false
		}
		query := rest[q+1:]
		rest = rest[:q]
		tr, ok := strings.CutPrefix(query, "transport=")
		if !ok || (tr != "udp" && tr != "tcp") {
			return "", false
		}
	}
	host := rest
	port := ""
	if strings.HasPrefix(rest, "[") {
		end := strings.IndexByte(rest, ']')
		if end < 0 {
			return "", false
		}
		addr, err := netip.ParseAddr(rest[1:end])
		if err != nil || !addr.Is6() || addr.Zone() != "" {
			return "", false
		}
		host = rest[:end+1]
		after := rest[end+1:]
		if after != "" {
			if after[0] != ':' {
				return "", false
			}
			port = after[1:]
			if port == "" {
				return "", false
			}
		}
	} else {
		if j := strings.LastIndexByte(rest, ':'); j >= 0 {
			host, port = rest[:j], rest[j+1:]
			if port == "" {
				return "", false
			}
		}
		if !iceURLHost(host) {
			return "", false
		}
	}
	if port != "" {
		n, ok := iceDigits(port, 5)
		if !ok || n > 65535 {
			return "", false
		}
	}
	return scheme, host != ""
}

// iceURLHost accepts an IPv4 literal or a reg-name made of unreserved
// characters and percent escapes (no userinfo, path, fragment or colon).
func iceURLHost(h string) bool {
	if h == "" || len(h) > 255 {
		return false
	}
	for i := 0; i < len(h); i++ {
		b := h[i]
		switch {
		case b >= 'a' && b <= 'z', b >= 'A' && b <= 'Z', b >= '0' && b <= '9':
		case b == '-' || b == '.' || b == '_' || b == '~' || b == '%':
		case strings.IndexByte("!$&'()*+,;=", b) >= 0: // sub-delims are legal in reg-name
		default:
			return false
		}
	}
	return true
}

// rtcCoreConfig converts to the core's configuration.
func rtcCoreConfig(cfg rtcConfig) pc.Configuration {
	out := pc.Configuration{
		ICETransportPolicy:   cfg.iceTransportPolicy,
		BundlePolicy:         cfg.bundlePolicy,
		RTCPMuxPolicy:        "require", // "negotiate" (accepted for Chromium compatibility) still muxes
		ICECandidatePoolSize: cfg.iceCandidatePool,
	}
	for _, s := range cfg.iceServers {
		out.ICEServers = append(out.ICEServers, ice.Server{URLs: append([]string(nil), s.urls...), Username: s.username, Credential: s.credential})
	}
	for _, c := range cfg.certificates {
		out.Certificates = append(out.Certificates, c.cert)
	}
	return out
}

// rtcConfigValue is getConfiguration's result (Chromium's members, in
// its order).
func (w *Window) rtcConfigValue(cfg rtcConfig) js.Value {
	o := w.rt.NewObject()
	set := func(k string, v js.Value) { o.Set(w.rt, k, v) }
	set("alwaysNegotiateDataChannels", Bool(cfg.alwaysNegotiateData))
	set("bundlePolicy", Str(cfg.bundlePolicy))
	set("certificates", w.NewArray(cfg.certObjs...))
	set("encodedInsertableStreams", Bool(cfg.encodedInsertable))
	set("iceCandidatePoolSize", Int(cfg.iceCandidatePool))
	var servers []js.Value
	for _, s := range cfg.iceServers {
		so := w.rt.NewObject()
		so.Set(w.rt, "urls", w.StrArray(s.urls))
		if s.hasUser {
			so.Set(w.rt, "username", Str(s.username))
		}
		if s.hasCred {
			so.Set(w.rt, "credential", Str(s.credential))
		}
		servers = append(servers, so.Value())
	}
	set("iceServers", w.NewArray(servers...))
	set("iceTransportPolicy", Str(cfg.iceTransportPolicy))
	set("rtcpMuxPolicy", Str(cfg.rtcpMuxPolicy))
	return o.Value()
}

// rtcCertsEqual reports whether two certificate lists hold the same
// certificates in the same order.
func rtcCertsEqual(a, b []*rtcCertificate) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// rtcReadOfferOptions reads RTCOfferOptions, including the legacy
// offerToReceiveAudio/Video members (booleans or numbers, as Chromium
// accepts them). The old constraints shape ({mandatory: {...}}) is
// ignored, as in current Chromium.
func (w *Window) rtcReadOfferOptions(c *Call, v js.Value, pfx string) pc.OfferOptions {
	var oo pc.OfferOptions
	if v.IsNullish() {
		return oo
	}
	o := v.Object()
	if o == nil {
		c.TypeError("%s", pfx+"The provided value is not of type 'RTCOfferOptions'.")
	}
	if b := c.Get(o, "iceRestart"); !b.IsUndefined() {
		oo.ICERestart = c.RT.ToBoolean(b)
	}
	recv := func(key string) *int {
		x := c.Get(o, key)
		if x.IsUndefined() {
			return nil
		}
		n := 0
		if x.IsBool() {
			if x.BoolValue() {
				n = 1
			}
		} else {
			f := w.toNum(x)
			if math.IsNaN(f) || f <= 0 {
				n = 0
			} else if f >= 1 {
				n = 1
			}
		}
		return &n
	}
	oo.OfferToReceiveAudio = recv("offerToReceiveAudio")
	oo.OfferToReceiveVideo = recv("offerToReceiveVideo")
	return oo
}

// rtcCertificate is the host of RTCCertificate objects.
type rtcCertificate struct {
	cert *dtls.Certificate
	fps  []rtcFingerprint
}

type rtcFingerprint struct{ alg, value string }

func rtcCertOf(v js.Value) (*rtcCertificate, bool) {
	o := v.Object()
	if o == nil {
		return nil, false
	}
	c, ok := o.Host().(*rtcCertificate)
	return c, ok && c != nil
}
