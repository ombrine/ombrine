package engine

// The state of Permissions Policy as scripts read it through
// document.featurePolicy and HTMLIFrameElement.featurePolicy
// (webapi.PermissionsPolicyHost). It reports exactly what permpolicy.go
// enforces: the same features, the same evaluation.

import (
	"net/url"

	"browser/dom"
	"browser/internal/origin"
)

// PolicyFeatures implements webapi.PermissionsPolicyHost.
func (h webHost) PolicyFeatures() []string {
	out := make([]string, len(permFeatureNames))
	copy(out, permFeatureNames[:])
	return out
}

// policyOrigin parses the origin argument of allowsFeature (a URL or a
// serialized origin). ok is false when it has no tuple origin.
func policyOrigin(s string) (origin.Origin, bool) {
	if len(s) > maxPPHeaderBytes {
		return origin.Origin{}, false
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return origin.Origin{}, false
	}
	o := origin.FromURL(u)
	return o, !o.IsOpaque()
}

// PolicyAllows implements webapi.PermissionsPolicyHost. For the document
// it is "is feature enabled in document for origin". For a frame element
// it is the same question asked of a document of the frame's declared
// origin loaded there without a Permissions-Policy header: the inherited
// policy of the container, then the default allowlist ('self' for every
// feature here).
func (h webHost) PolicyAllows(frame *dom.Node, feature, org string) bool {
	ds := h.ds
	f, ok := permFeatureByName(feature)
	if ds == nil || !ok {
		return false
	}
	self := ds.org
	if frame != nil {
		self = ds.frameDeclaredOrigin(frame)
	}
	o := self
	if org != "" {
		if o, ok = policyOrigin(org); !ok {
			return false
		}
	}
	if frame == nil {
		return ds.featureEnabledFor(f, o, 0)
	}
	return ds.containerEnabled(frame, f, self, 0) && o.SameOrigin(self)
}

// PolicyAllowlist implements webapi.PermissionsPolicyHost.
func (h webHost) PolicyAllowlist(frame *dom.Node, feature string) []string {
	ds := h.ds
	f, ok := permFeatureByName(feature)
	if ds == nil || !ok || !h.PolicyAllows(frame, feature, "") {
		return nil
	}
	if frame != nil {
		return []string{ds.frameDeclaredOrigin(frame).Serialize()}
	}
	if dp := ds.p.capt.docs[ds]; dp != nil && dp.header != nil && dp.header[f].declared {
		a := &dp.header[f]
		if a.all {
			return []string{"*"}
		}
		var out []string
		if a.self {
			out = append(out, ds.org.Serialize())
		}
		for _, x := range a.origins {
			out = append(out, x.Serialize())
		}
		return out
	}
	return []string{ds.org.Serialize()} // default allowlist 'self'
}
