package webapi

// Permissions Policy introspection: document.featurePolicy and
// HTMLIFrameElement.featurePolicy.
//
// The interface is Chromium's: the global is named FeaturePolicy while
// the interface itself (constructor name, @@toStringTag, error messages)
// is PermissionsPolicy. The object of a document describes the policy
// the document runs under; the object of an iframe element the policy a
// document of the frame's declared origin would get from its container
// (the parent's policy and the allow attribute). The state comes from the
// host (PermissionsPolicyHost, the engine's Permissions Policy
// implementation): only the features it enforces are listed.

import (
	"strings"
	"sync"

	"browser/dom"
	"browser/js"
)

// PermissionsPolicyHost is implemented by hosts that enforce Permissions
// Policy. frame is nil for the window's document, or an iframe element of
// it.
type PermissionsPolicyHost interface {
	// PolicyFeatures lists the policy-controlled features the host
	// implements, by their registered names.
	PolicyFeatures() []string
	// PolicyAllows reports whether feature is enabled for origin (a URL
	// or serialized origin; "" stands for the document's own origin, or
	// for the frame's declared origin). An unknown feature and an origin
	// that does not parse are not allowed.
	PolicyAllows(frame *dom.Node, feature, origin string) bool
	// PolicyAllowlist returns the serialized allowlist of feature: nil
	// when it is disabled, "*" alone when every origin is allowed.
	PolicyAllowlist(frame *dom.Node, feature string) []string
}

// policyHost is the host of a PermissionsPolicy object.
type policyHost struct {
	frame *dom.Node // nil: a document's policy
}

const maxPolicyFeatureName = 256 // longer names are no feature

func (w *Window) installFeaturePolicy() {
	if w.wk != nil || w.doc == nil || w.classes["PermissionsPolicy"] != nil {
		return
	}
	pp := w.HiddenClass("PermissionsPolicy", "")
	w.global.DefineDataProperty("FeaturePolicy", pp.Ctor().Value(), true, false, true)
	ph := func(c *Call) *policyHost { return HostAs[*policyHost](c) }
	host := func() PermissionsPolicyHost {
		h, _ := w.host.(PermissionsPolicyHost)
		return h
	}
	feature := func(c *Call) (string, bool) {
		s := c.Str(0)
		return s, s != "" && len(s) <= maxPolicyFeatureName
	}
	// hosted reports whether the host enforces feature
	hosted := func(h PermissionsPolicyHost, feature string) bool {
		if h == nil {
			return false
		}
		for _, f := range h.PolicyFeatures() {
			if f == feature {
				return true
			}
		}
		return false
	}
	// Stub: the features the host does not enforce are reported with
	// their default allowlist 'self' for the document's own policy (an
	// iframe element's policy reports only the host's features). That
	// they are allowed says nothing of whether this browser implements
	// them, as in Chromium, which lists every feature it knows.
	defaultAllowed := func(p *policyHost, f string) bool {
		return p.frame == nil && chromiumPolicyFeatureSet()[f] && w.featureEnabled(f)
	}
	pp.Method("allowsFeature", 1, func(c *Call) js.Value {
		p := ph(c)
		f, ok := feature(c)
		origin, given := "", c.Has(1)
		if given {
			origin = c.Str(1)
		}
		h := host()
		if !ok || given && origin == "" {
			return Bool(false)
		}
		if hosted(h, f) {
			return Bool(h.PolicyAllows(p.frame, f, origin))
		}
		if given && origin != w.effOrigin().Serialize() {
			return Bool(false)
		}
		return Bool(defaultAllowed(p, f))
	})
	policyFeatures := func(p *policyHost) []string {
		var out []string
		h := host()
		if h != nil {
			out = append(out, h.PolicyFeatures()...)
		}
		if p.frame == nil {
			for _, f := range chromiumPolicyFeatures {
				if !hosted(h, f) {
					out = append(out, f)
				}
			}
		}
		return out
	}
	pp.Method("features", 0, func(c *Call) js.Value {
		return w.StrArray(policyFeatures(ph(c)))
	})
	pp.Method("allowedFeatures", 0, func(c *Call) js.Value {
		p := ph(c)
		h := host()
		var out []string
		for _, f := range policyFeatures(p) {
			if hosted(h, f) && h.PolicyAllows(p.frame, f, "") || !hosted(h, f) && defaultAllowed(p, f) {
				out = append(out, f)
			}
		}
		return w.StrArray(out)
	})
	pp.Method("getAllowlistForFeature", 1, func(c *Call) js.Value {
		p := ph(c)
		f, ok := feature(c)
		h := host()
		if !ok {
			return w.NewArray()
		}
		if hosted(h, f) {
			return w.StrArray(h.PolicyAllowlist(p.frame, f))
		}
		if defaultAllowed(p, f) {
			return w.StrArray([]string{w.effOrigin().Serialize()})
		}
		return w.NewArray()
	})

	// [SameObject] per document and per iframe element
	policyOf := func(n, frame *dom.Node) js.Value {
		return w.cachedObject(n, "webapi.featurePolicy", func() js.Value {
			return w.rt.NewHostObject(pp.JS, &policyHost{frame: frame}).Value()
		})
	}
	if d := w.classes["Document"]; d != nil {
		d.Getter("featurePolicy", func(c *Call) js.Value {
			c.Doc()
			return policyOf(c.Node(), nil)
		})
	}
	if f := w.classes["HTMLIFrameElement"]; f != nil {
		f.Getter("featurePolicy", func(c *Call) js.Value {
			n := c.Node()
			return policyOf(n, n)
		})
	}
}

// chromiumPolicyFeatures are the policy-controlled features Chromium 156
// lists for a top-level document (allowedFeatures, measured).
var chromiumPolicyFeatures = strings.Fields(`accelerometer aria-notify autoplay
browsing-topics camera captured-surface-control ch-device-memory ch-downlink
ch-dpr ch-ect ch-prefers-color-scheme ch-prefers-reduced-motion
ch-prefers-reduced-transparency ch-rtt ch-save-data ch-ua ch-ua-arch
ch-ua-bitness ch-ua-form-factors ch-ua-full-version ch-ua-full-version-list
ch-ua-high-entropy-values ch-ua-mobile ch-ua-model ch-ua-platform
ch-ua-platform-version ch-ua-wow64 ch-viewport-height ch-viewport-width
ch-width clipboard-read clipboard-write compute-pressure
cross-origin-isolated deferred-fetch deferred-fetch-minimal
digital-credentials-create digital-credentials-get display-capture
encrypted-media fullscreen gamepad geolocation gyroscope hid
identity-credentials-get idle-detection interest-cohort keyboard-map
language-detector language-model local-fonts local-network
local-network-access loopback-network magnetometer
media-playback-while-not-visible microphone midi
on-device-speech-recognition otp-credentials payment picture-in-picture
private-state-token-issuance private-state-token-redemption
publickey-credentials-create publickey-credentials-get screen-wake-lock
serial speaker-selection storage-access summarizer sync-xhr translator
unload usb window-management xr-spatial-tracking`)

var chromiumPolicyFeatureSet = sync.OnceValue(func() map[string]bool {
	m := make(map[string]bool, len(chromiumPolicyFeatures))
	for _, f := range chromiumPolicyFeatures {
		m[f] = true
	}
	return m
})
