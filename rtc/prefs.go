package rtc

import "encoding/json"

// PrefsKey is the profile section that stores Prefs: the engine reads it
// with profile.PrefStore.Extra(PrefsKey) and writes it with SetExtra, so
// the profile package needs no WebRTC fields until the settings UI
// (PERM-UI) promotes them.
const PrefsKey = "webrtc"

// Prefs are the user-facing WebRTC switches (design decisions D3, D4, D5).
type Prefs struct {
	// Enabled exposes RTCPeerConnection and navigator.mediaDevices at
	// all. Off by default until the M2 gate and a security review pass
	// (D5); demos and tests switch it on.
	Enabled bool `json:"enabled"`
	// AllowInsecureContexts exposes RTCPeerConnection to insecure
	// documents as Chromium does. Off: secure contexts only (D3).
	// navigator.mediaDevices is secure-context-only regardless.
	AllowInsecureContexts bool `json:"allowInsecureContexts,omitempty"`
	// DirectUDPWithProxy allows direct UDP when a proxy is configured, as
	// Chromium's default does. Off: with a proxy only TURN over TCP/TLS
	// through it (RFC 8828 mode 4, D4).
	DirectUDPWithProxy bool `json:"directUDPWithProxy,omitempty"`
	// IPHandling is Chromium's webrtc.ip_handling_policy:
	// IPHandlingDefault (by permission: mode 2 with mDNS names, mode 1 with
	// capture permission), IPHandlingPublicInterfaceOnly or
	// IPHandlingDisableNonProxiedUDP.
	IPHandling string `json:"ipHandling,omitempty"`
}

// Values of Prefs.IPHandling (Chromium's names).
const (
	IPHandlingDefault              = "default"
	IPHandlingPublicInterfaceOnly  = "default_public_interface_only"
	IPHandlingDisableNonProxiedUDP = "disable_non_proxied_udp"
)

// DefaultPrefs returns the defaults: WebRTC off, secure contexts only, no
// direct UDP with a proxy.
func DefaultPrefs() Prefs { return Prefs{IPHandling: IPHandlingDefault} }

// ParsePrefs decodes a stored section; nil, malformed or unknown values
// fall back to the defaults field by field.
func ParsePrefs(raw json.RawMessage) Prefs {
	p := DefaultPrefs()
	if len(raw) == 0 || len(raw) > 64<<10 {
		return p
	}
	var in Prefs
	if json.Unmarshal(raw, &in) != nil {
		return p
	}
	in.IPHandling = sanitizeIPHandling(in.IPHandling)
	return in
}

// Marshal encodes p for profile.PrefStore.SetExtra.
func (p Prefs) Marshal() json.RawMessage {
	p.IPHandling = sanitizeIPHandling(p.IPHandling)
	b, _ := json.Marshal(p)
	return b
}

func sanitizeIPHandling(s string) string {
	switch s {
	case IPHandlingPublicInterfaceOnly, IPHandlingDisableNonProxiedUDP:
		return s
	}
	return IPHandlingDefault
}

// BasePolicy derives the network policy before permission and proxy state
// are applied: hasCapturePermission is whether the top-level origin holds
// camera or microphone permission; proxied whether the loader uses a proxy.
func (p Prefs) BasePolicy(hasCapturePermission, proxied bool) Policy {
	pol := Policy{IPHandling: DefaultRouteAndPrivate, MDNSHost: true}
	if hasCapturePermission {
		pol = Policy{IPHandling: AllInterfaces}
	}
	switch sanitizeIPHandling(p.IPHandling) {
	case IPHandlingPublicInterfaceOnly:
		pol = Policy{IPHandling: DefaultRoutePublicOnly}
	case IPHandlingDisableNonProxiedUDP:
		pol = Policy{IPHandling: ProxiedOnly}
	}
	if proxied && !p.DirectUDPWithProxy {
		pol = Policy{IPHandling: ProxiedOnly}
	}
	return pol
}
