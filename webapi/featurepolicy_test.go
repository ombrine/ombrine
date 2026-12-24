package webapi_test

import (
	"strings"
	"testing"

	"browser/dom"
	"browser/webapi"
	"browser/webapi/webapitest"
)

// fakePolicyHost is a webapi.PermissionsPolicyHost with two features:
// "camera" (allowlist 'self'; disabled in frames with allow="camera
// 'none'") and "sync-xhr" (allowlist *).
type fakePolicyHost struct {
	*webapitest.Host
	calls []string
}

const fakePolicyOrigin = "https://policy.example"

func (h *fakePolicyHost) PolicyFeatures() []string { return []string{"camera", "sync-xhr"} }

func (h *fakePolicyHost) PolicyAllows(frame *dom.Node, feature, origin string) bool {
	h.calls = append(h.calls, feature+"@"+origin)
	if frame != nil {
		if v, _ := frame.GetAttribute("allow"); strings.Contains(v, feature+" 'none'") {
			return false
		}
	}
	switch feature {
	case "camera":
		return origin == "" || origin == fakePolicyOrigin
	case "sync-xhr":
		return origin == "" || strings.HasPrefix(origin, "https://")
	}
	return false
}

func (h *fakePolicyHost) PolicyAllowlist(frame *dom.Node, feature string) []string {
	if !h.PolicyAllows(frame, feature, "") {
		return nil
	}
	if feature == "sync-xhr" {
		return []string{"*"}
	}
	return []string{fakePolicyOrigin}
}

// document.featurePolicy and iframe.featurePolicy: the surface is
// Chromium 156's (interface PermissionsPolicy, global FeaturePolicy).
func TestFeaturePolicy(t *testing.T) {
	var fh *fakePolicyHost
	e := webapitest.New(t, "<!doctype html><iframe id=f allow=\"camera 'none'\"></iframe>", webapitest.Options{
		URL:      fakePolicyOrigin + "/",
		WrapHost: func(h *webapitest.Host) webapi.Host { fh = &fakePolicyHost{Host: h}; return fh },
	})
	e.Run(`var fp = document.featurePolicy, f = document.getElementById("f");
		var D = (o, k) => { var d = Object.getOwnPropertyDescriptor(o, k); return d ? [d.configurable, d.enumerable, d.writable, typeof d.value, d.value && d.value.length, typeof d.get, typeof d.set].join() : "none"; };
		var T = fn => { try { return String(fn()); } catch (e) { return e.name + ": " + e.message; } };`)
	expectAll(e,
		`[typeof fp, Object.prototype.toString.call(fp), fp === document.featurePolicy, fp.constructor === FeaturePolicy, FeaturePolicy.name, FeaturePolicy.length, typeof PermissionsPolicy].join("|")`,
		"object|[object PermissionsPolicy]|true|true|PermissionsPolicy|0|undefined",
		`Object.getOwnPropertyNames(FeaturePolicy.prototype).sort().join()`, "allowedFeatures,allowsFeature,constructor,features,getAllowlistForFeature",
		`["allowedFeatures", "allowsFeature", "features", "getAllowlistForFeature"].map(k => D(FeaturePolicy.prototype, k)).join("|")`,
		"true,true,true,function,0,undefined,undefined|true,true,true,function,1,undefined,undefined|true,true,true,function,0,undefined,undefined|true,true,true,function,1,undefined,undefined",
		`[D(Document.prototype, "featurePolicy"), D(HTMLIFrameElement.prototype, "featurePolicy"), D(window, "FeaturePolicy")].join("|")`,
		"true,true,,undefined,,function,undefined|true,true,,undefined,,function,undefined|true,false,true,function,0,undefined,undefined",
		`Reflect.ownKeys(fp).length`, "0",
		`T(() => new FeaturePolicy())`, "TypeError: Failed to construct 'PermissionsPolicy': Illegal constructor",
		// features: fresh, plain arrays
		// (the host's features first, then the others Chromium lists, with
		// their default allowlist 'self')
		`[fp.features().slice(0, 3).join(), fp.allowedFeatures().slice(0, 3).join(), fp.features().length == new Set(fp.features()).size, fp.features() !== fp.features(), Array.isArray(fp.features()), Object.isFrozen(fp.features())].join("|")`,
		"camera,sync-xhr,accelerometer|camera,sync-xhr,accelerometer|true|true|true|false",
		// allowsFeature(feature[, origin]): undefined is "no origin", any
		// other value is converted to a string
		`[fp.allowsFeature("camera"), fp.allowsFeature("camera", undefined), fp.allowsFeature("camera", "https://policy.example"), fp.allowsFeature("camera", "https://other.example"), fp.allowsFeature("camera", null), fp.allowsFeature("camera", ""), fp.allowsFeature({toString() { return "camera"; }})].join()`,
		"true,true,true,false,false,false,true",
		`[fp.allowsFeature("sync-xhr", "https://other.example"), fp.allowsFeature("bogus"), fp.allowsFeature(""), fp.allowsFeature("CAMERA"), fp.allowsFeature("x".repeat(100000))].join()`,
		"true,false,false,false,false",
		`[JSON.stringify(fp.getAllowlistForFeature("camera")), JSON.stringify(fp.getAllowlistForFeature("sync-xhr")), JSON.stringify(fp.getAllowlistForFeature("bogus")), JSON.stringify(fp.getAllowlistForFeature(""))].join("|")`,
		`["https://policy.example"]|["*"]|[]|[]`,
		`[T(() => fp.allowsFeature()), T(() => fp.getAllowlistForFeature())].map(s => /^TypeError: .*PermissionsPolicy.*1 argument required, but only 0 present\.$/.test(s)).join()`, "true,true",
		`[T(() => FeaturePolicy.prototype.features.call({})), T(() => Object.getOwnPropertyDescriptor(Document.prototype, "featurePolicy").get.call({}))].map(s => /^TypeError: .*Illegal invocation$/.test(s)).join()`, "true,true",
		// the frame element's policy is another object, asked about the frame
		`var p = f.featurePolicy; [p === f.featurePolicy, p !== fp, p instanceof FeaturePolicy, p.allowsFeature("camera"), p.allowedFeatures().join(), JSON.stringify(p.getAllowlistForFeature("camera")), p.allowsFeature("sync-xhr")].join("|")`,
		"true|true|true|false|sync-xhr|[]|true",
		`var g = document.createElement("iframe"); [g.featurePolicy.allowsFeature("camera"), g.featurePolicy !== p, g.featurePolicy === g.featurePolicy].join()`, "true,true,true",
		// other documents have a policy object of their own
		`var d2 = document.implementation.createHTMLDocument(""); [typeof d2.featurePolicy, d2.featurePolicy !== fp, d2.featurePolicy === d2.featurePolicy].join()`, "object,true,true",
	)
	if len(fh.calls) == 0 || fh.calls[0] != "camera@" {
		t.Fatalf("host calls: %q", fh.calls)
	}
	for _, c := range fh.calls {
		if len(c) > 1000 {
			t.Fatalf("over-long feature name reached the host (%d bytes)", len(c))
		}
	}
}

// Without a host that implements Permissions Policy the document's
// policy reports Chromium's features with their default allowlist 'self'.
func TestFeaturePolicyNoHost(t *testing.T) {
	e := webapitest.New(t, "<!doctype html><p>x", webapitest.Options{URL: "https://example.test/"})
	e.Expect(`var fp = document.featurePolicy; [fp.features().length, fp.allowedFeatures().length, fp.allowsFeature("camera"), fp.allowsFeature("camera", "https://other.test"), JSON.stringify(fp.getAllowlistForFeature("camera")), fp.allowsFeature("no-such-feature")].join()`, `78,78,true,false,["https://example.test"],false`)
}
