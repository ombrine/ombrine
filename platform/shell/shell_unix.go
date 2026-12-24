//go:build unix && !darwin

package shell

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"syscall"

	"browser/platform/internal/hostsvc"
	"time"

	"browser/internal/brand"
)

const (
	fmDest     = "org.freedesktop.FileManager1"
	fmPath     = objectPath("/org/freedesktop/FileManager1")
	portalDest = "org.freedesktop.portal.Desktop"
	portalPath = objectPath("/org/freedesktop/portal/desktop")
	portalURI  = "org.freedesktop.portal.OpenURI"
	portalReq  = "org.freedesktop.portal.Request"
)

// Tunables (variables so tests can shorten them).
var (
	// portalWait is how long a portal call waits for the Request's
	// Response signal before returning success and lingering in the
	// background (closing the connection would cancel an app-chooser
	// dialog the portal may be showing).
	portalWait = 1500 * time.Millisecond
	// lingerTimeout bounds the background wait for the Response.
	lingerTimeout = 2 * time.Minute
)

// lingerSlots bounds the connections kept open in the background.
var lingerSlots = make(chan struct{}, 8)

// ShowInFolder opens the OS file manager on the directory containing
// path, selecting the file where the platform supports it. It asks
// org.freedesktop.FileManager1.ShowItems and falls back to the desktop
// portal's OpenURI.OpenDirectory, then (portals older than version 3,
// without OpenDirectory) to OpenURI.OpenFile on the directory, which
// opens it with the default handler for folders.
func ShowInFolder(path string) error {
	if err := checkPath(path); err != nil {
		return err
	}
	b, err := dialSessionBus(time.Now().Add(callTimeout))
	if err != nil {
		return fmt.Errorf("shell: %w", err)
	}
	_, fmErr := b.call(fmDest, fmPath, fmDest, "ShowItems", "ass", []any{[]string{fileURI(path)}, ""}, nil)
	if fmErr == nil {
		b.Close()
		return nil
	}
	pErr := portalCall(b, "OpenDirectory", path, true)
	if pErr == nil {
		return nil
	}
	var be *busError
	if errors.As(pErr, &be) && be.name == "org.freedesktop.DBus.Error.UnknownMethod" {
		if b2, err := dialSessionBus(time.Now().Add(callTimeout)); err == nil {
			if err := portalCall(b2, "OpenFile", filepath.Dir(path), true); err == nil {
				return nil
			} else {
				pErr = err
			}
		}
	}
	return fmt.Errorf("shell: show in folder: file manager: %v; portal: %w", fmErr, pErr)
}

// OpenFile opens path with the user's default application through the
// desktop portal (OpenURI.OpenFile, passing an fd). Nothing is executed
// by the browser itself.
func OpenFile(path string) error {
	if err := checkPath(path); err != nil {
		return err
	}
	if err := checkOpenableUnix(path); err != nil {
		return err
	}
	if h := hostsvc.Get(); h != nil && h.Opener != nil {
		return h.Opener.OpenFile(path) // the Android app's shell (ACTION_VIEW)
	}
	b, err := dialSessionBus(time.Now().Add(callTimeout))
	if err != nil {
		return fmt.Errorf("shell: %w", err)
	}
	if err := portalCall(b, "OpenFile", path, false); err != nil {
		return fmt.Errorf("shell: open: %w", err)
	}
	return nil
}

// portalCall calls OpenURI.<method>("", fd, options) and waits briefly
// for the Request's Response. It takes ownership of b: b is closed, or
// handed to a background goroutine that keeps it open until the Response
// arrives.
func portalCall(b *busConn, method, path string, allowDir bool) error {
	fd, err := openForPortal(path, allowDir)
	if err != nil {
		b.Close()
		return err
	}
	defer syscall.Close(fd)

	token := newToken()
	opts := map[string]variant{"handle_token": {"s", token}}
	if method == "OpenFile" {
		opts["ask"] = variant{"b", false}
	}
	handle := requestPath(b.name, token)
	if handle != "" {
		// Unicast signals reach us anyway on dbus-daemon; the match is
		// for brokers that need it. Failure is harmless.
		rule := "type='signal',sender='" + portalDest + "',interface='" + portalReq +
			"',member='Response',path='" + string(handle) + "'"
		b.call("org.freedesktop.DBus", "/org/freedesktop/DBus", "org.freedesktop.DBus", "AddMatch", "s", []any{rule}, nil)
	}
	reply, err := b.call(portalDest, portalPath, portalURI, method, "sha{sv}", []any{"", unixFD(0), opts}, []int{fd})
	if err != nil {
		b.Close()
		return err
	}
	if a, err := reply.args(); err == nil && len(a) == 1 {
		if h, ok := a[0].(objectPath); ok {
			handle = h
		}
	}
	if handle == "" {
		b.Close()
		return nil
	}

	// Wait a little for the outcome so real failures can be reported.
	portalOwner := reply.sender
	wait := time.Now().Add(portalWait)
	b.c.SetDeadline(wait)
	sig, err := b.nextSignal(handle, portalReq, "Response", portalOwner)
	if err == nil {
		b.Close()
		return responseError(sig)
	}
	var ne interface{ Timeout() bool }
	if !errors.As(err, &ne) || !ne.Timeout() {
		b.Close()
		return nil // the call itself was accepted
	}
	linger := lingerTimeout // read here: tests change it
	select {
	case lingerSlots <- struct{}{}:
		go func() {
			defer func() { <-lingerSlots }()
			b.c.SetDeadline(time.Now().Add(linger))
			b.nextSignal(handle, portalReq, "Response", portalOwner)
			b.Close()
		}()
	default:
		b.Close()
	}
	return nil
}

// responseError interprets a Request.Response(u response, a{sv} results)
// signal: 0 success, 1 cancelled by the user, 2 other failure.
func responseError(sig *message) error {
	a, err := sig.args()
	if err != nil || len(a) == 0 {
		return nil
	}
	code, _ := a[0].(uint32)
	switch code {
	case 0:
		return nil
	case 1:
		return errors.New("portal: cancelled")
	}
	return fmt.Errorf("portal: request failed (response %d)", code)
}

// openForPortal opens path read-only for fd passing. O_NONBLOCK keeps a
// FIFO from blocking the open; OpenFile (allowDir=false) also refuses
// symlinks, directories and files with execute bits set.
func openForPortal(path string, allowDir bool) (int, error) {
	flags := syscall.O_RDONLY | syscall.O_CLOEXEC | syscall.O_NONBLOCK | syscall.O_NOCTTY
	if !allowDir {
		flags |= syscall.O_NOFOLLOW
	}
	var fd int
	var err error
	for {
		fd, err = syscall.Open(path, flags, 0)
		if err != syscall.EINTR {
			break
		}
	}
	if err != nil {
		return -1, fmt.Errorf("shell: open %s: %w", path, err)
	}
	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil {
		syscall.Close(fd)
		return -1, fmt.Errorf("shell: stat %s: %w", path, err)
	}
	m := uint32(st.Mode) & syscall.S_IFMT
	if !allowDir {
		if m != syscall.S_IFREG {
			syscall.Close(fd)
			return -1, errors.New("shell: not a regular file")
		}
		if st.Mode&0o111 != 0 {
			syscall.Close(fd)
			return -1, errors.New("shell: refusing to open executable file")
		}
		return fd, nil
	}
	if m != syscall.S_IFREG && m != syscall.S_IFDIR {
		syscall.Close(fd)
		return -1, errors.New("shell: not a regular file or directory")
	}
	return fd, nil
}

// newToken returns a random portal handle token ([A-Za-z0-9_]).
func newToken() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return brand.ID
	}
	return brand.ID + hex.EncodeToString(b[:])
}

// requestPath predicts the portal Request object path for a handle
// token: /org/freedesktop/portal/desktop/request/SENDER/TOKEN, where
// SENDER is the unique name without ':' and with '.' replaced by '_'.
func requestPath(unique, token string) objectPath {
	s := strings.ReplaceAll(strings.TrimPrefix(unique, ":"), ".", "_")
	if s == "" {
		return ""
	}
	p := "/org/freedesktop/portal/desktop/request/" + s + "/" + token
	if !validObjectPath(p) {
		return ""
	}
	return objectPath(p)
}
