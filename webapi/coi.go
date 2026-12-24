package webapi

// Cross-origin isolation in windows and workers (internal/coi; the engine
// computes a document's state, engine/coi.go).
//
//   - Options.CrossOriginIsolated is a window's "cross-origin isolated
//     capability": the crossOriginIsolated getter, the timer resolution
//     (5 µs isolated, 100 µs otherwise, as Chromium; timeclamp.go) and,
//     through (*Window).CrossOriginIsolated, the integration gates
//     (SharedArrayBuffer, isolation.go). It is fixed for the window's
//     lifetime: a document's isolation never changes.
//   - Dedicated workers inherit their owner's capability (HTML "worker
//     global scope's cross-origin isolated capability"); a data: URL
//     worker never has it. A worker's embedder policy is its script
//     response's COEP (blob: and data: workers inherit the owner's); when
//     the owner's COEP is compatible with isolation and the worker's is
//     not, the worker fails to load (HTML "check a global object's
//     embedder policy"), an error event at the Worker object.
//   - There are no SharedWorker or service workers in this browser. For
//     them the spec does not inherit: a shared or service worker's agent
//     cluster is isolated when its own script response's COEP is
//     compatible with isolation (and the browser allows it), and its
//     subresources are checked against that COEP.
//   - Options.EmbedderPolicy is the window's COEP (a worker's: its own,
//     see above) for webapi's own no-cors fetches: fetch() with mode
//     no-cors, importScripts, the classic scripts webapi fetches itself
//     (security.go) and media elements. Each
//     opaque response is CORP-checked (always, also without COEP, as
//     Chromium), and under credentialless a cross-origin no-cors request
//     goes without credentials. CORS-mode fetches (fetch() cors, XHR,
//     module graphs, worklets, fonts) are not CORP-checked (Fetch: the
//     response tainting is "cors").

import (
	"browser/internal/coi"
	"browser/internal/origin"
	"browser/internal/secfetch"
)

// CrossOriginIsolated reports the global's cross-origin isolated
// capability (window or worker; goroutine-safe: fixed at creation).
func (w *Window) CrossOriginIsolated() bool { return w.opts.CrossOriginIsolated }

// EmbedderPolicy returns the global's embedder policy (a worker's is
// known once its script is fetched; the owner's before). Owning
// goroutine.
func (w *Window) EmbedderPolicy() coi.EmbedderPolicy { return w.opts.EmbedderPolicy }

// errCOEPBlocked is the error of a response refused by
// Cross-Origin-Resource-Policy or by the embedder policy.
type errCOEPBlocked struct{ msg string }

func (e *errCOEPBlocked) Error() string { return e.msg }

// coiNoCORSRequest applies COEP credentialless to a no-cors request made
// by a global with embedder policy coep: credentials only on same-origin
// hops (secfetch decides per hop, and a request redirected across
// origins is not credentialed again).
func coiNoCORSRequest(coep coi.EmbedderPolicy, sr *secfetch.Request) {
	if sr.Mode != secfetch.NoCORS || coep.Value != coi.EmbedderCredentialless {
		return
	}
	if sr.Credentials == secfetch.CredInclude {
		sr.Credentials = secfetch.CredSameOrigin
	}
}

// coiCheckResponse is the cross-origin resource policy check of a no-cors
// response (nil: allowed). report, if set, receives the console messages
// (any goroutine).
func coiCheckResponse(coep coi.EmbedderPolicy, org origin.Origin, sr secfetch.Request, resp *secfetch.Response, report func(level, msg string)) error {
	if resp == nil || resp.Response == nil || resp.URL == nil || sr.Mode != secfetch.NoCORS || resp.Tainting != secfetch.Opaque {
		return nil
	}
	creds := sr.Credentials == secfetch.CredInclude
	v := coi.CheckCORP(coi.CORPCheck{Origin: org, Embedder: coep, URL: resp.URL, Header: resp.Header, CredentialsIncluded: creds})
	if v.ReportOnly && report != nil {
		report("warn", "[Report Only] "+coi.CORPBlockMessage(v, resp.URL))
	}
	if v.Allowed {
		return nil
	}
	if report != nil {
		report("error", coi.CORPBlockMessage(v, resp.URL))
	}
	return &errCOEPBlocked{msg: "net::ERR_BLOCKED_BY_RESPONSE"}
}

// coiReporter returns a goroutine-safe console reporter for w.
func (w *Window) coiReporter() func(level, msg string) {
	return func(level, msg string) {
		w.Post("networking", func() {
			if !w.closed {
				w.consoleOut(level, msg)
			}
		})
	}
}

// coiFetch is what a fetch running off the global's goroutine needs of
// its embedder policy (netRequest.coi; nil: the default policy, no
// console reporting).
type coiFetch struct {
	coep   coi.EmbedderPolicy
	report func(level, msg string)
}

// coiFetch returns the global's coiFetch (owning goroutine).
func (w *Window) coiFetch() *coiFetch {
	return &coiFetch{coep: w.opts.EmbedderPolicy, report: w.coiReporter()}
}

// adjust is coiNoCORSRequest with c's policy.
func (c *coiFetch) adjust(sr *secfetch.Request) {
	if c != nil {
		coiNoCORSRequest(c.coep, sr)
	}
}

// check is coiCheckResponse with c's policy (CORP alone when c is nil).
func (c *coiFetch) check(org origin.Origin, sr secfetch.Request, resp *secfetch.Response) error {
	if c == nil {
		return coiCheckResponse(coi.EmbedderPolicy{}, org, sr, resp, nil)
	}
	return coiCheckResponse(c.coep, org, sr, resp, c.report)
}

// coiWorkerCheck is HTML "check a global object's embedder policy" for a
// dedicated worker: false when the owner's COEP is compatible with
// isolation and the worker's is not (the worker must not run). Report-only
// mismatches go to report.
func coiWorkerCheck(owner, worker coi.EmbedderPolicy, report func(level, msg string)) bool {
	if owner.ReportOnlyValue.CompatibleWithIsolation() && !worker.Value.CompatibleWithIsolation() && report != nil {
		report("warn", "[Report Only] A worker without a compatible Cross-Origin-Embedder-Policy would be blocked by its owner's report-only policy ("+owner.ReportOnlyValue.String()+").")
	}
	return !owner.Value.CompatibleWithIsolation() || worker.Value.CompatibleWithIsolation()
}

// Timer resolution (timeclamp.go): Chromium coarsens high-resolution time
// to 5 µs in cross-origin isolated contexts and to 100 µs otherwise.
const (
	timeResolutionIsolatedUS = 5
)

// timeResolution returns the global's clamping resolution in
// microseconds.
func (w *Window) timeResolution() int64 {
	if w.opts.CrossOriginIsolated {
		return timeResolutionIsolatedUS
	}
	return timeResolutionUS
}
