package engine

import (
	"strings"
	"testing"
)

// The policy state document.featurePolicy and iframe.featurePolicy read
// (webapi.PermissionsPolicyHost) is the one permpolicy.go enforces. The
// expected values of the frame cases were measured in Chromium 156 with
// the same markup.
func TestFeaturePolicyHostState(t *testing.T) {
	fakeCapture(t)
	b := newServer(t, map[string]string{"/c": "<p>c"})
	top := `<iframe id=same src="/c"></iframe>` +
		`<iframe id=sameallow allow="camera 'none'; microphone *; autoplay" src="/c"></iframe>` +
		`<iframe id=cross src="` + b.URL + `/c"></iframe>` +
		`<iframe id=crossallow allow="camera; microphone *; autoplay 'none'; display-capture 'src'; publickey-credentials-get 'self'" src="` + b.URL + `/c"></iframe>`
	a := newServer(t, map[string]string{"/": top, "/c": "<p>c"})
	cp := newCapPage(t, true)
	cp.load(a.URL + "/")
	cp.waitFor("frames", func(d *Doc) bool { return docAt(d, "crossallow") != nil && docAt(d, "same") != nil })
	cp.do(func(d *Doc) {
		h := webHost{d.ds.h}
		if got := strings.Join(h.PolicyFeatures(), ","); got != strings.Join(permFeatureNames[:], ",") {
			t.Errorf("features %q", got)
		}
		// row: allowsFeature(f), allowsFeature(f, "https://example.com"),
		// allowsFeature(f, top origin), allowsFeature(f, b origin), allowlist
		row := func(h webHost, frameID, f string) string {
			var el = d.ds.doc.GetElementByID(frameID)
			if frameID != "" && el == nil {
				t.Fatalf("no frame %q", frameID)
			}
			var s []string
			for _, o := range []string{"", "https://example.com", a.URL, b.URL + "/some/path"} {
				if h.PolicyAllows(el, f, o) {
					s = append(s, "true")
				} else {
					s = append(s, "false")
				}
			}
			return strings.Join(s, "|") + "|" + strings.Join(h.PolicyAllowlist(el, f), ",")
		}
		for _, c := range []struct{ frame, feature, want string }{
			{"", "camera", "true|false|true|false|" + a.URL},
			{"", "cross-origin-isolated", "true|false|true|false|" + a.URL},
			{"", "bogus", "false|false|false|false|"},
			{"same", "camera", "true|false|true|false|" + a.URL},
			{"sameallow", "camera", "false|false|false|false|"},
			{"sameallow", "microphone", "true|false|true|false|" + a.URL},
			{"sameallow", "autoplay", "true|false|true|false|" + a.URL},
			{"cross", "camera", "false|false|false|false|"},
			{"crossallow", "camera", "true|false|false|true|" + b.URL},
			{"crossallow", "microphone", "true|false|false|true|" + b.URL},
			{"crossallow", "autoplay", "false|false|false|false|"},
			{"crossallow", "display-capture", "true|false|false|true|" + b.URL},
			{"crossallow", "publickey-credentials-get", "false|false|false|false|"},
		} {
			if got := row(h, c.frame, c.feature); got != c.want {
				t.Errorf("%q %s: %s, want %s", c.frame, c.feature, got, c.want)
			}
		}
		// origins that are no tuple origin are never allowed
		for _, o := range []string{"not a url", "null", "/relative", "data:text/plain,x", strings.Repeat("x", 1<<20)} {
			if h.PolicyAllows(nil, "camera", o) {
				t.Errorf("origin %.20q allowed", o)
			}
		}
		// the frames' own documents agree with what the container reports
		for _, c := range []struct {
			frame, feature string
			want           bool
		}{{"same", "camera", true}, {"sameallow", "camera", false}, {"cross", "camera", false},
			{"crossallow", "camera", true}, {"crossallow", "autoplay", false}} {
			fh := webHost{docAt(d, c.frame).h}
			if got := fh.PolicyAllows(nil, c.feature, ""); got != c.want {
				t.Errorf("document in %q: %s = %v", c.frame, c.feature, got)
			}
			el := d.ds.doc.GetElementByID(c.frame)
			if got := h.PolicyAllows(el, c.feature, ""); got != c.want {
				t.Errorf("frame element %q: %s = %v", c.frame, c.feature, got)
			}
		}
		if got := strings.Join(webHost{docAt(d, "crossallow").h}.PolicyAllowlist(nil, "camera"), ","); got != b.URL {
			t.Errorf("allowlist inside the cross-origin frame: %q", got)
		}
		// a frame element that is not in the document: the parent's origin
		det := d.ds.doc.CreateElement("iframe")
		if got := row(h, "", "camera"); !h.PolicyAllows(det, "camera", "") || strings.Join(h.PolicyAllowlist(det, "camera"), ",") != a.URL {
			t.Errorf("detached frame (document row %s)", got)
		}
	})
}

// The Permissions-Policy header shows in the document's allowlists.
func TestFeaturePolicyHostHeader(t *testing.T) {
	fakeCapture(t)
	child := newHdrServer(t, map[string]hdrPage{"/c": {body: "<p>c"}})
	srv := newHdrServer(t, map[string]hdrPage{
		"/": {hdr: map[string]string{"Permissions-Policy": `camera=(), microphone=*, autoplay=(self "` + child.URL + `")`},
			body: `<iframe id=f allow="autoplay; microphone" src="` + child.URL + `/c"></iframe>`},
	})
	cp := newCapPage(t, true)
	cp.load(srv.URL + "/")
	cp.waitFor("frame", func(d *Doc) bool { return docAt(d, "f") != nil })
	cp.do(func(d *Doc) {
		h := webHost{d.ds.h}
		list := func(f string) string { return strings.Join(h.PolicyAllowlist(nil, f), ",") }
		if h.PolicyAllows(nil, "camera", "") || list("camera") != "" {
			t.Errorf("camera=(): allowlist %q", list("camera"))
		}
		if !h.PolicyAllows(nil, "microphone", "https://example.com") || list("microphone") != "*" {
			t.Errorf("microphone=*: allowlist %q", list("microphone"))
		}
		if !h.PolicyAllows(nil, "autoplay", child.URL) || h.PolicyAllows(nil, "autoplay", "https://example.com") ||
			list("autoplay") != srv.URL+","+child.URL {
			t.Errorf("autoplay: allowlist %q", list("autoplay"))
		}
		if list("display-capture") != srv.URL {
			t.Errorf("default allowlist %q", list("display-capture"))
		}
		el := d.ds.doc.GetElementByID("f")
		if !h.PolicyAllows(el, "autoplay", "") || !h.PolicyAllows(el, "microphone", "") || h.PolicyAllows(el, "camera", "") {
			t.Error("frame policy under the header")
		}
	})
}
