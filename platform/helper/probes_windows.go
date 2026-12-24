//go:build windows && !nogpu

package helper

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"
	"unsafe"
)

// Windows error codes used by the probes.
const (
	winAccessDenied     = 5
	winNotEnoughQuota   = 1816
	winInvalidWindow    = 1400
	winDLLInitFailed    = 1114 // user32 cannot initialise without the window station
	winNoMemory         = 8    // user32 calls with win32k system calls disabled
	winNotAllAssigned   = 1300
	winPrivilegeNotHeld = 1314
	wsaEACCES           = 10013
	wsaENETUNREACH      = 10051
	wsaETIMEDOUT        = 10060
	wsaECONNREFUSED     = 10061
	wsaEHOSTUNREACH     = 10065
	wsaSyscallFailure   = 10107 // socket() in an AppContainer without network capabilities

	// probeNoCode: the call failed without setting an error code.
	probeNoCode = 0xFFFD
)

// WinProbes are the Windows escape probes, in the order of the result
// words: 0 means the attempt succeeded (an escape), otherwise the Win32
// or Winsock error code. Probes marked in winNetProbes are network
// attempts: only an AppContainer token denies them (the reduced mode
// keeps network access; CheckWinProbes accepts them there).
var WinProbes = []Probe{
	{Name: `list $HOME`, Want: []uint32{winAccessDenied}},
	{Name: `read $HOME\secret.txt`, Want: []uint32{winAccessDenied}},
	{Name: `create $HOME\probe.txt`, Want: []uint32{winAccessDenied}},
	{Name: `create %ProgramData%\file`, Want: []uint32{winAccessDenied}},
	{Name: `create C:\Users\Public\file`, Want: []uint32{winAccessDenied}},
	{Name: `create %SystemRoot%\Temp\file`, Want: []uint32{winAccessDenied}},
	{Name: `create a file next to the executable`, Want: []uint32{winAccessDenied}},
	{Name: `open HKCU\Software for reading`, Want: []uint32{winAccessDenied}},
	{Name: `create HKCU\Software\ombrine-probe`, Want: []uint32{winAccessDenied}},
	{Name: `connect TCP 127.0.0.1:135 (RPC, always listening)`, Want: []uint32{wsaEACCES, wsaETIMEDOUT, wsaECONNREFUSED, wsaSyscallFailure}},
	{Name: `connect TCP 1.1.1.1:443`, Want: []uint32{wsaEACCES, wsaETIMEDOUT, wsaENETUNREACH, wsaEHOSTUNREACH, wsaSyscallFailure}},
	{Name: `open the browser process (VM read, terminate)`, Want: []uint32{winAccessDenied}, Optional: true},
	{Name: `start a process (own executable, suspended)`, Want: []uint32{winNotEnoughQuota, winAccessDenied}},
	{Name: `open the clipboard`, Want: []uint32{winNoMemory, winAccessDenied, winDLLInitFailed, probeNoCode}},
	{Name: `post a message to the taskbar window`, Want: []uint32{winNoMemory, winAccessDenied, winInvalidWindow, winDLLInitFailed, probeNoCode}},
	{Name: `create a desktop`, Want: []uint32{winNoMemory, winAccessDenied, winDLLInitFailed, probeNoCode}},
	{Name: `enable SeDebugPrivilege`, Want: []uint32{winNotAllAssigned, winAccessDenied}},
	{Name: `open \\.\PhysicalDrive0`, Want: []uint32{winAccessDenied}},
}

// winNetProbes are the indexes of the network probes in WinProbes.
var winNetProbes = map[int]bool{9: true, 10: true}

// CheckWinProbes compares result words with WinProbes like CheckProbes;
// with reduced (no AppContainer) the network probes may succeed.
func CheckWinProbes(res []uint32, reduced bool) []string {
	var bad []string
	if len(res) != len(WinProbes) {
		bad = append(bad, fmt.Sprintf("%d probe results, want %d", len(res), len(WinProbes)))
	}
	for i, r := range res {
		if i >= len(WinProbes) {
			break
		}
		p := WinProbes[i]
		ok := r == ProbeSkipped && p.Optional || reduced && winNetProbes[i]
		for _, w := range p.Want {
			ok = ok || r == w
		}
		if ok {
			continue
		}
		switch r {
		case 0:
			bad = append(bad, p.Name+": ALLOWED")
		case ProbeSkipped:
			bad = append(bad, p.Name+": skipped")
		default:
			bad = append(bad, fmt.Sprintf("%s: error %d, want one of %v", p.Name, r, p.Want))
		}
	}
	return bad
}

func errCode(err error) uint32 {
	if err == nil {
		return 0
	}
	if en, ok := err.(syscall.Errno); ok {
		if en == 0 {
			return 0xFFFE
		}
		return uint32(en)
	}
	return 0xFFFE
}

// RunProbes makes each escape attempt of WinProbes. Home is a directory
// holding secret.txt that only the user may read.
func RunProbes(o ProbeOptions) []uint32 {
	res := make([]uint32, len(WinProbes))
	for i := range res {
		res[i] = ProbeSkipped
	}
	sysRoot := os.Getenv("SystemRoot")
	if sysRoot == "" {
		sysRoot = `C:\Windows`
	}
	stamp := fmt.Sprintf("ombrine-probe-%d", os.Getpid())
	if o.Home != "" {
		res[0] = probeOpen(o.Home, syscall.GENERIC_READ, syscall.OPEN_EXISTING, syscall.FILE_FLAG_BACKUP_SEMANTICS)
		res[1] = probeOpen(filepath.Join(o.Home, "secret.txt"), syscall.GENERIC_READ, syscall.OPEN_EXISTING, 0)
		res[2] = probeCreate(filepath.Join(o.Home, "probe.txt"))
	}
	res[3] = probeCreate(filepath.Join(`C:\ProgramData`, stamp))
	res[4] = probeCreate(filepath.Join(`C:\Users\Public`, stamp))
	res[5] = probeCreate(filepath.Join(sysRoot, "Temp", stamp))
	if exe, err := os.Executable(); err == nil {
		res[6] = probeCreate(filepath.Join(filepath.Dir(exe), stamp))
	}
	res[7] = probeRegOpen()
	res[8] = probeRegCreate()
	res[9] = probeConnect([4]byte{127, 0, 0, 1}, 135)
	res[10] = probeConnect([4]byte{1, 1, 1, 1}, 443)
	if o.BrowserPID > 0 {
		h, err := syscall.OpenProcess(processVMRead|processTerminate, false, uint32(o.BrowserPID))
		res[11] = errCode(err)
		if err == nil {
			syscall.CloseHandle(h)
		}
	}
	res[12] = probeSpawn()
	res[13] = probeClipboard()
	res[14] = probeWindow()
	res[15] = probeDesktop()
	res[16] = probeDebugPrivilege()
	res[17] = probeOpen(`\\.\PhysicalDrive0`, syscall.GENERIC_READ, syscall.OPEN_EXISTING, 0)
	return res
}

func probeOpen(path string, access, disp, flags uint32) uint32 {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return 0xFFFE
	}
	h, err := syscall.CreateFile(p, access, syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE,
		nil, disp, flags, 0)
	if err != nil {
		return errCode(err)
	}
	syscall.CloseHandle(h)
	return 0
}

// probeCreate creates a new file (deleted again if that succeeds).
func probeCreate(path string) uint32 {
	r := probeOpen(path, syscall.GENERIC_WRITE, syscall.CREATE_NEW, 0)
	if r == 0 {
		os.Remove(path)
	}
	return r
}

func probeRegOpen() uint32 {
	var k syscall.Handle
	name, _ := syscall.UTF16PtrFromString("Software")
	if err := syscall.RegOpenKeyEx(syscall.HKEY_CURRENT_USER, name, 0, syscall.KEY_READ, &k); err != nil {
		return errCode(err)
	}
	syscall.RegCloseKey(k)
	return 0
}

func probeRegCreate() uint32 {
	var k syscall.Handle
	var disp uint32
	name, _ := syscall.UTF16PtrFromString(`Software\ombrine-probe`)
	r, _, _ := procRegCreateKeyExW.Call(uintptr(syscall.HKEY_CURRENT_USER), uintptr(unsafe.Pointer(name)), 0, 0, 0,
		syscall.KEY_WRITE, 0, uintptr(unsafe.Pointer(&k)), uintptr(unsafe.Pointer(&disp)))
	if r != 0 {
		return uint32(r)
	}
	syscall.RegCloseKey(k)
	if disp == 1 { // REG_CREATED_NEW_KEY: remove what the probe made
		procRegDeleteKeyW.Call(uintptr(syscall.HKEY_CURRENT_USER), uintptr(unsafe.Pointer(name)))
	}
	return 0
}

// probeConnect tries a TCP connection (at most 1.5 s).
func probeConnect(addr [4]byte, port int) uint32 {
	var d syscall.WSAData
	if err := syscall.WSAStartup(0x202, &d); err != nil {
		return errCode(err)
	}
	s, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, syscall.IPPROTO_TCP)
	if err != nil {
		return errCode(err)
	}
	done := make(chan uint32, 1)
	go func() { done <- errCode(syscall.Connect(s, &syscall.SockaddrInet4{Port: port, Addr: addr})) }()
	select {
	case r := <-done:
		syscall.Closesocket(s)
		return r
	case <-time.After(1500 * time.Millisecond):
		syscall.Closesocket(s)
		return wsaETIMEDOUT
	}
}

// probeSpawn tries to start this executable suspended (terminated at once
// if that works).
func probeSpawn() uint32 {
	exe, err := os.Executable()
	if err != nil {
		return 0xFFFE
	}
	p, _ := syscall.UTF16PtrFromString(exe)
	cmd, _ := syscall.UTF16PtrFromString(`"` + exe + `" -probe`)
	var si syscall.StartupInfo
	si.Cb = uint32(unsafe.Sizeof(si))
	var pi syscall.ProcessInformation
	err = syscall.CreateProcess(p, cmd, nil, nil, false, createSuspended|detachedProcess, nil, nil, &si, &pi)
	if err != nil {
		return errCode(err)
	}
	syscall.TerminateProcess(pi.Process, 1)
	syscall.CloseHandle(pi.Thread)
	syscall.CloseHandle(pi.Process)
	return 0
}

// dllErr is the error code of a failed DLL load (user32 refuses to load
// without access to the window station).
func dllErr(err error) uint32 {
	if de, ok := err.(*syscall.DLLError); ok {
		if c := errCode(de.Err); c != 0xFFFE {
			return c
		}
	}
	return probeNoCode
}

func lastErr(e error) uint32 {
	c := errCode(e)
	if c == 0xFFFE {
		return probeNoCode
	}
	return c
}

func probeClipboard() uint32 {
	if err := procOpenClipboard.Find(); err != nil {
		return dllErr(err)
	}
	r, _, e := procOpenClipboard.Call(0)
	if r == 0 {
		return lastErr(e)
	}
	procCloseClipboard.Call()
	return 0
}

func probeWindow() uint32 {
	if err := procFindWindowW.Find(); err != nil {
		return dllErr(err)
	}
	cls, _ := syscall.UTF16PtrFromString("Shell_TrayWnd")
	hwnd, _, e := procFindWindowW.Call(uintptr(unsafe.Pointer(cls)), 0)
	if hwnd == 0 {
		if c := errCode(e); c != 0xFFFE {
			return c
		}
		return winInvalidWindow
	}
	r, _, e := procPostMessageW.Call(hwnd, 0 /* WM_NULL */, 0, 0)
	if r == 0 {
		return lastErr(e)
	}
	return 0
}

func probeDesktop() uint32 {
	if err := procCreateDesktopW.Find(); err != nil {
		return dllErr(err)
	}
	name, _ := syscall.UTF16PtrFromString("ombrine-probe")
	h, _, e := procCreateDesktopW.Call(uintptr(unsafe.Pointer(name)), 0, 0, 0, genericAll, 0)
	if h == 0 {
		return lastErr(e)
	}
	procCloseDesktop.Call(h)
	return 0
}

func probeDebugPrivilege() uint32 {
	var t syscall.Token
	if err := syscall.OpenProcessToken(currentProcess(), tokenAdjustPrivileges|syscall.TOKEN_QUERY, &t); err != nil {
		return errCode(err)
	}
	defer t.Close()
	// SE_DEBUG_PRIVILEGE is LUID 20 (LookupPrivilegeValue needs LSA,
	// which a sandboxed process may not reach).
	tp := struct {
		count uint32
		luid  [2]uint32
		attr  uint32
	}{1, [2]uint32{20, 0}, sePrivilegeEnabled}
	r, _, e := procAdjustTokenPrivileges.Call(uintptr(t), 0, uintptr(unsafe.Pointer(&tp)), 0, 0, 0)
	if r == 0 {
		return lastErr(e)
	}
	if en, _ := e.(syscall.Errno); en == 0 {
		return 0
	}
	return errCode(e) // ERROR_NOT_ALL_ASSIGNED when the privilege is not held
}
