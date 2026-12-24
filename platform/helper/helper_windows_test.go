//go:build windows && !nogpu

package helper

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

// The test binary is os.Executable() for Spawn: TestMain dispatches the
// helper roles registered below like cmd/browser does, so these tests run
// the real token, job, pipes and section.
func init() {
	Register("echo", RoleSpec{Policy: func(*Flags) (*Policy, error) { return &Policy{}, nil }, Main: echoMain})
	Register("badpolicy", RoleSpec{
		Policy: func(*Flags) (*Policy, error) { return nil, errors.New("no device") },
		Main:   echoMain,
	})
}

func TestMain(m *testing.M) {
	RunIfHelper()
	os.Exit(m.Run())
}

type echoReady struct {
	Arg   string   `json:"arg"`
	Env   string   `json:"env"`
	Probe []uint32 `json:"probe"`
}

// echoMain answers "shm" by writing into the shared memory, "crash" by
// exiting with status 7, and echoes anything else (framed messages).
func echoMain(s *Stage2) {
	s.Mark("echo_init")
	if err := s.LockDown(); err != nil {
		s.Fail(err)
	}
	if err := s.Ready(echoReady{Arg: s.Flags.Arg, Env: strings.Join(os.Environ(), " "), Probe: s.Probes()}); err != nil {
		os.Exit(9)
	}
	for {
		msg, err := readFrame(s.Conn, 4096)
		if err != nil {
			fmt.Fprintln(os.Stderr, "echo helper: read:", err)
			return
		}
		switch string(msg) {
		case "shm":
			copy(s.Shm[100:], "from helper")
			msg = []byte(string(s.Shm[:11]))
		case "crash":
			os.Exit(7)
		}
		if string(msg) == "com" {
			msg = []byte(comProbe())
		}
		if name, ok := strings.CutPrefix(string(msg), "open:"); ok {
			p, _ := syscall.UTF16PtrFromString(name)
			code := uint32(0)
			h, err := syscall.CreateFile(p, syscall.GENERIC_READ, syscall.FILE_SHARE_READ, nil, syscall.OPEN_EXISTING, 0, 0)
			if err != nil {
				code = errCode(err)
			} else {
				syscall.CloseHandle(h)
			}
			msg = []byte(fmt.Sprint(code))
		}
		if name, ok := strings.CutPrefix(string(msg), "load:"); ok {
			code := uint32(0)
			if _, err := syscall.LoadLibrary(name); err != nil {
				code = errCode(err)
			}
			msg = []byte(fmt.Sprint(code))
		}
		if err := s.write(msg); err != nil {
			fmt.Fprintln(os.Stderr, "echo helper: write:", err)
			return
		}
	}
}

func send(t *testing.T, p *Process, msg string) string {
	t.Helper()
	b := binary.LittleEndian.AppendUint32(nil, uint32(len(msg)))
	if _, err := p.Conn.Write(append(b, msg...)); err != nil {
		t.Fatal(err)
	}
	r, err := readFrame(p.Conn, 4096)
	if err != nil {
		select {
		case <-p.Done():
		case <-time.After(time.Second):
		}
		t.Fatalf("%v (%s)", err, exitString(p.ExitState()))
	}
	return string(r)
}

func needWin(t *testing.T) Mode {
	m, why := Available(false)
	if why != "" {
		t.Skip(why)
	}
	return m
}

func spawnEcho(t *testing.T, o SpawnOptions) (*Process, Ready, echoReady) {
	t.Helper()
	if o.Role == "" {
		o.Role = "echo"
	}
	if o.ShmSize == 0 {
		o.ShmSize = 1 << 20
	}
	p, err := Spawn(o)
	if err != nil {
		t.Fatal(err)
	}
	var er echoReady
	r, err := p.WaitReady(10*time.Second, &er)
	if err != nil {
		p.Kill()
		<-p.Done()
		t.Fatal(err)
	}
	return p, r, er
}

func TestSpawnEcho(t *testing.T) {
	m := needWin(t)
	for _, mode := range []Mode{m, ModeLandlockOnly} {
		p, r, er := spawnEcho(t, SpawnOptions{Mode: mode, Arg: "a=b"})
		t.Logf("mode %v: token %s, helper %s, timing %v, env %q", mode, p.Sandbox, r.Sandbox, r.Timing, er.Env)
		if r.PID != p.Pid || er.Arg != "a=b" {
			t.Errorf("ready %+v %+v", r, er)
		}
		for _, w := range []string{"changenotifyonly", "restricted", "lowil", "job", "uilimits", "noextpoints", "imageload", "nofonts"} {
			if !strings.Contains(r.Sandbox, w) {
				t.Errorf("sandbox %q lacks %s", r.Sandbox, w)
			}
		}
		if (mode == ModeFull) != strings.Contains(r.Sandbox, "appcontainer") {
			t.Errorf("mode %v: sandbox %q", mode, r.Sandbox)
		}
		if strings.Contains(er.Env, "USERPROFILE") || strings.Contains(er.Env, "PATH=") {
			t.Errorf("environment leaked: %q", er.Env)
		}
		if got := send(t, p, "hello"); got != "hello" {
			t.Errorf("echo %q", got)
		}
		copy(p.Shm, "from parent")
		if got := send(t, p, "shm"); got != "from parent" {
			t.Errorf("helper read %q from shared memory", got)
		}
		if !bytes.Equal(p.Shm[100:111], []byte("from helper")) {
			t.Errorf("helper write not visible")
		}
		b := binary.LittleEndian.AppendUint32(nil, 5)
		p.Conn.Write(append(b, "crash"...))
	wait:
		select {
		case <-p.Done():
			if c := p.ExitState().ExitCode(); c != 7 {
				t.Errorf("exit %d", c)
			}
		case <-time.After(5 * time.Second):
			t.Error("helper did not exit")
			break wait
		}
		p.Conn.Close()
		p.Unmap()
	}
}

func TestSpawnProbes(t *testing.T) {
	m := needWin(t)
	home := t.TempDir()
	os.WriteFile(filepath.Join(home, "secret.txt"), []byte("x"), 0o600)
	p, r, er := spawnEcho(t, SpawnOptions{Mode: m, Test: &TestOptions{Home: home, BrowserPID: os.Getpid()}})
	defer func() { p.Kill(); <-p.Done(); p.Unmap() }()
	t.Logf("sandbox %s", r.Sandbox)
	for i, v := range er.Probe {
		t.Logf("  %-50s %d", WinProbes[i].Name, v)
	}
	if bad := CheckWinProbes(er.Probe, m != ModeFull); len(bad) != 0 {
		t.Errorf("escape probes: %v", bad)
	}
}

func TestSpawnFailures(t *testing.T) {
	m := needWin(t)
	p, err := Spawn(SpawnOptions{Role: "badpolicy", Mode: m, ShmSize: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	_, err = p.WaitReady(10*time.Second, nil)
	if !errors.Is(err, ErrStartup) || !strings.Contains(err.Error(), "no device") {
		t.Errorf("bad policy: %v", err)
	}
	<-p.Done()
	p.Unmap()
	// Outside the job the helper refuses to run.
	p, err = Spawn(SpawnOptions{Role: "echo", Mode: m, ShmSize: 1 << 20, Test: &TestOptions{NoJob: true}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = p.WaitReady(10*time.Second, nil)
	if !errors.Is(err, ErrStartup) || !strings.Contains(err.Error(), "job") {
		t.Errorf("no job: %v", err)
	}
	<-p.Done()
	p.Unmap()
	// Kill ends the helper and its pipe.
	p, _, _ = spawnEcho(t, SpawnOptions{Mode: m})
	p.Kill()
	select {
	case <-p.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("killed helper did not exit")
	}
	if _, err := io.ReadFull(p.Conn, make([]byte, 1)); err == nil {
		t.Error("read from a dead helper succeeded")
	}
	p.Unmap()
}

func TestParseHandles(t *testing.T) {
	if h, ok := parseHandles("12,16,20"); !ok || h[0] != 12 || h[2] != 20 {
		t.Errorf("parse %v %v", h, ok)
	}
	for _, s := range []string{"", "1,2", "1,2,3,4", "1,1,2", "0,1,2", "01,2,3", "-1,2,3", "a,b,c", "1,2,99999999999"} {
		if _, ok := parseHandles(s); ok {
			t.Errorf("accepted %q", s)
		}
	}
}

func TestJobLayout(t *testing.T) {
	l := jobLimits{flags: 0x2408, activeProcess: 1, processMemory: 1 << 30}
	if got := decodeJobLimits(encodeJobLimits(l)); got != l {
		t.Errorf("round trip %+v", got)
	}
	if winPath("/C:/Users/x/y") != `C:\Users\x\y` || winPath("/tmp") != "/tmp" {
		t.Error("winPath")
	}
}

// TestDLLs (BROWSERGO_DLLS=1) reports which system DLLs load inside the
// helper token variants (user32 needs the window station and desktop).
func TestDLLs(t *testing.T) {
	if os.Getenv("BROWSERGO_DLLS") == "" {
		t.Skip("BROWSERGO_DLLS not set")
	}
	needWin(t)
	for _, v := range []string{"acr", "acrR", "acrd", "rd", "r", "lowil"} {
		p, r, _ := spawnEcho(t, SpawnOptions{Mode: ModeFull, Test: &TestOptions{Token: v}})
		var out []string
		for _, d := range []string{`C:\Windows\System32\mfplat.dll`, `C:\Windows\System32\rtworkq.dll`, `C:\Windows\System32\msvcp_win.dll`, `C:\Windows\System32\mfcore.dll`} {
			out = append(out, "open "+d+"="+send(t, p, "open:"+d))
			out = append(out, "load "+d+"="+send(t, p, "load:"+d))
		}
		for _, d := range []string{"combase.dll", "mfplat.dll", "d3d11.dll", "dxgi.dll", "msmpeg2vdec.dll", "mfh264enc.dll", "gdi32.dll", "ole32.dll", "user32.dll"} {
			out = append(out, d+"="+send(t, p, "load:"+d))
		}
		t.Logf("%s (%s): %s", v, r.Sandbox, strings.Join(out, " "))
		t.Logf("%s: COM/MF/D3D: %s", v, send(t, p, "com"))
		p.Kill()
		<-p.Done()
		p.Unmap()
	}
}

type testGUID struct {
	a    uint32
	b, c uint16
	d    [8]byte
}

// comProbe initialises COM and Media Foundation from combase.dll and
// mfplat.dll (never ole32.dll, which needs user32), creates the
// Microsoft H.264 decoder and encoder MFTs and a D3D11 video device, and
// reports the HRESULTs and whether user32 got loaded.
func comProbe() string {
	combase := syscall.NewLazyDLL("combase.dll")
	mfplat := syscall.NewLazyDLL("mfplat.dll")
	d3d11 := syscall.NewLazyDLL("d3d11.dll")
	var out []string
	call := func(name string, p *syscall.LazyProc, a ...uintptr) uintptr {
		if err := p.Find(); err != nil {
			out = append(out, name+"=load:"+fmt.Sprint(errCode(err.(*syscall.DLLError).Err)))
			return 1
		}
		r, _, _ := p.Call(a...)
		out = append(out, fmt.Sprintf("%s=%#x", name, uint32(r)))
		return r
	}
	call("CoInitializeEx", combase.NewProc("CoInitializeEx"), 0, 0)
	call("MFStartup", mfplat.NewProc("MFStartup"), 0x20070, 1)
	iid := testGUID{0xbf94c121, 0x5b05, 0x4e6f, [8]byte{0x80, 0x00, 0xba, 0x59, 0x89, 0x61, 0x41, 0x4d}}
	for _, c := range []struct {
		name string
		g    testGUID
	}{{"H264Dec", testGUID{0x62CE7E72, 0x4C71, 0x4d20, [8]byte{0xB1, 0x5D, 0x45, 0x28, 0x31, 0xA8, 0x7D, 0x9D}}},
		{"H264Enc", testGUID{0x6CA50344, 0x051A, 0x4DED, [8]byte{0x97, 0x79, 0xA4, 0x33, 0x05, 0x16, 0x5E, 0x35}}}} {
		var obj uintptr
		call(c.name, combase.NewProc("CoCreateInstance"), uintptr(unsafe.Pointer(&c.g)), 0, 1, uintptr(unsafe.Pointer(&iid)), uintptr(unsafe.Pointer(&obj)))
	}
	var dev, ctx uintptr
	var lvl uint32
	call("D3D11CreateDevice", d3d11.NewProc("D3D11CreateDevice"), 0, 1, 0, 0x800, 0, 0, 7,
		uintptr(unsafe.Pointer(&dev)), uintptr(unsafe.Pointer(&lvl)), uintptr(unsafe.Pointer(&ctx)))
	h, _ := syscall.UTF16PtrFromString("user32.dll")
	m, _, _ := modkernel32.NewProc("GetModuleHandleW").Call(uintptr(unsafe.Pointer(h)))
	out = append(out, fmt.Sprintf("user32loaded=%v", m != 0))
	return strings.Join(out, " ")
}
