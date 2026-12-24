package contentblock

import (
	"bytes"
	"image"
	"image/png"
	"strings"
	"sync"
)

// Redirect resources: the small neutered replacements `$redirect=` and
// `$redirect-rule=` rules may answer a blocked request with (uBlock
// Origin's names and aliases). Pages that break when a script, frame or
// image is missing get an inert stand-in instead. Everything here is
// written for this browser; names we do not have make the rule ignored.

// Resource is a built-in redirect resource.
type Resource struct {
	Name        string // canonical name
	ContentType string
	// Types are the request types it may answer: a redirect to a
	// resource of another kind just blocks.
	Types ReqType
	body  func() []byte
}

// Body returns the resource's bytes (a fresh copy).
func (r *Resource) Body() []byte { return append([]byte(nil), r.body()...) }

const (
	// jsTypes: noop.js only; the library stand-ins answer scripts alone
	// (as a fetch()/XHR body they would be the wrong kind of answer)
	jsTypes   = TypeScript | TypeXHR | TypeOther
	textTypes = networkTypes &^ TypeWebSocket
)

func static(s string) func() []byte { b := []byte(s); return func() []byte { return b } }

// transparentGIF is a 1x1 transparent GIF (43 bytes).
const transparentGIF = "GIF89a\x01\x00\x01\x00\x80\x00\x00\x00\x00\x00\xff\xff\xff!\xf9\x04\x01\x00\x00\x00\x00" +
	",\x00\x00\x00\x00\x01\x00\x01\x00\x00\x02\x02D\x01\x00;"

// transparentPNG returns a w×h fully transparent PNG, encoded once.
func transparentPNG(w, h int) func() []byte {
	var once sync.Once
	var b []byte
	return func() []byte {
		once.Do(func() {
			var buf bytes.Buffer
			_ = png.Encode(&buf, image.NewNRGBA(image.Rect(0, 0, w, h)))
			b = buf.Bytes()
		})
		return b
	}
}

// eventCallbacks is shared by the analytics stubs: pages that wait for
// a tag's callback before they continue (a link that navigates once the
// click is "tracked", anti-flicker snippets hiding the page until the
// tag manager loads) get their callbacks called at once.
const eventCallbacks = `
  var run = function(o) {
    try {
      if (!o) return;
      if (typeof o.eventCallback === 'function') setTimeout(o.eventCallback, 0);
      else if (o.length >= 3 && o[0] === 'event' && o[2] && typeof o[2].event_callback === 'function') setTimeout(o[2].event_callback, 0);
    } catch (e) {}
  };
  var dl = w.dataLayer;
  if (dl && typeof dl.length === 'number' && typeof dl.push === 'function') {
    for (var i = 0; i < dl.length && i < 1000; i++) run(dl[i]);
    var push = dl.push;
    dl.push = function() {
      for (var i = 0; i < arguments.length; i++) run(arguments[i]);
      return push.apply(this, arguments);
    };
    try { if (dl.hide && typeof dl.hide.end === 'function') { dl.hide.end(); dl.hide.end = function() {}; } } catch (e) {}
  }
`

// gaAnalyticsJS stands in for analytics.js (and gtag.js): ga() exists,
// trackers do nothing, hitCallback and gtag event callbacks run.
const gaAnalyticsJS = `(function() {
  'use strict';
  var w = window;
  var noop = function() {};
  var tracker = { get: function() {}, set: noop, send: noop, require: noop, provide: noop };
  var name = typeof w.GoogleAnalyticsObject === 'string' ? w.GoogleAnalyticsObject : 'ga';
  var old = w[name];
  var ga = function() {
    var n = arguments.length;
    if (n === 0) return;
    var last = arguments[n - 1];
    try {
      if (typeof last === 'function') { last(tracker); return; }
      if (last && typeof last === 'object' && typeof last.hitCallback === 'function') last.hitCallback();
    } catch (e) {}
  };
  ga.create = function() { return tracker; };
  ga.getByName = function() { return tracker; };
  ga.getAll = function() { return [tracker]; };
  ga.remove = noop;
  ga.loaded = true;
  w[name] = ga;
  if (old && old.q && typeof old.q.length === 'number') {
    for (var i = 0; i < old.q.length && i < 1000; i++) { try { ga.apply(null, old.q[i]); } catch (e) {} }
  }
` + eventCallbacks + `})();
`

// gaLegacyJS stands in for the old ga.js (_gaq, _gat).
const gaLegacyJS = `(function() {
  'use strict';
  var w = window;
  var noop = function() {};
  var tracker = {};
  var names = ['_addIgnoredOrganic', '_addIgnoredRef', '_addItem', '_addOrganic', '_addTrans', '_clearIgnoredOrganic',
    '_clearIgnoredRef', '_clearOrganic', '_cookiePathCopy', '_deleteCustomVar', '_link', '_linkByPost',
    '_setAccount', '_setAllowAnchor', '_setAllowHash', '_setAllowLinker', '_setCampContentKey', '_setCampMediumKey',
    '_setCampNameKey', '_setCampNOKey', '_setCampSourceKey', '_setCampTermKey', '_setCampaignCookieTimeout',
    '_setCampaignTrack', '_setClientInfo', '_setCookiePath', '_setCookiePersistence', '_setCustomVar',
    '_setDetectFlash', '_setDetectTitle', '_setDomainName', '_setLocalGifPath', '_setLocalRemoteServerMode',
    '_setLocalServerMode', '_setReferrerOverride', '_setRemoteServerMode', '_setSampleRate', '_setSessionTimeout',
    '_setSiteSpeedSampleRate', '_setSessionCookieTimeout', '_setVar', '_setVisitorCookieTimeout', '_trackEvent',
    '_trackPageLoadTime', '_trackPageview', '_trackSocial', '_trackTiming', '_trackTrans', '_visitCode', '_set',
    '_anonymizeIp', '_forceSSL', '_initData'];
  for (var i = 0; i < names.length; i++) tracker[names[i]] = noop;
  tracker._getLinkerUrl = function(u) { return u; };
  tracker._getName = function() { return ''; };
  tracker._getAccount = function() { return ''; };
  tracker._getVersion = function() { return ''; };
  tracker._getVisitorCustomVar = noop;
  var gat = {
    _createTracker: function() { return tracker; },
    _getTracker: function() { return tracker; },
    _getTrackerByName: function() { return tracker; },
    _anonymizeIp: noop, _forceSSL: noop, _createAsyncTracker: function() { return tracker; },
    _getAsyncTracker: function() { return tracker; }
  };
  var gaq = {
    _createAsyncTracker: function() { return tracker; },
    _getAsyncTracker: function() { return tracker; },
    push: function() {
      for (var i = 0; i < arguments.length; i++) {
        var a = arguments[i];
        try {
          if (typeof a === 'function') { a(); continue; }
          if (a && a[0] === '_set' && a[1] === 'hitCallback' && typeof a[2] === 'function') a[2]();
        } catch (e) {}
      }
      return 0;
    }
  };
  var old = w._gaq;
  w._gat = gat;
  w._gaq = gaq;
  if (old && typeof old.length === 'number') {
    for (var j = 0; j < old.length && j < 1000; j++) gaq.push(old[j]);
  }
})();
`

// gtmJS stands in for Google Tag Manager's gtm.js.
const gtmJS = `(function() {
  'use strict';
  var w = window;
  if (typeof w.google_tag_manager !== 'object' || w.google_tag_manager === null) w.google_tag_manager = {};
` + eventCallbacks + `})();
`

// adsByGoogleJS stands in for adsbygoogle.js: push() accepts ad slots and
// fills none.
const adsByGoogleJS = `(function() {
  'use strict';
  var w = window;
  w.adsbygoogle = { loaded: true, push: function() {} };
})();
`

// gptJS stands in for Google Publisher Tag (gpt.js): googletag.cmd runs
// the queued functions at once, slots and services accept every call
// and display nothing, so pages waiting on GPT go on without ads.
const gptJS = `(function() {
  'use strict';
  var w = window;
  var noop = function() {};
  var chain = function(o, names) {
    for (var i = 0; i < names.length; i++) o[names[i]] = function() { return o; };
    return o;
  };
  var slot = function(path, id) {
    var s = chain({}, ['addService', 'clearCategoryExclusions', 'clearTargeting', 'defineSizeMapping',
      'setCategoryExclusion', 'setClickUrl', 'setCollapseEmptyDiv', 'setConfig', 'setForceSafeFrame',
      'setSafeFrameConfig', 'setTargeting', 'updateTargetingFromMap']);
    s.getAdUnitPath = function() { return path || ''; };
    s.getSlotElementId = function() { return id || ''; };
    s.getTargeting = function() { return []; };
    s.getTargetingKeys = function() { return []; };
    s.getSizes = function() { return []; };
    s.getResponseInformation = function() { return null; };
    return s;
  };
  var slots = [];
  var service = function() {
    var o = chain({}, ['addEventListener', 'removeEventListener', 'clear', 'clearTargeting',
      'collapseEmptyDivs', 'disableInitialLoad', 'enableAsyncRendering', 'enableLazyLoad',
      'enableSingleRequest', 'enableVideoAds', 'refresh', 'set', 'setCentering', 'setCookieOptions',
      'setForceSafeFrame', 'setLocation', 'setPrivacySettings', 'setPublisherProvidedId',
      'setRequestNonPersonalizedAds', 'setSafeFrameConfig', 'setTagForChildDirectedTreatment',
      'setTargeting', 'setVideoContent', 'updateCorrelator']);
    o.getSlots = function() { return slots.slice(); };
    o.getTargeting = function() { return []; };
    o.getTargetingKeys = function() { return []; };
    o.isInitialLoadDisabled = function() { return false; };
    o.display = noop;
    return o;
  };
  var pubads = service(), companion = service(), content = service();
  var run = function(f) { try { if (typeof f === 'function') f(); } catch (e) {} };
  var old = w.googletag && w.googletag.cmd;
  var g = {
    apiReady: true, pubadsReady: true,
    cmd: { push: function() { for (var i = 0; i < arguments.length; i++) run(arguments[i]); return 0; } },
    pubads: function() { return pubads; },
    companionAds: function() { return companion; },
    content: function() { return content; },
    defineSlot: function(path, size, id) { var s = slot(path, id); slots.push(s); return s; },
    defineOutOfPageSlot: function(path, id) { var s = slot(path, id); slots.push(s); return s; },
    destroySlots: function() { slots = []; return true; },
    disablePublisherConsole: noop, display: noop, enableServices: noop, openConsole: noop,
    setAdIframeTitle: noop, setConfig: noop,
    sizeMapping: function() { var m = { addSize: function() { return m; }, build: function() { return []; } }; return m; },
    getVersion: function() { return ''; },
    secureSignalProviders: { push: noop, clearAllCache: noop }
  };
  w.googletag = g;
  if (old && typeof old.length === 'number') {
    for (var i = 0; i < old.length && i < 1000; i++) run(old[i]);
  }
})();
`

// resources lists the built-in resources; aliases maps every other
// accepted name (uBO and ABP spellings) to a canonical one.
var resources = []*Resource{
	{Name: "noop.js", ContentType: "application/javascript", Types: jsTypes, body: static("(function() {})();\n")},
	{Name: "noop.css", ContentType: "text/css", Types: TypeStylesheet, body: static("")},
	{Name: "noop.html", ContentType: "text/html", Types: TypeSubdocument | TypeObject, body: static("<!DOCTYPE html>\n")},
	{Name: "noop.txt", ContentType: "text/plain", Types: textTypes, body: static("")},
	{Name: "noop.json", ContentType: "application/json", Types: TypeXHR | TypeOther, body: static("{}")},
	{Name: "1x1.gif", ContentType: "image/gif", Types: TypeImage, body: static(transparentGIF)},
	{Name: "2x2.png", ContentType: "image/png", Types: TypeImage, body: transparentPNG(2, 2)},
	{Name: "3x2.png", ContentType: "image/png", Types: TypeImage, body: transparentPNG(3, 2)},
	{Name: "32x32.png", ContentType: "image/png", Types: TypeImage, body: transparentPNG(32, 32)},
	{Name: "google-analytics_analytics.js", ContentType: "application/javascript", Types: TypeScript, body: static(gaAnalyticsJS)},
	{Name: "google-analytics_ga.js", ContentType: "application/javascript", Types: TypeScript, body: static(gaLegacyJS)},
	{Name: "googletagmanager_gtm.js", ContentType: "application/javascript", Types: TypeScript, body: static(gtmJS)},
	{Name: "googlesyndication_adsbygoogle.js", ContentType: "application/javascript", Types: TypeScript, body: static(adsByGoogleJS)},
	{Name: "googletagservices_gpt.js", ContentType: "application/javascript", Types: TypeScript, body: static(gptJS)},
}

var aliases = map[string]string{
	"noopjs": "noop.js", "abp-resource:blank-js": "noop.js",
	"noopcss": "noop.css", "abp-resource:blank-css": "noop.css",
	"noopframe": "noop.html", "noop-frame": "noop.html", "abp-resource:blank-html": "noop.html",
	"nooptext": "noop.txt", "abp-resource:blank-text": "noop.txt",
	"noopjson":            "noop.json",
	"1x1-transparent.gif": "1x1.gif", "abp-resource:1x1-transparent-gif": "1x1.gif",
	"2x2-transparent.png": "2x2.png", "abp-resource:2x2-transparent-png": "2x2.png",
	"3x2-transparent.png": "3x2.png", "abp-resource:3x2-transparent-png": "3x2.png",
	"32x32-transparent.png": "32x32.png", "abp-resource:32x32-transparent-png": "32x32.png",
	"google-analytics.com/analytics.js":    "google-analytics_analytics.js",
	"googletagmanager_gtag.js":             "google-analytics_analytics.js",
	"googletagmanager.com/gtag/js":         "google-analytics_analytics.js",
	"google-analytics.com/ga.js":           "google-analytics_ga.js",
	"googletagmanager.com/gtm.js":          "googletagmanager_gtm.js",
	"googlesyndication.com/adsbygoogle.js": "googlesyndication_adsbygoogle.js",
	"googlesyndication-adsbygoogle":        "googlesyndication_adsbygoogle.js",
	"googletagservices.com/gpt.js":         "googletagservices_gpt.js",
	"googletagservices-gpt":                "googletagservices_gpt.js",
}

// lookupResource finds a resource by name or alias.
func lookupResource(name string) (*Resource, bool) {
	name = strings.TrimSpace(name)
	if len(name) > 64 {
		return nil, false
	}
	if c, ok := aliases[name]; ok {
		name = c
	}
	for _, r := range resources {
		if r.Name == name {
			return r, true
		}
	}
	return nil, false
}

// LookupResource returns the built-in redirect resource called name.
func LookupResource(name string) (*Resource, bool) { return lookupResource(name) }
