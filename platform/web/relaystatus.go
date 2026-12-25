package web

// The relay's status protocol (cmd/wsproxy), plain Go so that it is
// tested on every platform: after the WebSocket upgrade the relay's
// first message is a text frame, "ok" once its TCP connection is up, or
// "err <code> <reason>" when it could not make it, followed by a close
// frame with the same code and reason.

import (
	"errors"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Close codes of a connection the relay could not make.
const (
	CodeDNS       = 4001 // the DNS lookup failed
	CodeNoHost    = 4002 // the name does not exist
	CodeForbidden = 4003 // target host, port or address not allowed
	CodeRefused   = 4004 // the TCP connection failed
	CodeTimeout   = 4005 // the TCP connection timed out
	CodeBusy      = 4006 // too many connections
)

// maxReasonLen bounds the relay's reason kept for error messages.
const maxReasonLen = 300

// RelayError is a connection the relay could not make, with its reason.
// It unwraps to a *net.DNSError for DNS failures and to
// os.ErrDeadlineExceeded for timeouts.
type RelayError struct {
	Code   int
	Reason string
	Host   string
}

func (e *RelayError) Error() string { return e.Reason }

// Timeout reports a connection timeout (net.Error).
func (e *RelayError) Timeout() bool { return e.Code == CodeTimeout }

// Temporary is false (net.Error).
func (e *RelayError) Temporary() bool { return false }

func (e *RelayError) Unwrap() error {
	switch e.Code {
	case CodeDNS, CodeNoHost:
		return &net.DNSError{Err: e.Reason, Name: e.Host, IsNotFound: e.Code == CodeNoHost}
	case CodeTimeout:
		return os.ErrDeadlineExceeded
	}
	return nil
}

// parseStatus reads the relay's first text message: ok, or the failure
// it reports (err non-nil). A message that is neither is a protocol
// error.
func parseStatus(msg, host string) (ok bool, err error) {
	if msg == "ok" {
		return true, nil
	}
	rest, found := strings.CutPrefix(msg, "err ")
	if !found {
		return false, &RelayError{Code: 0, Reason: "relay: unexpected status message", Host: host}
	}
	codeStr, reason, _ := strings.Cut(rest, " ")
	code, cerr := strconv.Atoi(codeStr)
	if cerr != nil || code < 4000 || code > 4999 {
		code = 0
	}
	return false, closeError(code, reason, host)
}

// closeError is the error for a relay WebSocket that closed (code,
// reason from the close event) before reporting a status.
func closeError(code int, reason, host string) error {
	reason = cleanReason(reason)
	if reason == "" {
		if code == 1006 || code == 0 {
			reason = "relay: unreachable, or it refused the WebSocket (check the relay URL, token and -origin)"
		} else {
			reason = "relay: connection closed (code " + strconv.Itoa(code) + ")"
		}
	} else if !strings.HasPrefix(reason, "relay:") {
		reason = "relay: " + reason
	}
	return &RelayError{Code: code, Reason: reason, Host: host}
}

// validateRelayURL parses rawURL and checks that it uses ws:// or wss://.
// When the hosting page is https:, a ws:// relay is mixed content (Chromium
// throws SecurityError and Safari hangs until timeout), so it is rejected
// immediately with a RelayError naming the problem.
func validateRelayURL(rawURL, pageProtocol, host string) (*url.URL, error) {
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "ws" && u.Scheme != "wss") {
		return nil, errors.New("web: relay URL must be ws:// or wss://")
	}
	if strings.EqualFold(pageProtocol, "https:") && u.Scheme == "ws" {
		return nil, &RelayError{
			Code:   0,
			Reason: "relay: mixed content: cannot use a ws:// relay on an https:// page (use wss://)",
			Host:   host,
		}
	}
	return u, nil
}

// cleanReason bounds the relay's text and drops control characters.
func cleanReason(s string) string {
	if len(s) > maxReasonLen {
		s = s[:maxReasonLen]
	}
	s = strings.ToValidUTF8(s, "")
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r == utf8.RuneError {
			return -1
		}
		return r
	}, s)
}
