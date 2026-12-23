//go:build linux || darwin || freebsd || openbsd || netbsd || dragonfly

package term

import (
	"os"
	"os/signal"
	"sync"
	"syscall"
	"unsafe"
)

func ioctl(fd, req uintptr, arg unsafe.Pointer) error {
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, fd, req, uintptr(arg)); e != 0 {
		return e
	}
	return nil
}

func tcget(fd uintptr, t *syscall.Termios) error {
	return ioctl(fd, ioctlGetTermios, unsafe.Pointer(t))
}

func tcset(fd uintptr, t *syscall.Termios) error {
	return ioctl(fd, ioctlSetTermios, unsafe.Pointer(t))
}

// IsTerminal reports whether fd refers to a terminal.
func IsTerminal(fd uintptr) bool {
	var t syscall.Termios
	return tcget(fd, &t) == nil
}

// Term is the process's terminal: input from stdin, output to stdout.
// Restore and Close may be called from any goroutine; Read and Write follow
// the usual io.Reader/io.Writer rules.
type Term struct {
	in, out *os.File

	mu        sync.Mutex
	orig      syscall.Termios // state at Open
	raw       bool            // raw mode currently applied
	suspended bool            // raw mode lifted by Suspend

	resized chan struct{}
	sig     chan os.Signal
	done    chan struct{}
	closed  bool
}

// Open returns the terminal on stdin/stdout, or ErrNotTerminal. It starts
// watching for window size changes (SIGWINCH).
func Open() (*Term, error) {
	if !IsTerminal(os.Stdin.Fd()) || !IsTerminal(os.Stdout.Fd()) {
		return nil, ErrNotTerminal
	}
	t := &Term{in: os.Stdin, out: os.Stdout, resized: make(chan struct{}, 1)}
	if err := tcget(t.in.Fd(), &t.orig); err != nil {
		return nil, err
	}
	t.sig = make(chan os.Signal, 1)
	t.done = make(chan struct{})
	signal.Notify(t.sig, syscall.SIGWINCH)
	go func(sig <-chan os.Signal, done <-chan struct{}, out chan struct{}) {
		for {
			select {
			case <-sig:
				notify(out)
			case <-done:
				return
			}
		}
	}(t.sig, t.done, t.resized)
	return t, nil
}

// Raw puts the terminal into raw mode: no echo, no line editing, no signal
// keys (Ctrl-C, Ctrl-Z and Ctrl-\ arrive as bytes), no CR/NL translation or
// flow control on input, no output post-processing (so "\n" does not imply
// a carriage return), 8-bit characters, and reads return as soon as one
// byte is available.
func (t *Term) Raw() error {
	if t == nil || t.in == nil {
		return errNotOpen
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return errClosed
	}
	if err := t.makeRaw(); err != nil {
		return err
	}
	t.suspended = false
	return nil
}

func (t *Term) makeRaw() error {
	r := t.orig
	r.Iflag &^= syscall.IGNBRK | syscall.BRKINT | syscall.PARMRK | syscall.ISTRIP |
		syscall.INLCR | syscall.IGNCR | syscall.ICRNL | syscall.IXON
	r.Oflag &^= syscall.OPOST
	r.Lflag &^= syscall.ECHO | syscall.ECHONL | syscall.ICANON | syscall.ISIG | syscall.IEXTEN
	r.Cflag &^= syscall.CSIZE | syscall.PARENB
	r.Cflag |= syscall.CS8
	r.Cc[syscall.VMIN] = 1
	r.Cc[syscall.VTIME] = 0
	if err := tcset(t.in.Fd(), &r); err != nil {
		return err
	}
	t.raw = true
	return nil
}

// Restore puts the terminal back into the state it had at Open. It is
// idempotent, safe to call from any goroutine (e.g. a signal handler or a
// deferred recover), and a no-op on a zero Term.
func (t *Term) Restore() error {
	if t == nil || t.in == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.suspended = false
	return t.restore()
}

func (t *Term) restore() error {
	if !t.raw {
		return nil
	}
	if err := tcset(t.in.Fd(), &t.orig); err != nil {
		return err
	}
	t.raw = false
	return nil
}

// Suspend temporarily restores the original terminal mode (e.g. before
// stopping the process on Ctrl-Z); Resume re-enters raw mode if Suspend
// left it.
func (t *Term) Suspend() error {
	if t == nil || t.in == nil {
		return errNotOpen
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.raw {
		return nil
	}
	if err := t.restore(); err != nil {
		return err
	}
	t.suspended = true
	return nil
}

// Resume undoes Suspend.
func (t *Term) Resume() error {
	if t == nil || t.in == nil {
		return errNotOpen
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.suspended || t.closed {
		return nil
	}
	t.suspended = false
	return t.makeRaw()
}

type winsize struct {
	Row, Col, Xpixel, Ypixel uint16
}

// Size returns the window size in character cells. It may report 0x0
// (e.g. a pseudo-terminal whose size was never set); callers should then
// assume a default such as 80x24.
func (t *Term) Size() (cols, rows int, err error) {
	if t == nil || t.in == nil {
		return 0, 0, errNotOpen
	}
	var ws winsize
	err = ioctl(t.out.Fd(), syscall.TIOCGWINSZ, unsafe.Pointer(&ws))
	if err != nil {
		err = ioctl(t.in.Fd(), syscall.TIOCGWINSZ, unsafe.Pointer(&ws))
	}
	if err != nil {
		return 0, 0, err
	}
	return int(ws.Col), int(ws.Row), nil
}

// Resized returns a channel that receives a value when the window size may
// have changed. Notifications coalesce (the channel has a buffer of one);
// call Size to get the new size.
func (t *Term) Resized() <-chan struct{} {
	if t == nil {
		return nil
	}
	return t.resized
}

// Read reads input bytes. Close does not interrupt a Read in progress.
func (t *Term) Read(p []byte) (int, error) {
	if t == nil || t.in == nil {
		return 0, errNotOpen
	}
	return t.in.Read(p)
}

// Write writes output bytes.
func (t *Term) Write(p []byte) (int, error) {
	if t == nil || t.out == nil {
		return 0, errNotOpen
	}
	return t.out.Write(p)
}

// Close restores the terminal and stops the resize watcher. Stdin and
// stdout stay open. Close is idempotent.
func (t *Term) Close() error {
	if t == nil || t.in == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	err := t.restore()
	t.suspended = false
	if !t.closed {
		t.closed = true
		signal.Stop(t.sig)
		close(t.done)
	}
	return err
}
