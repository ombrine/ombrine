package ipp

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Device is an IPP printer addressed by its own URI, such as a
// driverless (IPP Everywhere, AirPrint, Mopria) network printer found by
// DNS-SD: ipp://192.168.1.20:631/ipp/print. Unlike the CUPS queues of
// Client it is reached directly, only at private, link-local or loopback
// addresses (the print dialog must not become a way to post documents to
// the internet), without TLS (ipps is not supported yet).
type Device struct {
	URI      string
	c        *Client
	resource string
}

// ErrNotLocal is returned for device URIs whose host is not a private,
// link-local or loopback IP address.
var ErrNotLocal = errors.New("ipp: printer address is not on the local network")

var cloudMetadataAddr = netip.MustParseAddr("169.254.169.254")

// LocalAddr reports whether a is an address a Device may connect to.
func LocalAddr(a netip.Addr) bool {
	a = a.Unmap()
	if !a.IsValid() || a.IsUnspecified() || a.IsMulticast() || a == cloudMetadataAddr {
		return false
	}
	return a.IsPrivate() || a.IsLoopback() || a.IsLinkLocalUnicast()
}

// DeviceURI builds the ipp:// URI of a printer at addr:port with the
// DNS-SD "rp" resource path ("ipp/print").
func DeviceURI(addr netip.Addr, port uint16, rp string) string {
	rp = strings.TrimLeft(rp, "/")
	if port == 0 {
		port = 631
	}
	u := url.URL{Scheme: "ipp", Host: net.JoinHostPort(addr.String(), strconv.Itoa(int(port))), Path: "/" + rp}
	return u.String()
}

// NewDevice returns a device for uri (ipp://IP[:port]/path). cfg.Server
// is ignored; cfg.HTTPClient replaces the transport (tests).
func NewDevice(uri string, cfg Config) (*Device, error) {
	if len(uri) > 1024 {
		return nil, errors.New("ipp: printer URI too long")
	}
	u, err := url.Parse(uri)
	if err != nil || u.Scheme != "ipp" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return nil, errors.New("ipp: bad printer URI")
	}
	host, port := u.Hostname(), u.Port()
	if port == "" {
		port = cupsPort
	}
	if pn, err := strconv.Atoi(port); err != nil || pn < 1 || pn > 65535 {
		return nil, errors.New("ipp: bad printer URI port")
	}
	addr, err := netip.ParseAddr(host)
	if err != nil || !LocalAddr(addr) {
		return nil, ErrNotLocal
	}
	hp := net.JoinHostPort(host, port)
	if z := addr.Zone(); z != "" {
		hp = net.JoinHostPort(addr.WithZone("").String()+"%"+z, port)
	}
	res := u.EscapedPath()
	if res == "" {
		res = "/"
	}
	c := &Client{user: cfg.User, base: "http://" + strings.ReplaceAll(hp, "%", "%25"), host: hp}
	if c.user == "" {
		c.user = currentUser()
	}
	if cfg.HTTPClient != nil {
		c.hc = cfg.HTTPClient
	} else {
		dialer := &net.Dialer{Timeout: 5 * time.Second, Control: localOnlyControl}
		tr := &http.Transport{
			Proxy:                 nil,
			DialContext:           dialer.DialContext,
			MaxIdleConns:          2,
			IdleConnTimeout:       30 * time.Second,
			ResponseHeaderTimeout: 2 * time.Minute,
			DisableCompression:    true,
		}
		c.hc = &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}}
	}
	// the URI as sent in printer-uri: the canonical form
	canon := url.URL{Scheme: "ipp", Host: u.Host, Path: u.Path, RawPath: u.RawPath}
	return &Device{URI: canon.String(), c: c, resource: res}, nil
}

// localOnlyControl refuses connections to non-local addresses (defense
// in depth: NewDevice already checked the literal).
func localOnlyControl(_, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil || !LocalAddr(ap.Addr()) {
		return ErrNotLocal
	}
	return nil
}

// Attributes queries the printer (Get-Printer-Attributes).
func (d *Device) Attributes(ctx context.Context) (Printer, error) {
	p, err := d.c.printerAttributes(ctx, d.URI, d.resource)
	if err != nil {
		return p, err
	}
	if p.URI == "" {
		p.URI = d.URI
	}
	return p, nil
}

// Print submits a document of the given MIME type (application/pdf or
// FormatPWGRaster) read from doc, which may be a stream (it is sent with
// chunked encoding), and returns the job id. The job is canceled with
// ctx; timeout bounds the whole submission when ctx has no deadline.
func (d *Device) Print(ctx context.Context, format string, doc io.Reader, o JobOptions, timeout time.Duration) (int, error) {
	if format != "application/pdf" && format != FormatPWGRaster {
		return 0, errors.New("ipp: unsupported document format")
	}
	if timeout <= 0 {
		timeout = minJobTimeout
	}
	ctx, cancel := withTimeout(ctx, min(timeout, maxJobTimeout))
	defer cancel()
	return d.c.printJob(ctx, d.URI, d.resource, doc, o, format)
}
