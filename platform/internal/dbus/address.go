package dbus

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// SessionBusAddress returns the session bus address: $DBUS_SESSION_BUS_ADDRESS,
// else $XDG_RUNTIME_DIR/bus when that socket exists.
func SessionBusAddress() (string, error) {
	if a := os.Getenv("DBUS_SESSION_BUS_ADDRESS"); a != "" {
		return a, nil
	}
	if d := os.Getenv("XDG_RUNTIME_DIR"); d != "" {
		p := filepath.Join(d, "bus")
		if fi, err := os.Stat(p); err == nil && fi.Mode()&os.ModeSocket != 0 {
			return "unix:path=" + escapeAddr(p), nil
		}
	}
	return "", errors.New("dbus: no session bus address")
}

func escapeAddr(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("-_/.\\*", c) >= 0 {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02x", c)
		}
	}
	return b.String()
}

// addrEntry is one transport of a D-Bus address list.
type addrEntry struct {
	transport string
	params    map[string]string
}

// parseAddress parses "transport:k=v,k=v;transport:…" (values
// percent-unescaped). Bounded: at most 16 entries of 4 KiB.
func parseAddress(s string) ([]addrEntry, error) {
	if len(s) > 4096 {
		return nil, errors.New("dbus: address too long")
	}
	var out []addrEntry
	for _, part := range strings.Split(s, ";") {
		if part == "" {
			continue
		}
		if len(out) >= 16 {
			break
		}
		tr, rest, ok := strings.Cut(part, ":")
		if !ok || tr == "" {
			return nil, fmt.Errorf("dbus: bad address %q", part)
		}
		e := addrEntry{transport: tr, params: map[string]string{}}
		if rest != "" {
			for _, kv := range strings.Split(rest, ",") {
				k, v, ok := strings.Cut(kv, "=")
				if !ok || k == "" {
					return nil, fmt.Errorf("dbus: bad address %q", part)
				}
				uv, err := unescapeAddr(v)
				if err != nil {
					return nil, err
				}
				e.params[k] = uv
			}
		}
		out = append(out, e)
	}
	if len(out) == 0 {
		return nil, errors.New("dbus: empty address")
	}
	return out, nil
}

func unescapeAddr(s string) (string, error) {
	if strings.IndexByte(s, '%') < 0 {
		return s, nil
	}
	var b []byte
	for i := 0; i < len(s); i++ {
		if s[i] != '%' {
			b = append(b, s[i])
			continue
		}
		if i+2 >= len(s) {
			return "", errors.New("dbus: bad escape in address")
		}
		h, l := unhex(s[i+1]), unhex(s[i+2])
		if h < 0 || l < 0 {
			return "", errors.New("dbus: bad escape in address")
		}
		b = append(b, byte(h<<4|l))
		i += 2
	}
	return string(b), nil
}

func unhex(c byte) int {
	switch {
	case c >= '0' && c <= '9':
		return int(c - '0')
	case c >= 'a' && c <= 'f':
		return int(c-'a') + 10
	case c >= 'A' && c <= 'F':
		return int(c-'A') + 10
	}
	return -1
}

// dialAddress connects to the first reachable transport of addr. Only
// unix:path= and unix:abstract= (Linux) are supported.
func dialAddress(ctx context.Context, addr string) (net.Conn, error) {
	entries, err := parseAddress(addr)
	if err != nil {
		return nil, err
	}
	var lastErr error = errors.New("dbus: no supported transport in address")
	for _, e := range entries {
		if e.transport != "unix" {
			continue
		}
		var target string
		switch {
		case e.params["path"] != "":
			target = e.params["path"]
		case e.params["abstract"] != "":
			if runtime.GOOS != "linux" {
				continue
			}
			target = "@" + e.params["abstract"]
		default:
			continue
		}
		var d net.Dialer
		c, err := d.DialContext(ctx, "unix", target)
		if err != nil {
			lastErr = err
			continue
		}
		return c, nil
	}
	return nil, lastErr
}
