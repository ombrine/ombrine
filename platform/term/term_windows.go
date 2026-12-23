//go:build windows

package term

import (
	"errors"
	"io"
	"os"
	"sync"
	"syscall"
	"time"
	"unicode/utf16"
	"unicode/utf8"
	"unsafe"
)

var (
	kernel32                       = syscall.NewLazyDLL("kernel32.dll")
	procSetConsoleMode             = kernel32.NewProc("SetConsoleMode")
	procGetConsoleScreenBufferInfo = kernel32.NewProc("GetConsoleScreenBufferInfo")
	procGetConsoleCP               = kernel32.NewProc("GetConsoleCP")
	procGetConsoleOutputCP         = kernel32.NewProc("GetConsoleOutputCP")
	procSetConsoleCP               = kernel32.NewProc("SetConsoleCP")
	procSetConsoleOutputCP         = kernel32.NewProc("SetConsoleOutputCP")
)

// Console mode flags.
const (
	enableWindowInput           = 0x0008
	enableExtendedFlags         = 0x0080 // with QUICK_EDIT_MODE (0x40) clear: no mouse selection
	enableVirtualTerminalInput  = 0x0200
	enableProcessedOutput       = 0x0001
	enableVirtualTerminalOutput = 0x0004 // ENABLE_VIRTUAL_TERMINAL_PROCESSING
	disableNewlineAutoReturn    = 0x0008

	rawInputMode  = enableVirtualTerminalInput | enableWindowInput | enableExtendedFlags
	rawOutputMode = enableProcessedOutput | enableVirtualTerminalOutput | disableNewlineAutoReturn

	cpUTF8             = 65001
	resizePollInterval = 250 * time.Millisecond
	maxZeroReads       = 100
)

var (
	errVTOutput = errors.New("term: console does not support virtual terminal output")
	errVTInput  = errors.New("term: console does not support virtual terminal input")
	errCSBI     = errors.New("term: GetConsoleScreenBufferInfo failed")
)

type coord struct{ X, Y int16 }

type smallRect struct{ Left, Top, Right, Bottom int16 }

type consoleScreenBufferInfo struct {
	Size              coord
	CursorPosition    coord
	Attributes        uint16
	Window            smallRect
	MaximumWindowSize coord
}

func setConsoleMode(h syscall.Handle, mode uint32) error {
	r, _, err := procSetConsoleMode.Call(uintptr(h), uintptr(mode))
	if r == 0 {
		return err
	}
	return nil
}

func getCP(p *syscall.LazyProc) uint32 {
	r, _, _ := p.Call()
	return uint32(r)
}

func setCP(p *syscall.LazyProc, cp uint32) {
	if cp != 0 {
		p.Call(uintptr(cp))
	}
}

// IsTerminal reports whether fd (a Windows handle) is a console.
func IsTerminal(fd uintptr) bool {
	var mode uint32
	return syscall.GetConsoleMode(syscall.Handle(fd), &mode) == nil
}

// Term is the process's console: input from stdin, output to stdout.
// Restore and Close may be called from any goroutine; Read and Write follow
// the usual io.Reader/io.Writer rules.
type Term struct {
	in, out syscall.Handle
	outFile *os.File

	mu              sync.Mutex
	inMode, outMode uint32 // modes at Open
	inCP, outCP     uint32 // code pages before Raw
	raw             bool
	suspended       bool
	closed          bool
	resized         chan struct{}
	done            chan struct{}

	rmu     sync.Mutex
	pending []byte // decoded input not yet returned by Read
	hi      uint16 // high surrogate carried over from the previous read
}

// Open returns the console on stdin/stdout, or ErrNotTerminal. It starts
// polling the window size for changes.
func Open() (*Term, error) {
	in, out := syscall.Stdin, syscall.Stdout
	t := &Term{in: in, out: out, outFile: os.Stdout, resized: make(chan struct{}, 1)}
	if syscall.GetConsoleMode(in, &t.inMode) != nil || syscall.GetConsoleMode(out, &t.outMode) != nil {
		return nil, ErrNotTerminal
	}
	t.done = make(chan struct{})
	go t.watch()
	return t, nil
}

func (t *Term) watch() {
	tick := time.NewTicker(resizePollInterval)
	defer tick.Stop()
	lc, lr, _ := t.Size()
	for {
		select {
		case <-tick.C:
			if c, r, err := t.Size(); err == nil && (c != lc || r != lr) {
				lc, lr = c, r
				notify(t.resized)
			}
		case <-t.done:
			return
		}
	}
}

// Raw switches the console to virtual-terminal mode: VT input sequences
// without line editing, echo or Ctrl-C processing (Ctrl-C arrives as a
// byte), mouse selection off; VT output processing on; UTF-8 code pages.
func (t *Term) Raw() error {
	if t == nil || t.in == 0 {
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
	if t.raw {
		return nil
	}
	if err := setConsoleMode(t.out, rawOutputMode); err != nil {
		return errVTOutput
	}
	if err := setConsoleMode(t.in, rawInputMode); err != nil {
		setConsoleMode(t.out, t.outMode)
		return errVTInput
	}
	t.inCP, t.outCP = getCP(procGetConsoleCP), getCP(procGetConsoleOutputCP)
	setCP(procSetConsoleCP, cpUTF8)
	setCP(procSetConsoleOutputCP, cpUTF8)
	t.raw = true
	return nil
}

// Restore puts the console back into the state it had at Open. It is
// idempotent, safe to call from any goroutine, and a no-op on a zero Term.
func (t *Term) Restore() error {
	if t == nil || t.in == 0 {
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
	setCP(procSetConsoleCP, t.inCP)
	setCP(procSetConsoleOutputCP, t.outCP)
	err1 := setConsoleMode(t.in, t.inMode)
	err2 := setConsoleMode(t.out, t.outMode)
	t.raw = false
	if err1 != nil {
		return err1
	}
	return err2
}

// Suspend temporarily restores the original console mode; Resume re-enters
// raw mode if Suspend left it.
func (t *Term) Suspend() error {
	if t == nil || t.in == 0 {
		return errNotOpen
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.raw {
		return nil
	}
	t.suspended = true
	return t.restore()
}

// Resume undoes Suspend.
func (t *Term) Resume() error {
	if t == nil || t.in == 0 {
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

// Size returns the size of the console window (not of the screen buffer)
// in character cells. Callers should treat 0x0 as unknown and assume a
// default such as 80x24.
func (t *Term) Size() (cols, rows int, err error) {
	if t == nil || t.out == 0 {
		return 0, 0, errNotOpen
	}
	var info consoleScreenBufferInfo
	r, _, e := procGetConsoleScreenBufferInfo.Call(uintptr(t.out), uintptr(unsafe.Pointer(&info)))
	if r == 0 {
		if e == nil {
			e = errCSBI
		}
		return 0, 0, e
	}
	cols = int(info.Window.Right) - int(info.Window.Left) + 1
	rows = int(info.Window.Bottom) - int(info.Window.Top) + 1
	return max(cols, 0), max(rows, 0), nil
}

// Resized returns a channel that receives a value when the window size
// changed (polled every 250 ms). Notifications coalesce.
func (t *Term) Resized() <-chan struct{} {
	if t == nil {
		return nil
	}
	return t.resized
}

// Read reads input as UTF-8 bytes (VT sequences for special keys, mouse
// and paste). It reads UTF-16 from the console (ReadConsoleW), which works
// independently of the input code page. Close does not interrupt a Read in
// progress.
func (t *Term) Read(p []byte) (int, error) {
	if t == nil || t.in == 0 {
		return 0, errNotOpen
	}
	if len(p) == 0 {
		return 0, nil
	}
	t.rmu.Lock()
	defer t.rmu.Unlock()
	for zero := 0; len(t.pending) == 0; {
		var buf [512]uint16
		var n uint32
		if err := syscall.ReadConsole(t.in, &buf[0], uint32(len(buf)), &n, nil); err != nil {
			return 0, err
		}
		if n == 0 {
			if zero++; zero >= maxZeroReads {
				return 0, io.EOF
			}
			continue
		}
		t.decode(buf[:n])
	}
	n := copy(p, t.pending)
	t.pending = t.pending[:copy(t.pending, t.pending[n:])]
	return n, nil
}

// decode appends the UTF-8 form of u to t.pending, carrying a trailing high
// surrogate over to the next read.
func (t *Term) decode(u []uint16) {
	for _, c := range u {
		switch {
		case t.hi != 0 && c >= 0xdc00 && c <= 0xdfff:
			t.pending = utf8.AppendRune(t.pending, utf16.DecodeRune(rune(t.hi), rune(c)))
			t.hi = 0
			continue
		case t.hi != 0:
			t.pending = utf8.AppendRune(t.pending, utf8.RuneError)
			t.hi = 0
		}
		switch {
		case c >= 0xd800 && c <= 0xdbff:
			t.hi = c
		case c >= 0xdc00 && c <= 0xdfff:
			t.pending = utf8.AppendRune(t.pending, utf8.RuneError)
		default:
			t.pending = utf8.AppendRune(t.pending, rune(c))
		}
	}
}

// Write writes output bytes (UTF-8 with VT sequences).
func (t *Term) Write(p []byte) (int, error) {
	if t == nil || t.outFile == nil {
		return 0, errNotOpen
	}
	return t.outFile.Write(p)
}

// Close restores the console and stops the resize watcher. Stdin and
// stdout stay open. Close is idempotent.
func (t *Term) Close() error {
	if t == nil || t.in == 0 {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	err := t.restore()
	t.suspended = false
	if !t.closed {
		t.closed = true
		close(t.done)
	}
	return err
}
