//go:build !js

package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// Single instance (as Chromium): the GUI that holds a profile listens
// on a Unix socket in the profile directory (instance.sock: 0600, in the
// 0700 profile directory; Go's AF_UNIX also works on Windows 10 and
// later, where the directory's user-only ACL protects it). A second
// launch on the same profile hands its URLs over and exits; the running
// browser opens them in new tabs, or a new window when there are none
// (ui.OpenExternal). Only a holder that does not answer (exiting, hung or
// killed: no socket, connection refused, no reply) gets the lock wait
// and then the private fallback (main.go openProfileDir).
//
// Protocol: the client writes one line, a JSON object
// {"v":1,"urls":[...]} (at most maxHandoffBytes, maxHandoffURLs entries
// of at most maxHandoffURL bytes, valid UTF-8 without control
// characters, no other fields) ended by a newline; the server answers
// "ok\n" or "error\n". Everything has a deadline.

const (
	instanceSocket   = "instance.sock"
	maxHandoffBytes  = 64 << 10
	maxHandoffURLs   = 32
	maxHandoffURL    = 8 << 10
	handoffDeadline  = 3 * time.Second
	maxSocketPathLen = 100 // under sun_path (104 on macOS, 108 on Linux)
	maxHandoffConns  = 8   // bound concurrent hand-off goroutines
)

type handoffMsg struct {
	V    int      `json:"v"`
	URLs []string `json:"urls"`
}

// instanceSocketPath is the socket of the instance holding dir ("": no
// hand-off for this profile, the path would not fit a socket address).
func instanceSocketPath(dir string) string {
	if dir == "" {
		return ""
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return ""
	}
	p := filepath.Join(abs, instanceSocket)
	if len(p) > maxSocketPathLen {
		return ""
	}
	return p
}

// handoffSupported: the platforms where a second launch hands over
// (Android's shell owns its single process; no sockets in a web page).
func handoffSupported() bool {
	return runtime.GOOS != "android" && runtime.GOOS != "ios" && runtime.GOOS != "js"
}

// parseHandoff decodes a hand-off message strictly.
func parseHandoff(b []byte) ([]string, error) {
	if len(b) > maxHandoffBytes {
		return nil, errors.New("hand-off: message too large")
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var m handoffMsg
	if err := dec.Decode(&m); err != nil {
		return nil, errors.New("hand-off: malformed message")
	}
	if dec.More() {
		return nil, errors.New("hand-off: trailing data")
	}
	if m.V != 1 {
		return nil, errors.New("hand-off: unknown version")
	}
	if len(m.URLs) > maxHandoffURLs {
		return nil, errors.New("hand-off: too many URLs")
	}
	for _, u := range m.URLs {
		if u == "" || len(u) > maxHandoffURL || !utf8.ValidString(u) || strings.ContainsFunc(u, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
			return nil, errors.New("hand-off: bad URL")
		}
	}
	return m.URLs, nil
}

// instanceServer is the listening side (the GUI holding the profile).
type instanceServer struct {
	ln   net.Listener
	path string
	wg   sync.WaitGroup
}

// listenInstance starts accepting hand-offs for the profile in dir; open
// receives the URLs of each valid one and reports whether a window took
// them. The caller holds the profile lock, so a socket file left by a
// crashed instance is stale and replaced. nil: not available (the
// browser works the same, a second launch then waits and falls back).
func listenInstance(dir string, open func([]string) bool) *instanceServer {
	path := instanceSocketPath(dir)
	if path == "" || !handoffSupported() {
		return nil
	}
	if fi, err := os.Lstat(path); err == nil {
		if fi.Mode()&os.ModeSocket == 0 && fi.Mode().IsRegular() && fi.Size() > 0 {
			return nil // not ours: leave it alone
		}
		os.Remove(path)
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil
	}
	os.Chmod(path, 0o600)
	s := &instanceServer{ln: ln, path: path}
	sem := make(chan struct{}, maxHandoffConns)
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		for i := 0; ; i++ {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			select {
			case sem <- struct{}{}:
			default:
				c.Close()
				continue
			}
			s.wg.Add(1)
			go func() {
				defer func() {
					<-sem
					s.wg.Done()
				}()
				serveHandoff(c, open)
			}()
		}
	}()
	return s
}

// close stops accepting and removes the socket.
func (s *instanceServer) close() {
	if s == nil {
		return
	}
	s.ln.Close()
	os.Remove(s.path)
	done := make(chan struct{})
	go func() { s.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(handoffDeadline):
	}
}

func serveHandoff(c net.Conn, open func([]string) bool) {
	defer c.Close()
	if !peerUIDOK(c) {
		return
	}
	c.SetDeadline(time.Now().Add(handoffDeadline))
	b, err := bufio.NewReaderSize(io.LimitReader(c, maxHandoffBytes+1), 4096).ReadBytes('\n')
	if err != nil {
		return // too long, cut short or too slow
	}
	urls, err := parseHandoff(b[:len(b)-1])
	if err != nil || !open(urls) {
		io.WriteString(c, "error\n")
		return
	}
	io.WriteString(c, "ok\n")
}

// handOff gives urls to the instance holding dir and reports whether it
// took them (the caller then exits). false: no instance answers.
func handOff(dir string, urls []string) bool {
	path := instanceSocketPath(dir)
	if path == "" || !handoffSupported() {
		return false
	}
	if fi, err := os.Lstat(path); err != nil || fi.Mode()&os.ModeSocket == 0 && runtime.GOOS != "windows" {
		return false
	}
	if urls == nil {
		urls = []string{}
	}
	msg, err := json.Marshal(handoffMsg{V: 1, URLs: urls})
	if err != nil || len(msg) > maxHandoffBytes {
		return false
	}
	c, err := net.DialTimeout("unix", path, time.Second)
	if err != nil {
		return false // refused: a crashed or exiting holder
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(handoffDeadline))
	if _, err := c.Write(append(msg, '\n')); err != nil { // (json.Marshal escapes newlines)
		return false
	}
	line, err := bufio.NewReader(io.LimitReader(c, 64)).ReadString('\n')
	return err == nil && line == "ok\n"
}
