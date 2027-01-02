//go:build windows

package terminal

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"
)

const closeWait = 600 * time.Millisecond

// ConPTY and the process-creation calls around it that the syscall
// package does not wrap.
var (
	kernel32                      = syscall.NewLazyDLL("kernel32.dll")
	procCreatePseudoConsole       = kernel32.NewProc("CreatePseudoConsole")
	procResizePseudoConsole       = kernel32.NewProc("ResizePseudoConsole")
	procClosePseudoConsole        = kernel32.NewProc("ClosePseudoConsole")
	procCreatePipe                = kernel32.NewProc("CreatePipe")
	procInitProcThreadAttrList    = kernel32.NewProc("InitializeProcThreadAttributeList")
	procUpdateProcThreadAttribute = kernel32.NewProc("UpdateProcThreadAttribute")
	procDeleteProcThreadAttrList  = kernel32.NewProc("DeleteProcThreadAttributeList")
	procCreateProcessW            = kernel32.NewProc("CreateProcessW")
)

const (
	createUnicodeEnvironment         = 0x00000400
	extendedStartupInfoPresent       = 0x00080000
	procThreadAttributePseudoConsole = 0x00020016
	startfUseStdHandles              = 0x00000100
)

type securityAttributes struct {
	Length             uint32
	SecurityDescriptor uintptr
	InheritHandle      int32
}

// startupInfoEx is STARTUPINFOEXW: a STARTUPINFOW followed by its
// attribute list.
type startupInfoEx struct {
	syscall.StartupInfo
	attributeList unsafe.Pointer
}

// A ConPTY session: the shell runs on a hidden console whose host
// (conhost) turns the console's screen into terminal output and our
// input into key presses, through two pipes.
type ptyProcess struct {
	in   *os.File // our end of the pipe ConPTY reads input from
	out  *os.File // our end of the pipe ConPTY writes output to
	hpc  uintptr  // HPCON
	proc syscall.Handle

	mu      sync.Mutex
	waitCh  chan struct{}
	exitErr error
	exited  bool
	closed  bool
}

// startPTY creates a pseudo-console of cols by rows and starts shell on
// it, with no window of its own.
func startPTY(shell string, args, env []string, dir string, cols, rows int) (*ptyProcess, error) {
	if err := procCreatePseudoConsole.Find(); err != nil {
		return nil, errors.New("terminal: this copy of Windows has no ConPTY (Windows 10 version 1809 or later is needed)")
	}
	if cols < 1 {
		cols = 80
	}
	if rows < 1 {
		rows = 24
	}
	inW, inR, err := createPipe()
	if err != nil {
		return nil, err
	}
	// The pseudo-console writes to the second pipe's write end, which
	// is the first value createPipe returns.
	outW, outR, err := createPipe()
	if err != nil {
		_ = syscall.CloseHandle(inW)
		_ = syscall.CloseHandle(inR)
		return nil, err
	}
	size := uintptr(uint32(uint16(cols)) | uint32(uint16(rows))<<16)
	var hpc uintptr
	// Both calls return an HRESULT, where 0 means success.
	if r, _, _ := procCreatePseudoConsole.Call(size, uintptr(inR), uintptr(outW), 0, uintptr(unsafe.Pointer(&hpc))); r != 0 {
		_ = syscall.CloseHandle(inW)
		_ = syscall.CloseHandle(inR)
		_ = syscall.CloseHandle(outW)
		_ = syscall.CloseHandle(outR)
		return nil, fmt.Errorf("terminal: create pseudo-console: 0x%08x", r)
	}
	// The pseudo-console holds its own copies; only our ends stay open,
	// and child processes must not inherit them.
	_ = syscall.CloseHandle(inR)
	_ = syscall.CloseHandle(outW)
	_ = syscall.SetHandleInformation(inW, syscall.HANDLE_FLAG_INHERIT, 0)
	_ = syscall.SetHandleInformation(outR, syscall.HANDLE_FLAG_INHERIT, 0)

	proc, err := startOnPseudoConsole(hpc, shell, args, env, dir)
	if err != nil {
		_ = syscall.CloseHandle(inW)
		_ = syscall.CloseHandle(outR)
		procClosePseudoConsole.Call(hpc)
		return nil, err
	}
	p := &ptyProcess{
		in:     os.NewFile(uintptr(inW), "terminal-input"),
		out:    os.NewFile(uintptr(outR), "terminal-output"),
		hpc:    hpc,
		proc:   proc,
		waitCh: make(chan struct{}),
	}
	go p.wait()
	return p, nil
}

// createPipe makes an anonymous pipe whose both ends are inheritable
// handles, as the pseudo-console's copies are handed out that way. It
// returns the write end first, then the read end.
func createPipe() (write, read syscall.Handle, err error) {
	sa := securityAttributes{Length: uint32(unsafe.Sizeof(securityAttributes{})), InheritHandle: 1}
	var r, w syscall.Handle
	if ok, _, e := procCreatePipe.Call(uintptr(unsafe.Pointer(&r)), uintptr(unsafe.Pointer(&w)), uintptr(unsafe.Pointer(&sa)), 0); ok == 0 {
		return 0, 0, fmt.Errorf("terminal: create pipe: %w", e)
	}
	return w, r, nil
}

// startOnPseudoConsole starts shell attached to the pseudo-console hpc,
// in a new process with no inherited handles and no console window.
func startOnPseudoConsole(hpc uintptr, shell string, args, env []string, dir string) (syscall.Handle, error) {
	path, err := exec.LookPath(shell)
	if err != nil {
		return 0, fmt.Errorf("terminal: find %s: %w", shell, err)
	}
	if path, err = filepath.Abs(path); err != nil {
		return 0, fmt.Errorf("terminal: find %s: %w", shell, err)
	}
	argv := make([]string, 0, len(args)+1)
	argv = append(argv, path)
	argv = append(argv, args...)
	var line strings.Builder
	for i, a := range argv {
		if i > 0 {
			line.WriteByte(' ')
		}
		line.WriteString(syscall.EscapeArg(a))
	}
	// The environment block is a sequence of NUL-terminated "name=value"
	// strings followed by an empty one.
	var block []uint16
	for _, kv := range env {
		block = append(block, utf16.Encode([]rune(kv))...)
		block = append(block, 0)
	}
	block = append(block, 0)

	app, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return 0, fmt.Errorf("terminal: start %s: %w", shell, err)
	}
	cmdline, err := syscall.UTF16PtrFromString(line.String())
	if err != nil {
		return 0, fmt.Errorf("terminal: start %s: %w", shell, err)
	}
	var cwd *uint16
	if dir != "" {
		if cwd, err = syscall.UTF16PtrFromString(dir); err != nil {
			return 0, fmt.Errorf("terminal: start %s: %w", shell, err)
		}
	}

	// The pseudo-console is passed as a process-creation attribute, in
	// a list the size of which the first call reports.
	var size uintptr
	_, _, _ = procInitProcThreadAttrList.Call(0, 1, 0, uintptr(unsafe.Pointer(&size)))
	if size == 0 {
		return 0, fmt.Errorf("terminal: start %s: no attribute list size", shell)
	}
	list := make([]byte, size)
	lpList := unsafe.Pointer(&list[0])
	if r, _, e := procInitProcThreadAttrList.Call(uintptr(lpList), 1, 0, uintptr(unsafe.Pointer(&size))); r == 0 {
		return 0, fmt.Errorf("terminal: initialize attribute list: %w", e)
	}
	defer func() {
		procDeleteProcThreadAttrList.Call(uintptr(lpList))
		runtime.KeepAlive(list)
	}()
	// The attribute's value is the handle itself, with its own size.
	if r, _, e := procUpdateProcThreadAttribute.Call(uintptr(lpList), 0, procThreadAttributePseudoConsole,
		hpc, unsafe.Sizeof(hpc), 0, 0); r == 0 {
		return 0, fmt.Errorf("terminal: set pseudo-console attribute: %w", e)
	}

	si := startupInfoEx{attributeList: lpList}
	si.Cb = uint32(unsafe.Sizeof(si))
	// The child must not inherit our own standard handles. When the
	// caller's handles are pipes or files (an SSH session, redirected
	// output), the console duplicates them into the child, and the
	// shell then writes its text there instead of to the pseudo-console,
	// where only the screen updates (titles, cursor moves) arrive.
	// Asking for NULL handles makes the console substitute its own.
	si.Flags = startfUseStdHandles
	si.StdInput, si.StdOutput, si.StdErr = 0, 0, 0
	var pi syscall.ProcessInformation
	r, _, e := procCreateProcessW.Call(
		uintptr(unsafe.Pointer(app)), uintptr(unsafe.Pointer(cmdline)), 0, 0, 0,
		createUnicodeEnvironment|extendedStartupInfoPresent,
		uintptr(unsafe.Pointer(&block[0])), uintptr(unsafe.Pointer(cwd)),
		uintptr(unsafe.Pointer(&si)), uintptr(unsafe.Pointer(&pi)))
	if r == 0 {
		return 0, fmt.Errorf("terminal: start %s: %w", shell, e)
	}
	_ = syscall.CloseHandle(pi.Thread)
	return pi.Process, nil
}

// wait records the shell's exit status, then ends the session if the
// output pipe stays open: programs the shell left running keep the
// console alive, but the tab ends with its shell, as a terminal window
// does.
func (p *ptyProcess) wait() {
	_, _ = syscall.WaitForSingleObject(p.proc, syscall.INFINITE)
	var code uint32
	p.mu.Lock()
	_ = syscall.GetExitCodeProcess(p.proc, &code)
	_ = syscall.CloseHandle(p.proc)
	p.proc = 0
	if code != 0 {
		p.exitErr = fmt.Errorf("exit status %d", code)
	}
	p.exited = true
	p.mu.Unlock()
	close(p.waitCh)
	time.Sleep(closeWait / 2)
	_ = p.close()
}

func (p *ptyProcess) read(b []byte) (int, error) {
	if p.out == nil {
		return 0, errors.New("terminal: closed")
	}
	n, err := p.out.Read(b)
	if err != nil {
		// The console host is gone and the pipe has been drained to its
		// end: release our side.
		_ = p.out.Close()
	}
	return n, err
}

func (p *ptyProcess) write(b []byte) (int, error) {
	if p.in == nil {
		return 0, errors.New("terminal: closed")
	}
	return p.in.Write(b)
}

func (p *ptyProcess) resize(cols, rows int) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return errors.New("terminal: closed")
	}
	if cols < 1 {
		cols = 1
	}
	if rows < 1 {
		rows = 1
	}
	if cols > 32767 {
		cols = 32767
	}
	if rows > 32767 {
		rows = 32767
	}
	size := uintptr(uint32(uint16(cols)) | uint32(uint16(rows))<<16)
	if r, _, _ := procResizePseudoConsole.Call(p.hpc, size); r != 0 {
		return fmt.Errorf("terminal: resize: 0x%08x", r)
	}
	return nil
}

func (p *ptyProcess) exitError() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.exitErr
}

func (p *ptyProcess) close() error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}
	p.closed = true
	p.mu.Unlock()

	// Closing our end of the input pipe is the hang-up: the console
	// tells the shell it is closing. ClosePseudoConsole then ends the
	// console, but it waits for every program attached to it, so it runs
	// on its own and we do not wait for it for long.
	done := make(chan struct{})
	go func() {
		procClosePseudoConsole.Call(p.hpc)
		close(done)
	}()
	if p.in != nil {
		_ = p.in.Close()
	}
	select {
	case <-p.waitCh:
	case <-time.After(closeWait / 2):
		p.mu.Lock()
		if !p.exited {
			_ = syscall.TerminateProcess(p.proc, 1)
		}
		p.mu.Unlock()
		select {
		case <-p.waitCh:
		case <-time.After(closeWait / 2):
		}
	}
	select {
	case <-done:
	case <-time.After(closeWait / 2):
		// The console host would not go: close our end of the output
		// pipe anyway, which unblocks a reader waiting on it.
		if p.out != nil {
			_ = p.out.Close()
		}
	}
	return nil
}
