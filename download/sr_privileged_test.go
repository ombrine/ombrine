package download

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

type srRoundTripFunc func(*http.Request) (*http.Response, error)

func (f srRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// chunkReader yields one chunk per Read so FetchStream's readPrefix(3)
// receives only the first chunk before prepareTarget runs.
type chunkReader struct {
	chunks [][]byte
}

func (r *chunkReader) Read(p []byte) (int, error) {
	if len(r.chunks) == 0 {
		return 0, io.EOF
	}
	c := r.chunks[0]
	n := copy(p, c)
	if n < len(c) {
		r.chunks[0] = c[n:]
	} else {
		r.chunks = r.chunks[1:]
	}
	return n, nil
}

// TestSRPrivilegedWarnInsecureDoesNotHideDangerous verifies that an insecure
// download of a dangerous executable keeps WarnDangerous (not downgraded to
// WarnInsecure), and that streamed insecure downloads still sniff magic bytes.
func TestSRPrivilegedWarnInsecureDoesNotHideDangerous(t *testing.T) {
	dir := t.TempDir()
	m, _ := newTestManager(t, dir, nil)
	m.cfg.Loader.Client = &http.Client{Transport: srRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		hdr := http.Header{"Content-Type": []string{"application/octet-stream"}}
		var body io.Reader
		switch r.URL.Path {
		case "/tool.exe":
			body = bytes.NewReader([]byte("MZ\x90\x00hello"))
		case "/bin.dat":
			body = bytes.NewReader([]byte("\x7fELF\x02\x01\x01\x00payload"))
		case "/streamed.dat":
			// text/html with known charset only buffers 3 bytes in FetchStream;
			// yielding 3 bytes in the first chunk leaves the 4th ELF magic byte
			// unseen until job.complete() sniffs the completed temp file.
			hdr = http.Header{
				"Content-Type":        []string{"text/html; charset=utf-8"},
				"Content-Disposition": []string{`attachment; filename="bin.dat"`},
			}
			body = &chunkReader{chunks: [][]byte{
				[]byte("\x7fEL"),
				[]byte("F\x02\x01\x01\x00payload"),
			}}
		}
		return &http.Response{
			StatusCode: 200,
			Header:     hdr,
			Body:       io.NopCloser(body),
			Request:    r,
		}, nil
	})}
	httpsPage := mustParse(t, "https://secure.example/page")

	// Dangerous extension over non-loopback HTTP from an HTTPS initiator.
	if err := m.Start(Request{URL: mustParse(t, "http://evil.example/tool.exe"), Initiator: httpsPage, UserInitiated: true}); err != nil {
		t.Fatal(err)
	}
	it := waitItem(t, m, lastID(m), func(x Item) bool { return x.State == StateWarning || x.State == StateComplete })
	if it.Warning != WarnDangerous {
		t.Fatalf("insecure executable download warning = %v, want WarnDangerous", it.Warning)
	}
	_ = m.Discard(it.ID)

	// ELF magic with benign extension over non-loopback HTTP from an HTTPS initiator.
	if err := m.Start(Request{URL: mustParse(t, "http://evil.example/bin.dat"), Initiator: httpsPage, UserInitiated: true}); err != nil {
		t.Fatal(err)
	}
	it2 := waitItem(t, m, lastID(m), func(x Item) bool { return x.State == StateWarning || x.State == StateComplete })
	if it2.Warning != WarnDangerous {
		t.Fatalf("insecure ELF download warning = %v, want WarnDangerous", it2.Warning)
	}
	_ = m.Discard(it2.ID)

	// Streamed insecure download whose ELF magic bytes arrive after prepareTarget
	// must be upgraded to WarnDangerous (and marked Executable) by job.complete().
	if err := m.Start(Request{URL: mustParse(t, "http://evil.example/streamed.dat"), Initiator: httpsPage, UserInitiated: true}); err != nil {
		t.Fatal(err)
	}
	it3 := waitItem(t, m, lastID(m), func(x Item) bool { return x.State == StateWarning || x.State == StateComplete })
	if it3.Warning != WarnDangerous {
		t.Fatalf("streamed insecure ELF download warning = %v, want WarnDangerous", it3.Warning)
	}
	if !it3.Executable {
		t.Fatalf("streamed insecure ELF download Executable = false, want true")
	}
	_ = m.Discard(it3.ID)
}

// TestSRPrivilegedExecutableMagicCommentsAndWhitespace verifies that leading
// comments or >64 bytes of whitespace cannot bypass desktop/flatpak magic
// detection, and that 64-bit Mach-O fat binaries and macro/cert extensions are caught.
func TestSRPrivilegedExecutableMagicCommentsAndWhitespace(t *testing.T) {
	cases := []struct {
		name string
		head []byte
	}{
		{"report.data", []byte("# harmless comment\n[Desktop Entry]\nType=Application\nExec=sh\n")},
		{"report.data", []byte(strings.Repeat(" ", 80) + "[Desktop Entry]\nType=Application\n")},
		{"report.data", []byte("# c1\n# c2\n[Flatpak Ref]\nName=x\n")},
		{"report.data", []byte("\xca\xfe\xba\xbf\x00\x00\x00\x01")},
		{"report.data", []byte("\xbf\xba\xfe\xca\x00\x00\x00\x01")},
	}
	for _, tc := range cases {
		if !executableMagic(tc.name, tc.head) {
			t.Errorf("executableMagic(%q, %q) = false, want true", tc.name, string(tc.head[:min(32, len(tc.head))]))
		}
	}
	for _, fn := range []string{"book.xlsb", "cert.pfx", "cert.p12", "macro.vsdm", "script.cdxml"} {
		if !IsExecutable(fn) {
			t.Errorf("IsExecutable(%q) = false, want true", fn)
		}
	}
}

// TestSRPrivilegedMarkFromWebBeforeComplete verifies that MarkFromWeb runs
// before the download transitions to StateComplete.
func TestSRPrivilegedMarkFromWebBeforeComplete(t *testing.T) {
	srv := httptest.NewServer(&fileServer{data: payload(256)})
	defer srv.Close()

	var mu sync.Mutex
	markedBeforeComplete := false
	dir := t.TempDir()
	var m *Manager
	m, _ = newTestManager(t, dir, func(c *Config) {
		c.MarkFromWeb = func(path, src, ref string) error {
			mu.Lock()
			defer mu.Unlock()
			if m != nil {
				for _, it := range m.List() {
					if it.State != StateComplete {
						markedBeforeComplete = true
					}
				}
			}
			return nil
		}
	})
	if err := m.Start(Request{URL: mustParse(t, srv.URL+"/file.txt"), UserInitiated: true}); err != nil {
		t.Fatal(err)
	}
	it := waitItem(t, m, lastID(m), finished)
	if it.State != StateComplete {
		t.Fatalf("state = %v", it.State)
	}
	mu.Lock()
	ok := markedBeforeComplete
	mu.Unlock()
	if !ok {
		t.Fatal("MarkFromWeb was not called before download reached StateComplete")
	}
}

// TestSRPrivilegedUnsafeDirPrefixes verifies that Windows device, extended,
// UNC, and mixed-slash path prefixes are rejected before filepath.Rel runs.
func TestSRPrivilegedUnsafeDirPrefixes(t *testing.T) {
	for _, bad := range []string{
		`\\?\C:\Users\alice\AppData\Roaming\ombrine`,
		`\\.\C:\Users\alice\Downloads`,
		`\??\C:\Users\alice\Downloads`,
		`\\attacker.example\share`,
		`//attacker.example/share`,
		`\/attacker.example\share`,
		`/\attacker.example/share`,
		`\/?\C:\Users\alice\Downloads`,
		`/\?\C:\Users\alice\Downloads`,
		`/??/C:/Users/alice/Downloads`,
		`\??/C:/Users/alice/Downloads`,
		`/??\C:\Users\alice\Downloads`,
	} {
		if !unsafeDirPrefix(bad) {
			t.Errorf("unsafeDirPrefix(%q) = false, want true", bad)
		}
		if err := CheckDir(bad, `/tmp/profile`); err == nil {
			t.Errorf("CheckDir(%q) = nil, want error", bad)
		}
	}
}
