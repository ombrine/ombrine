package csp

import (
	"net/url"
)

// Console messages in Chromium's wording (Chromium 150, checked against a
// running Chromium: blink's ContentSecurityPolicy / CSPDirectiveList).

// requestVerb is Chromium's opening phrase for a blocked request per
// effective directive.
func requestVerb(effective string) string {
	switch effective {
	case ChildSrc:
		return "Creating a child context containing"
	case ConnectSrc:
		return "Connecting to"
	case FontSrc:
		return "Loading the font"
	case ImgSrc:
		return "Loading the image"
	case ManifestSrc:
		return "Loading a manifest from"
	case MediaSrc:
		return "Loading media from " // sic: Chromium prints two spaces before the URL
	case ObjectSrc:
		return "Loading plugin data from"
	case PrefetchSrc:
		return "Prefetching content from"
	case ScriptSrc, ScriptSrcElem:
		return "Loading the script"
	case StyleSrc, StyleSrcElem:
		return "Loading the stylesheet"
	case WorkerSrc:
		return "Creating a worker from"
	case BaseURI:
		return "Setting the document's base URI to"
	case NavigateTo:
		return "Navigating to"
	}
	return "Loading"
}

// consoleURL is the URL as printed in a message (without credentials,
// long URLs cut).
func consoleURL(u *url.URL) string {
	if u == nil {
		return ""
	}
	c := *u
	c.User = nil
	s := c.String()
	if len(s) > 512 {
		s = s[:512] + "..."
	}
	return s
}

const (
	msgBlocked    = " The action has been blocked."
	msgReportOnly = " The policy is report-only, so the violation has been logged but no further action has been taken."
	msgHashesNote = " Note that hashes do not apply to event handlers, style attributes and javascript: navigations unless the 'unsafe-hashes' keyword is present."
)

// ConsoleMessage returns the console error Chromium logs for the
// violation.
func (v *Violation) ConsoleMessage() string {
	final := msgBlocked
	if v.ReportOnly {
		final = msgReportOnly
	}
	fallback := ""
	if v.Directive != "" && v.Directive != v.EffectiveDirective {
		fallback = " Note that '" + v.EffectiveDirective + "' was not explicitly set, so '" + v.Directive + "' is used as a fallback."
	}
	quoted := "\"" + v.DirectiveText + "\"."
	switch v.Kind {
	case KindRequest:
		switch v.EffectiveDirective {
		case FrameSrc, FencedFrameSrc, FormAction:
			verb := "Framing"
			if v.EffectiveDirective == FormAction {
				verb = "Sending form data to"
			}
			if v.ReportOnly {
				return verb + " '" + consoleURL(v.URL) + "' violates the following report-only Content Security Policy directive: " +
					quoted + " The violation has been logged, but no further action has been taken." + fallback
			}
			return verb + " '" + consoleURL(v.URL) + "' violates the following Content Security Policy directive: " +
				quoted + " The request has been blocked." + fallback
		}
		return requestVerb(v.EffectiveDirective) + " '" + consoleURL(v.URL) +
			"' violates the following Content Security Policy directive: " + quoted + fallback + final
	case KindEval:
		msg := "Evaluating a string as JavaScript violates the following Content Security Policy directive because 'unsafe-eval' is not an allowed source of script: " + quoted
		if v.ReportOnly {
			msg += msgReportOnly
		}
		return msg
	case KindTTPolicy, KindTTSink:
		return v.ttConsoleMessage()
	case KindWasmEval:
		return "Compiling or instantiating a WebAssembly module violates the following Content Security policy directive because 'unsafe-eval' is not an allowed source of script: " + quoted + final
	}
	var what, hash string
	switch v.Kind {
	case KindHandler:
		what, hash = "Executing inline event handler", "sha256-..."
	case KindJavaScriptURL:
		what, hash = "Running the JavaScript URL", "sha256-..."
	case KindStyle:
		what, hash = "Applying inline style", v.hash
	default:
		what, hash = "Executing inline script", v.hash
	}
	msg := what + " violates the following Content Security Policy directive '" + v.DirectiveText +
		"'. Either the 'unsafe-inline' keyword, a hash ('" + hash + "'), or a nonce ('nonce-...') is required to enable inline execution."
	if v.Kind == KindHandler || v.Kind == KindJavaScriptURL || v.EffectiveDirective == StyleSrcAttr {
		msg += msgHashesNote
	}
	if v.Directive == DefaultSrc {
		// Chromium names the -src directive, not its -elem/-attr form
		base := ScriptSrc
		if v.Kind == KindStyle {
			base = StyleSrc
		}
		msg += " Note also that '" + base + "' was not explicitly set, so 'default-src' is used as a fallback."
	}
	return msg + final
}
