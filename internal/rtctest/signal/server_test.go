package signal

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/websocket"
)

func dial(t *testing.T, srv *httptest.Server, room, peer string) (*websocket.Conn, error) {
	t.Helper()
	u := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws?room=" + room + "&peer=" + peer
	return websocket.Dial(u, "", srv.URL)
}

func recv(t *testing.T, c *websocket.Conn) wireMsg {
	t.Helper()
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	var raw []byte
	if err := websocket.Message.Receive(c, &raw); err != nil {
		t.Fatalf("receive: %v", err)
	}
	var m wireMsg
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("bad json %q: %v", raw, err)
	}
	return m
}

func newServer(t *testing.T, cfg Config) (*Server, *httptest.Server) {
	s := New(cfg)
	hs := httptest.NewServer(s.Handler())
	t.Cleanup(hs.Close)
	return s, hs
}

func TestRelay(t *testing.T) {
	s, hs := newServer(t, Config{})
	a, err := dial(t, hs, "r1", "alice")
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if m := recv(t, a); m.Type != "peers" || m.Self != "alice" || string(m.Data) != "[]" {
		t.Fatalf("alice greeting %+v", m)
	}
	b, err := dial(t, hs, "r1", "bob")
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if m := recv(t, b); m.Type != "peers" || string(m.Data) != `["alice"]` {
		t.Fatalf("bob greeting %+v data %s", m, m.Data)
	}
	if m := recv(t, a); m.Type != "join" || m.From != "bob" {
		t.Fatalf("join notice %+v", m)
	}
	// Directed message with a spoofed from: the server overrides it.
	websocket.Message.Send(a, `{"to":"bob","from":"mallory","type":"description","data":{"type":"offer","sdp":"v=0"}}`)
	m := recv(t, b)
	if m.Type != "description" || m.From != "alice" || !strings.Contains(string(m.Data), `"offer"`) {
		t.Fatalf("relayed %+v", m)
	}
	// Broadcast.
	websocket.Message.Send(b, `{"type":"candidate","data":null}`)
	if m := recv(t, a); m.Type != "candidate" || m.From != "bob" {
		t.Fatalf("broadcast %+v", m)
	}
	// Garbage gets an error, the connection survives.
	websocket.Message.Send(b, `{{{`)
	if m := recv(t, b); m.Type != "error" {
		t.Fatalf("garbage reply %+v", m)
	}
	websocket.Message.Send(b, `{"to":"nobody","type":"x"}`)
	if m := recv(t, b); m.Type != "error" {
		t.Fatalf("unknown peer reply %+v", m)
	}
	// Duplicate peer id refused.
	if _, err := dial(t, hs, "r1", "bob"); err == nil {
		t.Fatal("duplicate peer accepted")
	}
	b.Close()
	if m := recv(t, a); m.Type != "leave" || m.From != "bob" {
		t.Fatalf("leave notice %+v", m)
	}
	a.Close()
	waitRooms(t, s, 0)
}

func waitRooms(t *testing.T, s *Server, want int) {
	t.Helper()
	for i := 0; i < 500; i++ {
		if r, _ := s.Rooms(); r == want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	r, p := s.Rooms()
	t.Fatalf("rooms=%d peers=%d, want %d rooms", r, p, want)
}

func TestCaps(t *testing.T) {
	_, hs := newServer(t, Config{Limits: Limits{MaxPeersPerRoom: 2, MaxRooms: 2}})
	var conns []*websocket.Conn
	defer func() {
		for _, c := range conns {
			c.Close()
		}
	}()
	for _, p := range []string{"a", "b"} {
		c, err := dial(t, hs, "x", p)
		if err != nil {
			t.Fatal(err)
		}
		conns = append(conns, c)
	}
	if _, err := dial(t, hs, "x", "c"); err == nil {
		t.Fatal("third peer accepted in a 2-peer room")
	}
	c, err := dial(t, hs, "y", "a")
	if err != nil {
		t.Fatal(err)
	}
	conns = append(conns, c)
	if _, err := dial(t, hs, "z", "a"); err == nil {
		t.Fatal("third room accepted")
	}
	for _, bad := range []string{"room=a/b&peer=x", "room=&peer=x", "room=r&peer=" + strings.Repeat("p", 65)} {
		r, err := http.Get(hs.URL + "/ws?" + bad)
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		if r.StatusCode != http.StatusBadRequest {
			t.Fatalf("%s: status %d", bad, r.StatusCode)
		}
	}
}

func TestOversizedMessage(t *testing.T) {
	s, hs := newServer(t, Config{Limits: Limits{MaxMessageBytes: 1024}})
	a, err := dial(t, hs, "big", "a")
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	recv(t, a)
	b, err := dial(t, hs, "big", "b")
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	recv(t, b)
	recv(t, a) // join
	websocket.Message.Send(a, `{"type":"x","data":"`+strings.Repeat("A", 4096)+`"}`)
	// a is disconnected; b sees it leave and never gets the message.
	if m := recv(t, b); m.Type != "leave" || m.From != "a" {
		t.Fatalf("got %+v, want leave of a", m)
	}
	b.Close()
	waitRooms(t, s, 0)
}

func TestPagesAndReport(t *testing.T) {
	_, hs := newServer(t, Config{})
	for _, p := range []string{"/", "/loopback.html", "/call.html", "/capture.html", "/common.js"} {
		r, err := http.Get(hs.URL + p)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(r.Body)
		r.Body.Close()
		if r.StatusCode != 200 || len(b) < 50 {
			t.Fatalf("%s: %d, %d bytes", p, r.StatusCode, len(b))
		}
	}
	r, _ := http.Get(hs.URL + "/corpus")
	r.Body.Close()
	if r.StatusCode != http.StatusNotFound {
		t.Fatalf("corpus without dir: %d", r.StatusCode)
	}
	post := func(q, body string) int {
		r, err := http.Post(hs.URL+"/report?"+q, "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		return r.StatusCode
	}
	if c := post("room=r&peer=p", `{"ok":1}`); c != http.StatusNoContent {
		t.Fatalf("post report: %d", c)
	}
	if c := post("room=r&peer=p", `not json`); c != http.StatusBadRequest {
		t.Fatalf("bad json: %d", c)
	}
	if c := post("room=r&peer=q", `"`+strings.Repeat("x", 300<<10)+`"`); c != http.StatusRequestEntityTooLarge {
		t.Fatalf("big report: %d", c)
	}
	r, _ = http.Get(hs.URL + "/report?room=r")
	b, _ := io.ReadAll(r.Body)
	r.Body.Close()
	if string(b) != `{"p":{"ok":1}}` {
		t.Fatalf("reports %s", b)
	}
}

func TestCorpusUpload(t *testing.T) {
	dir := t.TempDir()
	_, hs := newServer(t, Config{CorpusDir: dir})
	sdp := "v=0\r\nc=IN IP4 10.1.2.3\r\na=candidate:1 1 udp 2122260223 10.1.2.3 5000 typ host\r\n"
	r, err := http.Post(hs.URL+"/corpus?name=chromium-1-x-offer", "text/plain", strings.NewReader(sdp))
	if err != nil {
		t.Fatal(err)
	}
	r.Body.Close()
	if r.StatusCode != http.StatusNoContent {
		t.Fatalf("status %d", r.StatusCode)
	}
	got, err := os.ReadFile(filepath.Join(dir, "chromium-1-x-offer.sdp"))
	if err != nil {
		t.Fatal(err)
	}
	want := "v=0\r\nc=IN IP4 192.0.2.1\r\na=candidate:1 1 udp 2122260223 192.0.2.1 5000 typ host\r\n"
	if string(got) != want {
		t.Fatalf("got %q", got)
	}
	for _, bad := range []string{"../x", "A", "a.b", ""} {
		r, _ := http.Post(hs.URL+"/corpus?name="+bad, "text/plain", strings.NewReader("v=0"))
		r.Body.Close()
		if r.StatusCode != http.StatusBadRequest {
			t.Fatalf("name %q: %d", bad, r.StatusCode)
		}
	}
}

func TestScrubSDP(t *testing.T) {
	in := "v=0\r\no=- 1 2 IN IP4 127.0.0.1\r\nc=IN IP4 0.0.0.0\r\na=rtcp:9 IN IP4 0.0.0.0\r\n" +
		"a=candidate:1 1 udp 1 172.16.5.4 4000 typ host\r\n" +
		"a=candidate:2 1 udp 1 203.0.113.9 4001 typ srflx raddr 172.16.5.4 rport 4000\r\n" +
		"a=candidate:3 1 udp 1 fe80::1 4002 typ host\r\n" +
		"a=candidate:4 1 udp 1 3c1e6f2a-0b7e-4b6f-9a51-1df4f1f1d3a2.local 4003 typ host\r\n" +
		"a=candidate:5 1 udp 1 172.16.5.5 4004 typ host\n"
	want := "v=0\r\no=- 1 2 IN IP4 127.0.0.1\r\nc=IN IP4 0.0.0.0\r\na=rtcp:9 IN IP4 0.0.0.0\r\n" +
		"a=candidate:1 1 udp 1 192.0.2.1 4000 typ host\r\n" +
		"a=candidate:2 1 udp 1 203.0.113.9 4001 typ srflx raddr 192.0.2.1 rport 4000\r\n" +
		"a=candidate:3 1 udp 1 2001:db8::1 4002 typ host\r\n" +
		"a=candidate:4 1 udp 1 3c1e6f2a-0b7e-4b6f-9a51-1df4f1f1d3a2.local 4003 typ host\r\n" +
		"a=candidate:5 1 udp 1 192.0.2.2 4004 typ host\n"
	if got := ScrubSDP(in); got != want {
		t.Fatalf("got\n%q\nwant\n%q", got, want)
	}
}

var ipv4RE = regexp.MustCompile(`\b\d{1,3}\.\d{1,3}\.\d{1,3}\.\d{1,3}\b`)

// TestCorpusScrubbed guards testdata/rtc/sdp: CRLF-terminated SDP starting
// with v=0, and no address outside the documentation ranges except the
// unspecified address and the o= line's 127.0.0.1.
func TestCorpusScrubbed(t *testing.T) {
	files, _ := filepath.Glob("../../../testdata/rtc/sdp/*.sdp")
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		s := string(b)
		if !strings.HasPrefix(s, "v=0\r\n") || !strings.HasSuffix(s, "\r\n") {
			t.Errorf("%s: not CRLF SDP", f)
		}
		for _, ln := range strings.Split(s, "\r\n") {
			if strings.HasPrefix(ln, "o=") {
				continue
			}
			for _, tok := range strings.Fields(ln) {
				a, err := netip.ParseAddr(tok)
				if err != nil {
					if ipv4RE.MatchString(tok) && !strings.HasPrefix(ln, "a=") {
						t.Errorf("%s: suspicious token %q", f, tok)
					}
					continue
				}
				if !a.IsUnspecified() && !IsDocAddr(a) {
					t.Errorf("%s: unscrubbed address %s in %q", f, a, ln)
				}
			}
		}
	}
}
