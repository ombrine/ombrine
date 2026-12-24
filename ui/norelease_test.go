package ui

import (
	"context"
	"errors"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/netload"
	"browser/profile"
)

// hostLog records every host name the process dials or resolves.
type hostLog struct {
	mu    sync.Mutex
	hosts []string
}

func (l *hostLog) add(h string) {
	l.mu.Lock()
	l.hosts = append(l.hosts, strings.ToLower(strings.TrimSuffix(h, ".")))
	l.mu.Unlock()
}

func (l *hostLog) list() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.hosts...)
}

func (l *hostLog) Resolve(ctx context.Context, host string) (netload.Resolution, error) {
	l.add(host)
	return netload.Resolution{}, errors.New("test: no network")
}

// releaseHost reports whether h is a host releases could come from: the
// project's domain, GitHub and its download hosts.
func releaseHost(h string) bool {
	for _, d := range []string{"ombrine.org", "github.com", "githubusercontent.com", "github.io"} {
		if h == d || strings.HasSuffix(h, "."+d) {
			return true
		}
	}
	return false
}

// Ombrine has no updater: neither starting a window, nor sitting idle,
// nor showing about:version (which links to the releases page) sends a
// request to a release host. Every connection the loaders dial and every
// name the browser's own clients resolve is recorded and refused.
func TestNoReleaseServerContact(t *testing.T) {
	log := &hostLog{}
	netload.SetDialOverride(func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, _, err := net.SplitHostPort(addr)
		if err != nil {
			host = addr
		}
		log.add(host)
		return nil, errors.New("test: no network")
	})
	defer netload.SetDialOverride(nil)
	st := netload.NewNetworkState(false)
	st.SetResolver(log)
	old := netload.DefaultNetworkState()
	netload.SetDefaultNetworkState(st)
	defer netload.SetDefaultNetworkState(old)

	h := startBrowse(t, Config{Home: "about:version", Profile: profile.OpenInMemory()})
	time.Sleep(1500 * time.Millisecond) // start-up and idle
	h.call(func() { h.b.navigateInput(h.b.cur(), "about:version") })
	time.Sleep(500 * time.Millisecond)

	hosts := log.list()
	for _, host := range hosts {
		if releaseHost(host) {
			t.Errorf("contacted release host %q", host)
		}
	}
	if !releaseHost("x.ombrine.org") || releaseHost("example.org") {
		t.Fatal("releaseHost is broken")
	}
	t.Logf("hosts dialed or resolved during start-up and idle: %v", hosts)
}
