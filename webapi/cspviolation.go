package webapi

// SecurityPolicyViolationEvent (CSP3 §5.1 "Violation DOM events") and the
// hook the engine's CSP enforcement calls to fire one (CSP3 §5.3 "Report
// a violation", the event part only).
//
// The constructor follows the specification (and Firefox): the EventInit
// members apply as for any event. Chromium ignores them and always makes
// a bubbling, composed, non-cancelable event, and its lineNumber and
// columnNumber are IDL longs; both differences are left alone (oracle
// cases do not probe them).
//
// Reports (report-uri, report-to) are never sent: there is no reporting
// endpoint support (webapi/TODO.md).

import (
	"net/url"
	"strings"

	"browser/dom"
	"browser/js"
)

// CSPViolation describes one Content Security Policy violation (CSP3
// §2.4 "violation") as the enforcement code reports it to
// Window.ReportCSPViolation; it also holds the attributes of a
// SecurityPolicyViolationEvent (EventData.CSP).
type CSPViolation struct {
	// Element is the element of an inline violation (an inline <script>
	// or <style>, the element of an event handler content attribute or
	// style attribute). Request violations (a blocked <script src> or
	// <img src>) have none (CSP3 §2.4.2; Chromium also targets the
	// document). The event targets Element while it is in the window's
	// document, otherwise the document (a worker: its global).
	Element *dom.Node

	// DocumentURI is the document's URL stripped for reports; empty:
	// the window's document (worker: script) URL, stripped.
	DocumentURI string
	// Referrer is the document's referrer; empty: document.referrer.
	Referrer string
	// BlockedURI is "inline", "eval", "wasm-eval", "trusted-types-policy",
	// "trusted-types-sink", or a URL (pass it through StripURLForReport).
	BlockedURI string
	// EffectiveDirective is the directive whose enforcement caused the
	// violation (e.g. "script-src-elem", "img-src").
	EffectiveDirective string
	// ViolatedDirective is the historical alias; empty: EffectiveDirective.
	ViolatedDirective string
	// OriginalPolicy is the serialized policy that was violated.
	OriginalPolicy string
	// SourceFile, LineNumber and ColumnNumber locate the script that
	// caused the violation, if any.
	SourceFile               string
	LineNumber, ColumnNumber uint32
	// Sample is the start of the inline script, style or eval'd string
	// when the directive has 'report-sample' (cut to 40 characters).
	Sample string
	// ReportOnly gives disposition "report" (a Report-Only policy);
	// otherwise "enforce".
	ReportOnly bool
	// StatusCode is the HTTP status of the document's response (0 when
	// it was not fetched over HTTP).
	StatusCode uint16
}

const (
	// maxCSPViolationEvents bounds the securitypolicyviolation events of
	// one window (document or worker global), so a page provoking
	// violations in a loop cannot flood its task queue; later violations
	// are dropped.
	maxCSPViolationEvents = 100
	// maxCSPReportString caps each string attribute of a fired event
	// (an originalPolicy is a header value of any size).
	maxCSPReportString = 16 << 10
	// cspSampleLen is CSP3's sample length (§5.3 step 3: "the first 40
	// characters").
	cspSampleLen = 40
)

// StripURLForReport implements CSP3 §5.4 "Strip URL for use in reports":
// a URL whose scheme is not http(s) or ws(s) reports its scheme only;
// otherwise the fragment and credentials are removed.
func StripURLForReport(u *url.URL) string {
	if u == nil {
		return ""
	}
	if s := strings.ToLower(u.Scheme); s != "http" && s != "https" && s != "ws" && s != "wss" {
		return s // (Chromium keeps WebSocket URLs, as HTTP(S) ones)
	}
	c := *u
	c.Fragment, c.RawFragment, c.User = "", "", nil
	return c.String()
}

// ReportCSPViolation queues a task that fires a trusted
// securitypolicyviolation event (bubbling, composed, not cancelable) for
// v: at v.Element when it is in the window's document, else at the
// document, else (a worker) at the global. At most
// maxCSPViolationEvents are queued per window. Goroutine-safe.
func (w *Window) ReportCSPViolation(v CSPViolation) {
	if w.closed || w.cspViolations.Add(1) > maxCSPViolationEvents {
		return
	}
	w.Post("csp-violation", func() { w.fireCSPViolation(v) })
}

// fireCSPViolation is the task of ReportCSPViolation (CSP3 §5.3 step 4).
func (w *Window) fireCSPViolation(v CSPViolation) {
	if w.closed {
		return
	}
	var target dom.EventTarget = w
	if w.doc != nil {
		target = &w.doc.Node
		if el := v.Element; el != nil && el.ShadowIncludingRoot() == &w.doc.Node {
			target = el
		}
	}
	if v.DocumentURI == "" {
		v.DocumentURI = StripURLForReport(w.docURL())
	}
	if v.Referrer == "" && w.doc != nil {
		if r, ok := w.host.(Referrerer); ok {
			v.Referrer = r.Referrer()
		}
	}
	if v.ViolatedDirective == "" {
		v.ViolatedDirective = v.EffectiveDirective
	}
	if v.BlockedURI != "trusted-types-sink" { // "<sink>|<40 characters>" (internal/csp bounds it)
		v.Sample = truncRunes(v.Sample, cspSampleLen)
		if v.BlockedURI == "eval" {
			// Chromium cuts eval/Function/string-timer samples to 40
			// characters, then strips white space (inline samples are
			// stripped first, by internal/csp)
			v.Sample = strings.TrimSpace(v.Sample)
		}
	}
	for _, s := range []*string{&v.DocumentURI, &v.Referrer, &v.BlockedURI, &v.EffectiveDirective,
		&v.ViolatedDirective, &v.OriginalPolicy, &v.SourceFile} {
		*s = truncRunes(*s, maxCSPReportString)
	}
	v.Element = nil
	ev := dom.NewEvent("securitypolicyviolation", true, false)
	ev.Composed = true
	ev.Interface = "SecurityPolicyViolationEvent"
	ev.Detail = &EventData{CSP: &v}
	w.DispatchTo(target, ev)
}

// truncRunes returns the first n characters of s.
func truncRunes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	i := 0
	for k := range s {
		if i == n {
			return s[:k]
		}
		i++
	}
	return s
}

// installSecurityPolicyViolationEvent defines SecurityPolicyViolationEvent
// (window and worker globals).
func (w *Window) installSecurityPolicyViolationEvent() {
	const name = "SecurityPolicyViolationEvent"
	cl := w.DefineClass(name, "Event", func(c *Call) js.Value {
		c.Need(1)
		e := dom.NewEvent(c.Str(0), false, false)
		e.Interface = name
		e.TimeStamp = w.nowMS()
		v := &CSPViolation{}
		e.Detail = &EventData{wrapper: c.This.Object(), wrapperW: w, CSP: v}
		dict := c.Arg(1).Object()
		if !c.Arg(1).IsNullish() && dict == nil {
			c.TypeError("Failed to construct '%s': The provided value is not of type '%sInit'.", name, name)
		}
		w.initEventDict(c, e, dict)
		if dict != nil {
			// dictionary members in lexicographic order (WebIDL)
			get := func(k string) (js.Value, bool) {
				x := c.Get(dict, k)
				return x, !x.IsUndefined()
			}
			str := func(k string, dst *string, usv bool) {
				if x, ok := get(k); ok {
					*dst = w.toStr(x)
					if usv {
						*dst = usvString(*dst)
					}
				}
			}
			str("blockedURI", &v.BlockedURI, true)
			if x, ok := get("columnNumber"); ok {
				v.ColumnNumber = toUint32(w.toNum(x))
			}
			if x, ok := get("disposition"); ok {
				switch s := w.toStr(x); s {
				case "enforce":
				case "report":
					v.ReportOnly = true
				default:
					c.TypeError("Failed to construct '%s': Failed to read the 'disposition' property from '%sInit': The provided value '%s' is not a valid enum value of type SecurityPolicyViolationEventDisposition.", name, name, truncRunes(s, 64))
				}
			}
			str("documentURI", &v.DocumentURI, true)
			str("effectiveDirective", &v.EffectiveDirective, false)
			if x, ok := get("lineNumber"); ok {
				v.LineNumber = toUint32(w.toNum(x))
			}
			str("originalPolicy", &v.OriginalPolicy, false)
			str("referrer", &v.Referrer, true)
			str("sample", &v.Sample, false)
			str("sourceFile", &v.SourceFile, true)
			if x, ok := get("statusCode"); ok {
				v.StatusCode = uint16(toUint32(w.toNum(x)))
			}
			str("violatedDirective", &v.ViolatedDirective, false)
		}
		c.This.Object().SetHost(e)
		return js.Undefined
	}, 1)
	csp := func(c *Call) *CSPViolation {
		if d := eventData(HostAs[*dom.Event](c)); d != nil && d.CSP != nil {
			return d.CSP
		}
		return &CSPViolation{}
	}
	// attribute order as in Chromium's IDL
	cl.Getter("documentURI", func(c *Call) js.Value { return Str(csp(c).DocumentURI) })
	cl.Getter("referrer", func(c *Call) js.Value { return Str(csp(c).Referrer) })
	cl.Getter("blockedURI", func(c *Call) js.Value { return Str(csp(c).BlockedURI) })
	cl.Getter("violatedDirective", func(c *Call) js.Value { return Str(csp(c).ViolatedDirective) })
	cl.Getter("effectiveDirective", func(c *Call) js.Value { return Str(csp(c).EffectiveDirective) })
	cl.Getter("originalPolicy", func(c *Call) js.Value { return Str(csp(c).OriginalPolicy) })
	cl.Getter("disposition", func(c *Call) js.Value {
		if csp(c).ReportOnly {
			return Str("report")
		}
		return Str("enforce")
	})
	cl.Getter("sourceFile", func(c *Call) js.Value { return Str(csp(c).SourceFile) })
	cl.Getter("statusCode", func(c *Call) js.Value { return Int(int(csp(c).StatusCode)) })
	cl.Getter("lineNumber", func(c *Call) js.Value { return Num(float64(csp(c).LineNumber)) })
	cl.Getter("columnNumber", func(c *Call) js.Value { return Num(float64(csp(c).ColumnNumber)) })
	cl.Getter("sample", func(c *Call) js.Value { return Str(csp(c).Sample) })
}
