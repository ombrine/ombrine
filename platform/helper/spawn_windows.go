//go:build windows && !nogpu

package helper

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"time"
)

// Available reports the sandbox mode helpers can run in on this system,
// or why none. ModeFull (AppContainer token built from a restricted
// low-integrity token, plus the job) needs Windows 8 or later; the
// reduced mode (restricted low-integrity token and the job, but no
// AppContainer: the helper keeps network access) is used only when
// allowReduced is set. Static checks only; a helper's start-up is the
// real test.
func Available(allowReduced bool) (Mode, string) {
	for _, p := range []*syscall.LazyProc{procCreateRestrictedToken, procSetTokenInformation, procCreateJobObjectW,
		procSetInformationJobObject, procAssignProcessToJobObject, procIsProcessInJob, procNtResumeProcess,
		procNtQuerySection, procSetProcessMitigationPolicy, procAddMandatoryAce, procSetSecurityInfo} {
		if err := p.Find(); err != nil {
			return 0, "Windows lacks " + p.Name
		}
	}
	if procNtCreateLowBoxToken.Find() == nil && procDeriveAppContainerSid.Find() == nil {
		return ModeFull, ""
	}
	if allowReduced {
		return ModeLandlockOnly, ""
	}
	return 0, "AppContainer tokens unavailable (Windows 8 or later needed)"
}

// TestOptions are test-only spawn flags.
type TestOptions struct {
	Home       string // escape probes: a directory only the user may read (the helper reads, lists and writes there)
	BrowserPID int    // escape probes: the browser's PID

	// Token selects another token than the mode's (sandbox experiments):
	// "ac" (AppContainer without restricting SIDs), "acr" (the ModeFull
	// token), "r" (the reduced token) or "lowil" (privileges removed and
	// groups deny-only at low integrity, no restricting SIDs).
	Token string
	// UILimits replaces the job's UI restrictions (0: all of them).
	UILimits uint32
	// NoJob starts the helper outside a job (the helper must refuse to run).
	NoJob bool
}

// SpawnOptions describe a helper to start.
type SpawnOptions struct {
	Role    string
	Mode    Mode
	ShmSize int64        // page-aligned, at most MaxShm
	Arg     string       // role-specific argument
	Test    *TestOptions // nil in production
	Stderr  *os.File     // the helper's stderr (nil: the browser's, if it has one)
	// Desktop grants the helper's SIDs read and create-window access to
	// the browser's window station and desktop, so that user32, gdi32
	// and D3D11 (DXVA hardware decode) initialise. Without it user32
	// cannot load in the helper at all (and its role can turn off win32k
	// system calls).
	Desktop bool
}

// Process is a running helper.
type Process struct {
	Pid int
	// Conn is the stream to the helper (two anonymous pipes). Messages,
	// the ready message included, are framed with a 4-byte little-endian
	// length (remote.StreamConn's framing). Close it after Kill: a Read
	// blocked on it returns once the helper is gone.
	Conn io.ReadWriteCloser
	Shm  []byte // the browser's read/write view of the section (the helper may change it at any time)
	// Sandbox is the browser's description of the helper's token
	// ("changenotifyonly+denyonly+restricted+lowil+appcontainer").
	Sandbox string

	proc     *os.Process
	hproc    syscall.Handle
	job      syscall.Handle
	exited   chan struct{}
	state    *os.ProcessState
	mu       sync.Mutex
	closed   bool // hproc and job are closed
	unmapped bool
}

// pipeConn is the browser's end of the helper's pipes.
type pipeConn struct {
	r, w *os.File
}

func (c *pipeConn) Read(b []byte) (int, error)  { return c.r.Read(b) }
func (c *pipeConn) Write(b []byte) (int, error) { return c.w.Write(b) }
func (c *pipeConn) Close() error {
	c.w.Close()
	return c.r.Close()
}

// pipeSize is the pipe buffer size: one maximal message plus framing.
const pipeSize = 72 << 10

// envHandles names the helper's inherited handles: "read,write,section".
const envHandles = "BROWSER_HELPER_HANDLES"

// Spawn starts a helper. It returns once the process runs inside its job;
// call WaitReady next. Safe for concurrent use.
//
// The process is the browser's own executable (os.StartProcess) started
// suspended with the helper token, no console, an environment holding
// only SystemRoot and the handle list, and exactly three inherited
// handles besides NUL standard input and output: the read end of the
// browser-to-helper pipe, the write end of the helper-to-browser pipe
// and the section (map read/write and query rights only). The browser
// then assigns it to a fresh job object (kill on close, one process, UI
// restrictions) and resumes it; the helper itself checks the job before
// it runs the role.
func Spawn(o SpawnOptions) (*Process, error) {
	if !validRole(o.Role) || !validArg(o.Arg) || o.ShmSize <= 0 || o.ShmSize > MaxShm || o.ShmSize%4096 != 0 {
		return nil, errors.New("helper: bad spawn options")
	}
	if _, why := Available(true); why != "" {
		return nil, fmt.Errorf("%w: %s", ErrUnsupported, why)
	}
	variant := ""
	uiLimits := uint32(jobUILimitAll)
	if t := o.Test; t != nil {
		variant = t.Token
		if t.UILimits != 0 {
			uiLimits = t.UILimits
		}
	}
	spec, err := specFor(o.Mode, variant)
	if err != nil {
		return nil, err
	}
	spec.desktop = spec.desktop || o.Desktop
	exe, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("helper: %w", err)
	}
	tok, desc, err := helperToken(spec)
	if err != nil {
		return nil, fmt.Errorf("%w: helper token: %v", ErrUnsupported, err)
	}
	defer tok.Close()
	job, err := newJob(uiLimits)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnsupported, err)
	}
	ok := false
	defer func() {
		if !ok {
			syscall.CloseHandle(job)
		}
	}()

	// Pipes: browser -> helper (down) and helper -> browser (up).
	var downR, downW, upR, upW syscall.Handle
	if err := syscall.CreatePipe(&downR, &downW, nil, pipeSize); err != nil {
		return nil, fmt.Errorf("helper: CreatePipe: %w", err)
	}
	if err := syscall.CreatePipe(&upR, &upW, nil, pipeSize); err != nil {
		syscall.CloseHandle(downR)
		syscall.CloseHandle(downW)
		return nil, fmt.Errorf("helper: CreatePipe: %w", err)
	}
	conn := &pipeConn{r: os.NewFile(uintptr(upR), "helper-up"), w: os.NewFile(uintptr(downW), "helper-down")}
	defer syscall.CloseHandle(downR)
	defer syscall.CloseHandle(upW)
	defer func() {
		if !ok {
			conn.Close()
		}
	}()
	sec, shm, err := newSection(o.ShmSize)
	if err != nil {
		return nil, fmt.Errorf("helper: %w", err)
	}
	defer syscall.CloseHandle(sec) // the view keeps the section alive
	defer func() {
		if !ok {
			unmapSection(shm)
		}
	}()
	// Inheritable duplicates for the child (closed once it started).
	var inh [3]syscall.Handle
	for i, src := range []struct {
		h      syscall.Handle
		access uint32
	}{{downR, 0}, {upW, 0}, {sec, sectionQuery | sectionMapRead | sectionMapWrite}} {
		h, err := dupInheritable(src.h, src.access)
		if err != nil {
			for _, x := range inh[:i] {
				syscall.CloseHandle(x)
			}
			return nil, fmt.Errorf("helper: DuplicateHandle: %w", err)
		}
		inh[i] = h
	}
	defer func() {
		for _, h := range inh {
			syscall.CloseHandle(h)
		}
	}()
	devnull, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		return nil, err
	}
	defer devnull.Close()
	stderr := o.Stderr
	if stderr == nil {
		stderr = os.Stderr
	}
	if stderr == nil {
		stderr = devnull
	}
	f := Flags{Role: o.Role, Stage: 1, Mode: o.Mode, Shm: o.ShmSize, T0: mono(), Arg: o.Arg}
	if t := o.Test; t != nil {
		f.Test, f.BrowserPID = true, t.BrowserPID
		if t.Home != "" {
			f.Home = "/" + filepath.ToSlash(t.Home) // "/C:/Users/..." (flags take absolute slash paths)
		}
	}
	sysRoot := os.Getenv("SystemRoot")
	if sysRoot == "" {
		sysRoot = `C:\Windows`
	}
	env := []string{"SystemRoot=" + sysRoot,
		envHandles + "=" + strconv.FormatUint(uint64(inh[0]), 10) + "," + strconv.FormatUint(uint64(inh[1]), 10) + "," +
			strconv.FormatUint(uint64(inh[2]), 10)}
	argv := append([]string{"ombrine-" + o.Role, Marker}, f.Args()...)
	p, err := os.StartProcess(exe, argv, &os.ProcAttr{
		Dir:   filepath.Join(sysRoot, "System32"), // readable by AppContainers; never the profile
		Env:   env,
		Files: []*os.File{devnull, devnull, stderr},
		Sys: &syscall.SysProcAttr{
			Token:                      tok,
			CreationFlags:              createSuspended | detachedProcess,
			HideWindow:                 true,
			AdditionalInheritedHandles: inh[:],
		},
	})
	if err != nil {
		return nil, fmt.Errorf("helper: start: %w", err)
	}
	// os.Process holds a handle, so the PID cannot be reused under us.
	hp, err := syscall.OpenProcess(processSetQuota|processTerminate|processSuspendResume|processQueryLimited|synchronize,
		false, uint32(p.Pid))
	if err != nil {
		p.Kill()
		p.Wait()
		return nil, fmt.Errorf("helper: OpenProcess: %w", err)
	}
	fail := func(what string, err error) (*Process, error) {
		syscall.TerminateProcess(hp, 1)
		syscall.CloseHandle(hp)
		p.Wait()
		return nil, fmt.Errorf("%w: %s: %v", ErrUnsupported, what, err)
	}
	if o.Test == nil || !o.Test.NoJob {
		r, _, e := procAssignProcessToJobObject.Call(uintptr(job), uintptr(hp))
		if err := boolErr(r, e); err != nil {
			return fail("AssignProcessToJobObject", err)
		}
	}
	if r, _, _ := procNtResumeProcess.Call(uintptr(hp)); r != statusSuccess {
		return fail("NtResumeProcess", fmt.Errorf("NTSTATUS 0x%08x", uint32(r)))
	}
	ok = true
	proc := &Process{Pid: p.Pid, Conn: conn, Shm: shm, Sandbox: desc, proc: p, hproc: hp, job: job, exited: make(chan struct{})}
	go func() {
		st, _ := p.Wait()
		proc.state = st
		close(proc.exited)
	}()
	return proc, nil
}

// ErrStartup wraps a start-up failure reported by the helper itself
// (deterministic: retrying will not help).
var ErrStartup = errors.New("helper: start-up failed")

// readFrame reads one length-prefixed message of at most max bytes.
func readFrame(r io.Reader, max int) ([]byte, error) {
	var hdr [4]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return nil, err
	}
	n := binary.LittleEndian.Uint32(hdr[:])
	if n > uint32(max) {
		return nil, errors.New("helper: oversized message")
	}
	b := make([]byte, n)
	if _, err := io.ReadFull(r, b); err != nil {
		return nil, err
	}
	return b, nil
}

// WaitReady reads the ready message (at most timeout) and decodes the
// role's payload into payload (if not nil). A failure the helper reports
// wraps ErrStartup; a helper that dies or stays silent gives another
// error (see ExitState). Anonymous pipes have no deadlines: on timeout
// the helper is killed, which ends the read.
func (p *Process) WaitReady(timeout time.Duration, payload any) (Ready, error) {
	type res struct {
		b   []byte
		err error
	}
	ch := make(chan res, 1)
	go func() {
		b, err := readFrame(p.Conn, MaxReady)
		ch <- res{b, err}
	}()
	var rr res
	t := time.NewTimer(timeout)
	defer t.Stop()
	select {
	case rr = <-ch:
	case <-t.C:
		p.Kill()
		rr = res{err: errors.New("timed out")}
	}
	if rr.err != nil {
		select {
		case <-p.exited:
		case <-time.After(time.Second):
		}
		return Ready{}, fmt.Errorf("helper did not become ready: %v (%s)", rr.err, exitString(p.ExitState()))
	}
	r, err := decodeReady(rr.b, payload)
	if err != nil {
		return r, err
	}
	if r.Err != "" {
		e := r.Err
		if len(e) > 300 {
			e = e[:300]
		}
		return r, fmt.Errorf("%w: %s", ErrStartup, e)
	}
	return r, nil
}

func exitString(st *os.ProcessState) string {
	if st == nil {
		return "still running"
	}
	return st.String()
}

// Kill terminates the helper's job (and so the helper; idempotent).
func (p *Process) Kill() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.closed {
		procTerminateJobObject.Call(uintptr(p.job), 1)
		syscall.TerminateProcess(p.hproc, 1)
	}
}

// Done is closed once the helper has exited.
func (p *Process) Done() <-chan struct{} { return p.exited }

// ExitState is the helper's exit status once Done is closed (nil before).
func (p *Process) ExitState() *os.ProcessState {
	select {
	case <-p.exited:
		return p.state
	default:
		return nil
	}
}

// Unmap releases the browser's view of the shared memory and, once the
// helper has exited, its process and job handles. The caller guarantees
// that no view of Shm is used any more.
func (p *Process) Unmap() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.unmapped {
		return
	}
	p.unmapped = true
	unmapSection(p.Shm)
	go func() {
		<-p.exited
		p.mu.Lock()
		defer p.mu.Unlock()
		if !p.closed {
			p.closed = true
			syscall.CloseHandle(p.hproc)
			syscall.CloseHandle(p.job) // the last handle: kills anything left in the job
		}
	}()
}
