//go:build linux

package android

import (
	"bufio"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"syscall"
	"time"
)

// listenShell creates the socket at path, reads the shell's token from
// stdin, accepts one connection from a process of our own uid, checks
// its HELLO and answers with ours.
func listenShell(path string, stdin io.Reader) (*conn, hello, error) {
	tokc := make(chan string, 1)
	go func() {
		line, _ := bufio.NewReaderSize(io.LimitReader(stdin, 256), 256).ReadString('\n')
		tokc <- line
	}()
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, hello{}, err
	}
	defer l.Close() // unlinks the socket file: nobody else can connect afterwards
	os.Chmod(path, 0o600)
	var token string
	select {
	case line := <-tokc:
		token = trimLine(line)
	case <-time.After(acceptTimeout):
		return nil, hello{}, errors.New("android: no token from the shell on stdin")
	}
	if b, err := hex.DecodeString(token); err != nil || len(b) != 16 {
		return nil, hello{}, errors.New("android: bad token from the shell")
	}
	l.SetDeadline(time.Now().Add(acceptTimeout))
	uc, err := l.AcceptUnix()
	if err != nil {
		return nil, hello{}, err
	}
	if err := checkPeer(uc); err != nil {
		uc.Close()
		return nil, hello{}, err
	}
	c := &conn{c: uc, pending: map[uint32]chan replyFDs{}, done: make(chan struct{})}
	// HELLO must be the first message
	uc.SetReadDeadline(time.Now().Add(helloTimeout))
	var f framer
	buf := make([]byte, 4096)
	for {
		n, err := uc.Read(buf)
		if err != nil {
			uc.Close()
			return nil, hello{}, fmt.Errorf("android: reading HELLO: %w", err)
		}
		if err := f.feed(buf[:n], nil); err != nil {
			uc.Close()
			return nil, hello{}, err
		}
		m, ok, err := f.next()
		if err != nil {
			uc.Close()
			return nil, hello{}, err
		}
		if !ok {
			continue
		}
		h, hok := parseHello(m.p)
		if m.typ != sHello || !hok || subtle.ConstantTimeCompare([]byte(h.token), []byte(token)) != 1 {
			uc.Close()
			return nil, hello{}, errors.New("android: bad HELLO from the shell")
		}
		c.pre = f // messages the shell sent right after HELLO
		uc.SetReadDeadline(time.Time{})
		c.send(gHello, new(enc).u32(ProtocolVersion).u32(uint32(os.Getpid())).b)
		return c, h, nil
	}
}

func trimLine(s string) string {
	for len(s) > 0 && (s[len(s)-1] == '\n' || s[len(s)-1] == '\r' || s[len(s)-1] == ' ') {
		s = s[:len(s)-1]
	}
	return s
}

// checkPeer accepts only a peer running as our own uid (SO_PEERCRED):
// the socket lives in the app's private cache directory anyway.
func checkPeer(uc *net.UnixConn) error {
	rc, err := uc.SyscallConn()
	if err != nil {
		return err
	}
	var cred *syscall.Ucred
	var cerr error
	if err := rc.Control(func(fd uintptr) {
		cred, cerr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil {
		return err
	}
	if cerr != nil {
		return cerr
	}
	if int(cred.Uid) != os.Getuid() {
		return fmt.Errorf("android: shell connection from uid %d refused", cred.Uid)
	}
	return nil
}
