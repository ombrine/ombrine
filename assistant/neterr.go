package assistant

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"strings"
)

// Network failures: a request that never reached the provider, or a
// connection that broke before the answer started, is retried a few
// times (maxNetRetries) and then reported as a NetworkError, which the
// panel words as "can't reach the provider" with a Retry button.

// maxNetRetries bounds the retries of network failures per request.
const maxNetRetries = 2

// NetworkError wraps a failure to talk to the endpoint at all.
type NetworkError struct {
	Err error
	// NotFound: the host name does not resolve (a typo in the address);
	// not retried.
	NotFound bool
	// retried: the request was already retried (Endpoint.do); the loop
	// does not retry it again.
	retried bool
}

func (e *NetworkError) Error() string { return "network error: " + e.Err.Error() }
func (e *NetworkError) Unwrap() error { return e.Err }

// IsNetworkError reports whether err is a failure to reach the endpoint
// (as opposed to an answer from it).
func IsNetworkError(err error) bool {
	var ne *NetworkError
	return errors.As(err, &ne)
}

// classifyNetErr wraps transport errors as NetworkError; others are
// returned unchanged. TLS and certificate failures are not network
// errors: retrying does not fix them and they must stay visible.
func classifyNetErr(err error) error {
	if err == nil || errors.Is(err, context.Canceled) {
		return err
	}
	var ne *NetworkError
	if errors.As(err, &ne) {
		return err
	}
	var certErr *tls.CertificateVerificationError
	var unk x509.UnknownAuthorityError
	var host x509.HostnameError
	var inv x509.CertificateInvalidError
	if errors.As(err, &certErr) || errors.As(err, &unk) || errors.As(err, &host) || errors.As(err, &inv) {
		return err
	}
	if strings.Contains(err.Error(), "tls:") || strings.Contains(err.Error(), "x509:") {
		return err
	}
	var dns *net.DNSError
	if errors.As(err, &dns) {
		return &NetworkError{Err: err, NotFound: dns.IsNotFound && !dns.IsTemporary}
	}
	var op *net.OpError
	if errors.As(err, &op) || isTimeout(err) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) {
		return &NetworkError{Err: err}
	}
	if s := err.Error(); strings.Contains(s, "connection reset") || strings.Contains(s, "connection refused") || strings.Contains(s, "broken pipe") {
		return &NetworkError{Err: err}
	}
	return err
}

func isTimeout(err error) bool {
	var t interface{ Timeout() bool }
	return errors.As(err, &t) && t.Timeout()
}

// retryableNet reports whether a classified error should be retried.
func retryableNet(err error) bool {
	var ne *NetworkError
	return errors.As(err, &ne) && !ne.NotFound && !ne.retried
}
