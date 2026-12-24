//go:build !js

package main

import (
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestParseHandoff(t *testing.T) {
	for _, c := range []struct {
		in   string
		ok   bool
		urls int
	}{
		{`{"v":1,"urls":["https://a.example/"]}`, true, 1},
		{`{"v":1,"urls":[]}`, true, 0},
		{`{"v":2,"urls":[]}`, false, 0},
		{`{"v":1,"urls":[],"cmd":"rm"}`, false, 0},
		{`{"v":1,"urls":[""]}`, false, 0},
		{`{"v":1,"urls":["a\u0007b"]}`, false, 0},
		{`{"v":1,"urls":["https://a/"]} {}`, false, 0},
		{`{"v":1,"urls":` + strings.Repeat(`"x",`, maxHandoffURLs) + `"x"]}`, false, 0},
		{`{"v":1,"urls":["` + strings.Repeat("x", maxHandoffURL+1) + `"]}`, false, 0},
		{`[1,2]`, false, 0},
		{``, false, 0},
	} {
		urls, err := parseHandoff([]byte(c.in))
		if (err == nil) != c.ok || len(urls) != c.urls {
			t.Errorf("%.60q: %v %v", c.in, urls, err)
		}
	}
	if _, err := parseHandoff(make([]byte, maxHandoffBytes+1)); err == nil {
		t.Error("oversized message accepted")
	}
}

func shortTempDir(t *testing.T) string {
	d := t.TempDir()
	if instanceSocketPath(d) == "" {
		t.Skip("temporary directory path too long for a socket")
	}
	return d
}

// TestHandoff: a second launch hands its URLs to the instance holding
// the profile; no instance, a refusing one or a stale socket left by a
// crash make handOff report false (the caller then waits for the lock).
func TestHandoff(t *testing.T) {
	if !handoffSupported() {
		t.Skip("no hand-off on this platform")
	}
	dir := shortTempDir(t)
	if handOff(dir, nil) {
		t.Fatal("hand-off without a running instance")
	}
	var mu sync.Mutex
	var got [][]string
	accept := true
	srv := listenInstance(dir, func(urls []string) bool {
		mu.Lock()
		defer mu.Unlock()
		got = append(got, urls)
		return accept
	})
	if srv == nil {
		t.Fatal("listenInstance failed")
	}
	if runtime.GOOS != "windows" {
		if fi, err := os.Stat(filepath.Join(dir, instanceSocket)); err != nil || fi.Mode().Perm() != 0o600 {
			t.Errorf("socket mode: %v %v", fi.Mode(), err)
		}
	}
	if !handOff(dir, []string{"https://a.example/", "/tmp/x.html"}) || !handOff(dir, nil) {
		t.Fatal("hand-off refused")
	}
	mu.Lock()
	if len(got) != 2 || len(got[0]) != 2 || got[0][0] != "https://a.example/" || len(got[1]) != 0 {
		t.Errorf("received %q", got)
	}
	accept = false
	mu.Unlock()
	if handOff(dir, []string{"https://b.example/"}) {
		t.Error("a refused hand-off reported as taken")
	}
	// garbage and a silent client get no "ok" and do not stop the server
	if c, err := net.Dial("unix", filepath.Join(dir, instanceSocket)); err == nil {
		c.Write([]byte("{\"v\":1,\"urls\":[],\"x\":1}\n"))
		buf := make([]byte, 16)
		c.SetReadDeadline(time.Now().Add(3 * time.Second))
		n, _ := c.Read(buf)
		if string(buf[:n]) == "ok\n" {
			t.Error("bad message accepted")
		}
		c.Close()
	}
	mu.Lock()
	accept = true
	mu.Unlock()
	if !handOff(dir, nil) {
		t.Error("server stopped after a bad message")
	}
	srv.close()
	if handOff(dir, nil) {
		t.Error("hand-off after the instance closed")
	}

	// a crashed instance leaves its socket behind: refused, then replaced
	if runtime.GOOS != "windows" {
		ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: filepath.Join(dir, instanceSocket), Net: "unix"})
		if err != nil {
			t.Fatal(err)
		}
		ln.SetUnlinkOnClose(false)
		ln.Close()
		if handOff(dir, nil) {
			t.Error("hand-off to a dead instance")
		}
		srv = listenInstance(dir, func([]string) bool { return true })
		if srv == nil || !handOff(dir, nil) {
			t.Error("stale socket not replaced")
		}
		srv.close()
	}
}

func TestInstanceSocketPathTooLong(t *testing.T) {
	if p := instanceSocketPath("/" + strings.Repeat("d", 200)); p != "" {
		t.Errorf("long path accepted: %q", p)
	}
}
