package engine

import (
	"context"
	"errors"
	"html"
	"io"
	"net"
	"syscall"

	"browser/internal/i18n"
	"browser/netload"
)

// Network error pages and the security state the address bar shows for
// them. A failure is classified from its type (errors.Is/As through the
// wrapping), never from its text: the text carries the URL and server
// messages, so "http://host/tls:" must not read as a TLS failure.

// PageSecurity is the security state of the top-level document whose URL
// Config.OnURL reports (Config.OnSecurity). The zero value is a document
// the site delivered: the UI derives the icon from the URL's scheme.
type PageSecurity struct {
	// ErrorPage: the browser's error page stands in for a document that
	// failed to load; the site sent nothing, so there is no padlock.
	ErrorPage bool
	// CertError: the load failed on TLS or certificate verification. The
	// address bar shows "Not secure", as Chromium does on certificate
	// error pages.
	CertError bool
	// Pending: the URL is that of a navigation that has not committed
	// (one the user started, or the first navigation of a tab opened by
	// a page: navui.go shownWhilePending). Nothing was delivered from it
	// yet and the previous document is still shown and running, so the
	// UI shows no padlock and no indicator of the page (reader view,
	// translation) for it: the security indicator, the site information
	// and the permissions belong to Committed, the document on screen
	// (Chromium: a pending entry has no SSL status). ErrorPage and
	// CertError are then false.
	Pending bool
	// Committed is the document on screen while Pending (zero value: no
	// document yet, a new tab).
	Committed CommittedDoc
}

// CommittedDoc is the committed top-level document of a page with a
// pending navigation (PageSecurity.Committed).
type CommittedDoc struct {
	URL       string // as the address bar shows it (view-source: included)
	ErrorPage bool   // as PageSecurity.ErrorPage
	CertError bool   // as PageSecurity.CertError
}

// pageSecurityFor is the state of a document committed for a navigation
// that ended with err (nil: a delivered document).
func pageSecurityFor(err error) PageSecurity {
	if err == nil {
		return PageSecurity{}
	}
	return PageSecurity{ErrorPage: true, CertError: netload.IsTLSError(err)}
}

// historyTitled reports whether ds's title may become the title of its
// URL in the profile history (render.go) and its icon the favicon of its
// site (favicon.go): only a document the site delivered. The browser's
// error and interstitial pages (network errors, certificate errors,
// HTTPS-Only, secure DNS, blocked and dangerous sites, form
// resubmission, "This page used too much memory": all committed with an
// error, docBF.errorPage), its pages about a response it cannot display
// (browserPage) and the source view keep the URL's real title: a tab the
// memory governor stopped must not rename the site in history and on the
// new tab page.
func (ds *docState) historyTitled() bool {
	return ds != nil && !ds.bf.errorPage && !ds.browserPage && !ds.viewSource && ds.parent == nil
}

// netErrorKind classifies err for the error page.
type netErrorKind int

const (
	netErrOther netErrorKind = iota
	netErrMemory
	netErrTLS
	netErrDNS
	netErrRefused
	netErrTimeout
	netErrReset
	netErrRedirects
)

func classifyNetError(err error) netErrorKind {
	var dns *net.DNSError
	var ne net.Error
	switch {
	case errors.Is(err, ErrOutOfMemory): // membudget.go
		return netErrMemory
	case netload.IsTLSError(err):
		return netErrTLS
	case errors.As(err, &dns) && dns.IsNotFound:
		return netErrDNS
	case errors.Is(err, syscall.ECONNREFUSED):
		return netErrRefused
	case errors.Is(err, netload.ErrTimeout) || errors.Is(err, context.DeadlineExceeded) ||
		errors.As(err, &ne) && ne.Timeout():
		return netErrTimeout
	case errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.ECONNABORTED) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF):
		return netErrReset
	case errors.Is(err, netload.ErrTooManyRedirects):
		return netErrRedirects
	}
	return netErrOther
}

// netErrorTitle is the heading of the error page for err.
func netErrorTitle(err error) string {
	switch classifyNetError(err) {
	case netErrMemory:
		return i18n.T("neterror.memory_title", "This page used too much memory")
	case netErrTLS:
		return i18n.T("neterror.tls_title", "Secure connection failed")
	case netErrDNS:
		return i18n.T("neterror.dns_title", "Server not found")
	case netErrRefused:
		return i18n.T("neterror.refused_title", "Unable to connect")
	case netErrTimeout:
		return i18n.T("neterror.timeout_title", "The connection timed out")
	case netErrReset:
		return i18n.T("neterror.reset_title", "The connection was reset")
	case netErrRedirects:
		return i18n.T("neterror.redirects_title", "The page isn't redirecting properly")
	}
	return i18n.T("neterror.other_title", "Unable to load page")
}

// netErrorHint is the error page's advice for err ("" if none).
func netErrorHint(err error) string {
	switch classifyNetError(err) {
	case netErrTLS:
		return i18n.T("neterror.tls_hint", "The page can't be shown because the authenticity of the data received could not be verified. Contact the website owners to tell them about this problem.")
	case netErrDNS:
		return i18n.T("neterror.dns_hint", "Check the address for typing errors, and check your network connection.")
	case netErrRefused:
		return i18n.T("neterror.refused_hint", "The site could be temporarily unavailable or too busy. Try again in a few moments.")
	case netErrTimeout:
		return i18n.T("neterror.timeout_hint", "The server is taking too long to respond. Check your network connection, then try again.")
	case netErrReset:
		return i18n.T("neterror.reset_hint", "The network link was interrupted while the page was loading. Try again.")
	case netErrRedirects:
		return i18n.T("neterror.redirects_hint", "The site is redirecting the request in a way that will never complete. Clearing the site's cookies may help.")
	}
	return ""
}

// netErrorPageHTML is the error page of a load of u that failed with err
// (errorPageHTML in nav.go; secure DNS failures have their own page).
func netErrorPageHTML(u string, err error) string {
	title := netErrorTitle(err) // by error type, never by message text
	msg := err.Error()
	var rle *netload.RevocationListError
	if errors.Is(err, ErrOutOfMemory) {
		msg = i18n.T("neterror.memory_text", "The browser stopped this page because it used too much memory, to keep your other tabs working. Reload to try again.")
	} else if errors.As(err, &rle) {
		msg = i18n.T("neterror.cert_revoked", "The site's certificate (or its issuer) has been revoked")
	}
	hint := ""
	if h := netErrorHint(err); h != "" {
		hint = `<p>` + html.EscapeString(h) + `</p>`
	}
	return `<!DOCTYPE html><html lang="` + i18n.Current().Tag() + `"><head><title>` + html.EscapeString(title) + `</title><style>
body{font-family:sans-serif;background:#f5f5f7;color:#222;margin:0}
.box{max-width:640px;margin:12vh auto;padding:32px;background:#fff;border-radius:8px;box-shadow:0 1px 4px rgba(0,0,0,.15);overflow-wrap:break-word}
h1{font-size:22px;margin:0 0 12px} p{line-height:1.5} code{word-break:break-all;color:#555}
` + internalDarkCSS + `</style></head><body><div class="box"><h1>` + html.EscapeString(title) + `</h1><p><code>` + html.EscapeString(u) +
		`</code></p>` + hint + `<p>` + html.EscapeString(msg) + `</p></div></body></html>`
}
