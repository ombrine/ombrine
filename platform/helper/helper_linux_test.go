//go:build linux && !android && !nogpu

package helper

import (
	"bytes"
	"encoding/binary"
	"errors"
	"os"
	"os/user"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The test binary is /proc/self/exe for Spawn: TestMain dispatches the
// helper roles registered below like cmd/browser does, so these tests run
// the real re-exec, namespaces, Landlock and seccomp.
func init() {
	Register("echo", RoleSpec{Policy: echoPolicy, Main: echoMain})
	Register("badpolicy", RoleSpec{
		Policy: func(*Flags) (*Policy, error) { return nil, errors.New("no device") },
		Main:   echoMain,
	})
}

func TestMain(m *testing.M) {
	RunIfHelper()
	os.Exit(m.Run())
}

func echoPolicy(f *Flags) (*Policy, error) {
	return &Policy{Env: []string{"ECHO_ARG=" + f.Arg, "BROWSER_HELPER_S1=forged"}, Seccomp: []string{"mknodat"}}, nil
}

type echoReady struct {
	Arg string `json:"arg"`
	Env string `json:"env"`
}

// echoMain answers "probe" with the escape probes, "shm" by writing into
// the shared memory, "crash" by crashing, and echoes anything else.
func echoMain(s *Stage2) {
	s.Mark("echo_init")
	if err := s.LockDown(); err != nil {
		s.Fail(err)
	}
	if err := s.Ready(echoReady{Arg: s.Flags.Arg, Env: strings.Join(os.Environ(), " ")}); err != nil {
		os.Exit(9)
	}
	buf := make([]byte, 4096)
	for {
		n, err := syscall.Read(s.Sock, buf)
		if err == syscall.EINTR {
			continue
		}
		if err != nil || n == 0 {
			return
		}
		var out []byte
		switch msg := string(buf[:n]); msg {
		case "probe":
			for _, r := range s.Probes() {
				out = binary.LittleEndian.AppendUint32(out, r)
			}
		case "shm":
			copy(s.Shm[len(s.Shm)-5:], "hello")
			out = []byte("ok")
		case "crash":
			var p *int
			*p = 1
		default:
			out = buf[:n]
		}
		if _, err := syscall.Write(s.Sock, out); err != nil {
			return
		}
	}
}

func need(t *testing.T, m Mode) {
	t.Helper()
	mode, why := Available(m == ModeLandlockOnly)
	if why != "" {
		t.Skip(why)
	}
	if m == ModeLandlockOnly && LandlockABIVersion() < MinLandlockABI(ModeLandlockOnly) {
		t.Skip("Landlock ABI too old for the reduced sandbox")
	}
	if m == ModeFull && mode != ModeFull {
		t.Skip("user namespaces unavailable")
	}
}

func devnullW(t *testing.T) *os.File {
	if os.Getenv("HELPER_TEST_STDERR") == "1" {
		return nil
	}
	f, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return f
}

func spawn(t *testing.T, o SpawnOptions) *Process {
	t.Helper()
	if o.Stderr == nil {
		o.Stderr = devnullW(t)
	}
	if o.ShmSize == 0 {
		o.ShmSize = 1 << 16
	}
	p, err := Spawn(o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		p.Kill()
		<-p.Done()
		p.Conn.Close()
		p.Unmap()
	})
	return p
}

func roundTrip(t *testing.T, p *Process, msg string) []byte {
	t.Helper()
	if _, err := p.Conn.Write([]byte(msg)); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 4096)
	p.Conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	n, err := p.Conn.Read(buf)
	if err != nil {
		t.Fatalf("%s: %v (%s)", msg, err, exitString(p.ExitState()))
	}
	return buf[:n]
}

func TestSpawnEcho(t *testing.T) {
	for _, m := range []Mode{ModeFull, ModeLandlockOnly} {
		t.Run(m.String(), func(t *testing.T) {
			need(t, m)
			home, _ := os.UserHomeDir()
			t0 := time.Now()
			p := spawn(t, SpawnOptions{Role: "echo", Mode: m, Arg: "x=1,y.z", Test: &TestOptions{Home: home, BrowserPID: os.Getpid()}})
			var er echoReady
			r, err := p.WaitReady(10*time.Second, &er)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("ready after %v: sandbox %s, timing %v", time.Since(t0), r.Sandbox, r.Timing)
			want := []string{"landlock", "nnp", "nocaps", "seccomp"}
			if m == ModeFull {
				want = append(want, "userns", "mountns", "pidns", "netns", "ipcns", "utsns")
				if r.PID != 1 {
					t.Errorf("PID in the namespace = %d", r.PID)
				}
			}
			for _, w := range want {
				if !strings.Contains(r.Sandbox, w) {
					t.Errorf("sandbox %q lacks %s", r.Sandbox, w)
				}
			}
			if r.Timing["echo_init"] == 0 || r.Timing["s1_start"] == 0 || r.Timing["s1_policy"] == 0 || r.Timing["seccomp"] == 0 {
				t.Errorf("timing %v", r.Timing)
			}
			if er.Arg != "x=1,y.z" {
				t.Errorf("arg %q", er.Arg)
			}
			// The environment is exactly the policy's plus this package's.
			for _, kv := range strings.Fields(er.Env) {
				k, _, _ := strings.Cut(kv, "=")
				switch k {
				case "ECHO_ARG", "BROWSER_HELPER_S1", "BROWSER_HELPER_T1", "BROWSER_HELPER_SECCOMP":
				default:
					t.Errorf("unexpected environment variable %s", kv)
				}
			}
			if strings.Contains(er.Env, "forged") {
				t.Error("policy overrode the package's variables")
			}
			if got := roundTrip(t, p, "ping"); string(got) != "ping" {
				t.Errorf("echo %q", got)
			}
			if got := roundTrip(t, p, "shm"); string(got) != "ok" || !bytes.Equal(p.Shm[len(p.Shm)-5:], []byte("hello")) {
				t.Errorf("shared memory: %q %q", got, p.Shm[len(p.Shm)-5:])
			}
			res := roundTrip(t, p, "probe")
			var got []uint32
			for i := 0; i+4 <= len(res); i += 4 {
				got = append(got, binary.LittleEndian.Uint32(res[i:]))
			}
			if bad := CheckProbes(got); len(bad) != 0 {
				t.Errorf("sandbox escapes: %v", bad)
			}
			p.Conn.Close()
			select {
			case <-p.Done():
				if st := p.ExitState(); !st.Success() {
					t.Errorf("helper exit after EOF: %v", st)
				}
			case <-time.After(5 * time.Second):
				t.Error("helper did not exit after EOF")
			}
		})
	}
}

func TestSpawnCrashAndKill(t *testing.T) {
	need(t, ModeFull)
	p := spawn(t, SpawnOptions{Role: "echo"})
	if _, err := p.WaitReady(10*time.Second, nil); err != nil {
		t.Fatal(err)
	}
	p.Conn.Write([]byte("crash"))
	select {
	case <-p.Done():
		if p.ExitState().Success() {
			t.Error("crash exited with status 0")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("crashed helper not reaped")
	}
	q := spawn(t, SpawnOptions{Role: "echo"})
	if _, err := q.WaitReady(10*time.Second, nil); err != nil {
		t.Fatal(err)
	}
	t0 := time.Now()
	q.Kill()
	<-q.Done()
	t.Logf("kill -9 reaped in %v", time.Since(t0))
}

func TestForbiddenAfterLockDown(t *testing.T) {
	need(t, ModeFull)
	for _, call := range []string{"exec", "unshare", "ptrace"} {
		t.Run(call, func(t *testing.T) {
			p := spawn(t, SpawnOptions{Role: "echo", Test: &TestOptions{Forbid: call}})
			p.WaitReady(10*time.Second, nil)
			select {
			case <-p.Done():
			case <-time.After(5 * time.Second):
				t.Fatal("helper survived")
			}
			ws, ok := p.ExitState().Sys().(syscall.WaitStatus)
			if !ok || !ws.Signaled() || ws.Signal() != syscall.SIGSYS {
				t.Errorf("%s: exit %v, want SIGSYS", call, p.ExitState())
			}
		})
	}
}

func TestStartupFailures(t *testing.T) {
	need(t, ModeFull)
	p := spawn(t, SpawnOptions{Role: "badpolicy"})
	if _, err := p.WaitReady(10*time.Second, nil); !errors.Is(err, ErrStartup) || !strings.Contains(err.Error(), "no device") {
		t.Errorf("policy failure: %v", err)
	}
	q := spawn(t, SpawnOptions{Role: "nosuchrole"})
	if _, err := q.WaitReady(10*time.Second, nil); err == nil || errors.Is(err, ErrStartup) {
		t.Errorf("unknown role: %v", err)
	}
	<-q.Done()
	if ws, _ := q.ExitState().Sys().(syscall.WaitStatus); ws.ExitStatus() != 2 {
		t.Errorf("unknown role exit %v, want 2", q.ExitState())
	}
	for _, o := range []SpawnOptions{{Role: "Echo"}, {Role: "echo", ShmSize: 100}, {Role: "echo", ShmSize: 2 << 30}, {Role: "echo", Arg: "a b"}} {
		if o.ShmSize == 0 {
			o.ShmSize = 4096
		}
		if _, err := Spawn(o); err == nil {
			t.Errorf("Spawn(%+v) accepted", o)
		}
	}
}

// TestMarkerWithoutDescriptors: a process started with the helper marker
// but not by Spawn exits with status 2 and never runs as the browser.
func TestMarkerWithoutDescriptors(t *testing.T) {
	f := Flags{Role: "echo", Stage: 1, Mode: ModeFull, Shm: 4096}
	devnull, _ := os.Open(os.DevNull)
	defer devnull.Close()
	for _, files := range [][]*os.File{
		{devnull, devnull, devnull},
		{devnull, devnull, devnull, devnull, devnull},
	} {
		p, err := os.StartProcess("/proc/self/exe", append([]string{"x", Marker}, f.Args()...),
			&os.ProcAttr{Env: []string{}, Files: files})
		if err != nil {
			t.Fatal(err)
		}
		st, _ := p.Wait()
		if st.ExitCode() != 2 {
			t.Errorf("exit %v, want 2", st)
		}
	}
	if Role() != "" || IsInvocation() {
		t.Error("the test process thinks it is a helper")
	}
	if u, err := user.Current(); err == nil && u.Uid == "0" {
		t.Log("running as root: user namespace results are not representative")
	}
}
