package netload

import (
	"bufio"
	"context"
	"errors"
	"net"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"browser/internal/fuzzcheck"
)

// rawWSHandshakeCapture starts a raw TCP server that captures the exact
// wire header lines in order and replies with a 101 Switching Protocols
// response carrying respHeaders.
func rawWSHandshakeCapture(t *testing.T, respHeaders ...string) (wsAddr string, gotLines <-chan []string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	ch := make(chan []string, 4)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				c.SetDeadline(time.Now().Add(5 * time.Second))
				br := bufio.NewReader(c)
				var lines []string
				var key string
				for {
					line, err := br.ReadString('\n')
					if err != nil {
						return
					}
					line = strings.TrimRight(line, "\r\n")
					if line == "" {
						break
					}
					lines = append(lines, line)
					if k, v, ok := strings.Cut(line, ":"); ok && strings.EqualFold(strings.TrimSpace(k), "Sec-WebSocket-Key") {
						key = strings.TrimSpace(v)
					}
				}
				ch <- lines
				var resp strings.Builder
				resp.WriteString("HTTP/1.1 101 Switching Protocols\r\n")
				resp.WriteString("Upgrade: websocket\r\n")
				resp.WriteString("Connection: Upgrade\r\n")
				resp.WriteString("Sec-WebSocket-Accept: " + WebSocketAccept(key) + "\r\n")
				for _, h := range respHeaders {
					resp.WriteString(h + "\r\n")
				}
				resp.WriteString("\r\n")
				c.Write([]byte(resp.String()))
				time.Sleep(100 * time.Millisecond)
			}(c)
		}
	}()
	return ln.Addr().String(), ch
}

// Chrome identities send Chrome 156's exact header set and wire order.
func TestDialWebSocketChromeHeaderOrder(t *testing.T) {
	addr, ch := rawWSHandshakeCapture(t,
		"Sec-WebSocket-Protocol: chat",
		"Sec-WebSocket-Extensions: permessage-deflate; client_max_window_bits=15",
	)
	u := mustURL(t, "ws://"+addr+"/ws?a=1")
	page := mustURL(t, "http://"+addr+"/page")

	chromeID, _ := ParseUAIdentity("chrome-windows")
	edgeID, _ := ParseUAIdentity("edge-macos")
	for _, tc := range []struct {
		name string
		ua   string
	}{
		{"chrome-windows", chromeID.Resolve(false).UA},
		{"edge-macos", edgeID.Resolve(false).UA},
		{"custom-chrome", "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/156.0.0.0 Safari/537.36"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := NewLoader()
			l.AcceptLanguage = "fr-FR,fr;q=0.9,en-US;q=0.8,en;q=0.7"
			l.Jar.SetCookies(page, []*http.Cookie{{Name: "sid", Value: "42", Path: "/"}})
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			wc, err := l.DialWebSocket(ctx, WebSocketRequest{
				URL:       u,
				Initiator: page,
				Origin:    "http://" + addr,
				Protocols: []string{"chat", "superchat"},
				UserAgent: tc.ua,
			})
			if err != nil {
				t.Fatal(err)
			}
			wc.Conn.Close()
			if wc.Extensions != "permessage-deflate; client_max_window_bits=15" || !wc.Deflate.Enabled || wc.Deflate.ClientMaxWindowBits != 15 {
				t.Errorf("negotiated ext=%q deflate=%+v", wc.Extensions, wc.Deflate)
			}

			lines := <-ch
			if len(lines) < 2 {
				t.Fatalf("too few lines: %v", lines)
			}
			if lines[0] != "GET /ws?a=1 HTTP/1.1" {
				t.Errorf("request line = %q", lines[0])
			}
			var gotNames []string
			vals := map[string]string{}
			for _, ln := range lines[1:] {
				k, v, ok := strings.Cut(ln, ": ")
				if !ok {
					t.Fatalf("bad header line %q", ln)
				}
				gotNames = append(gotNames, k)
				vals[k] = v
			}
			wantOrder := []string{
				"Host",
				"Connection",
				"Pragma",
				"Cache-Control",
				"User-Agent",
				"Upgrade",
				"Origin",
				"Sec-WebSocket-Version",
				"Accept-Encoding",
				"Accept-Language",
				"Cookie",
				"Sec-WebSocket-Key",
				"Sec-WebSocket-Extensions",
				"Sec-WebSocket-Protocol",
			}
			if !slices.Equal(gotNames, wantOrder) {
				t.Errorf("header order:\n got  %v\n want %v", gotNames, wantOrder)
			}
			if vals["Pragma"] != "no-cache" || vals["Cache-Control"] != "no-cache" {
				t.Errorf("cache headers: Pragma=%q Cache-Control=%q", vals["Pragma"], vals["Cache-Control"])
			}
			if vals["Accept-Encoding"] != "gzip, deflate, br, zstd" {
				t.Errorf("Accept-Encoding = %q", vals["Accept-Encoding"])
			}
			if vals["Accept-Language"] != "fr-FR,fr;q=0.9,en-US;q=0.8,en;q=0.7" {
				t.Errorf("Accept-Language = %q", vals["Accept-Language"])
			}
			if vals["Sec-WebSocket-Extensions"] != "permessage-deflate; client_max_window_bits" {
				t.Errorf("Sec-WebSocket-Extensions = %q", vals["Sec-WebSocket-Extensions"])
			}
			if vals["Cookie"] != "sid=42" {
				t.Errorf("Cookie = %q", vals["Cookie"])
			}
		})
	}
}

// Non-Chrome identities do not send Chrome's Pragma/Cache-Control header set.
func TestDialWebSocketNonChromeIdentity(t *testing.T) {
	addr, ch := rawWSHandshakeCapture(t)
	u := mustURL(t, "ws://"+addr+"/ws")
	page := mustURL(t, "http://"+addr+"/")
	ffID, _ := ParseUAIdentity("firefox-linux")
	curlID, _ := ParseUAIdentity("curl")
	for _, tc := range []struct {
		name string
		ua   string
	}{
		{"default-auto", ""}, // the default identity is Firefox
		{"firefox", ffID.Resolve(false).UA},
		{"curl", curlID.Resolve(false).UA},
		{"custom", "CustomClient/1.0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := NewLoader()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			wc, err := l.DialWebSocket(ctx, WebSocketRequest{
				URL:       u,
				Initiator: page,
				Origin:    "http://" + addr,
				UserAgent: tc.ua,
			})
			if err != nil {
				t.Fatal(err)
			}
			wc.Conn.Close()
			lines := <-ch
			joined := strings.Join(lines, "\n")
			if strings.Contains(joined, "Pragma:") || strings.Contains(joined, "Cache-Control:") {
				t.Errorf("%s should not send Chrome Pragma/Cache-Control:\n%s", tc.name, joined)
			}
		})
	}
}

// DisableCompression omits Sec-WebSocket-Extensions and rejects an
// unsolicited permessage-deflate response.
func TestDialWebSocketDisableCompression(t *testing.T) {
	addr, ch := rawWSHandshakeCapture(t, "Sec-WebSocket-Extensions: permessage-deflate")
	u := mustURL(t, "ws://"+addr+"/ws")
	page := mustURL(t, "http://"+addr+"/")
	l := NewLoader()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := l.DialWebSocket(ctx, WebSocketRequest{
		URL:                u,
		Initiator:          page,
		Origin:             "http://" + addr,
		DisableCompression: true,
	})
	if !errors.Is(err, ErrWebSocketHandshake) {
		t.Fatalf("unsolicited extension: err = %v, want ErrWebSocketHandshake", err)
	}
	lines := <-ch
	if strings.Contains(strings.Join(lines, "\n"), "Sec-WebSocket-Extensions:") {
		t.Errorf("sent Sec-WebSocket-Extensions despite DisableCompression: %v", lines)
	}
}

// RFC 7692 Sec-WebSocket-Extensions response validation.
func TestParseWSExtensions(t *testing.T) {
	valid := []struct {
		name    string
		values  []string
		wantExt string
		wantCfg WebSocketDeflate
	}{
		{
			name:   "none",
			values: nil,
		},
		{
			name:   "empty",
			values: []string{"  \t "},
		},
		{
			name:    "bare",
			values:  []string{"permessage-deflate"},
			wantExt: "permessage-deflate",
			wantCfg: WebSocketDeflate{Enabled: true, ServerMaxWindowBits: 15, ClientMaxWindowBits: 15},
		},
		{
			name:    "all params",
			values:  []string{"permessage-deflate; server_no_context_takeover; client_no_context_takeover; server_max_window_bits=9; client_max_window_bits=10"},
			wantExt: "permessage-deflate; server_no_context_takeover; client_no_context_takeover; server_max_window_bits=9; client_max_window_bits=10",
			wantCfg: WebSocketDeflate{
				Enabled:                 true,
				ServerNoContextTakeover: true,
				ClientNoContextTakeover: true,
				ServerMaxWindowBits:     9,
				ClientMaxWindowBits:     10,
			},
		},
		{
			name:    "quoted window bits",
			values:  []string{`permessage-deflate; server_max_window_bits="8"; client_max_window_bits="1\5"`},
			wantExt: "permessage-deflate; server_max_window_bits=8; client_max_window_bits=15",
			wantCfg: WebSocketDeflate{Enabled: true, ServerMaxWindowBits: 8, ClientMaxWindowBits: 15},
		},
	}
	for _, tc := range valid {
		t.Run("valid/"+tc.name, func(t *testing.T) {
			ext, cfg, err := parseWSExtensions(tc.values, true)
			if err != nil {
				t.Fatalf("unexpected err: %v", err)
			}
			if ext != tc.wantExt || cfg != tc.wantCfg {
				t.Errorf("got (%q, %+v), want (%q, %+v)", ext, cfg, tc.wantExt, tc.wantCfg)
			}
		})
	}

	invalid := []struct {
		name    string
		values  []string
		offered bool
	}{
		{"unsolicited", []string{"permessage-deflate"}, false},
		{"unknown extension", []string{"x-custom"}, true},
		{"wrong case", []string{"PERMESSAGE-DEFLATE"}, true},
		{"duplicate same line", []string{"permessage-deflate, permessage-deflate"}, true},
		{"duplicate two headers", []string{"permessage-deflate", "permessage-deflate"}, true},
		{"extra extension", []string{"permessage-deflate, x-foo"}, true},
		{"unknown param", []string{"permessage-deflate; foo=1"}, true},
		{"dup server_no_context", []string{"permessage-deflate; server_no_context_takeover; server_no_context_takeover"}, true},
		{"dup client_no_context", []string{"permessage-deflate; client_no_context_takeover; client_no_context_takeover"}, true},
		{"server_no_context with val", []string{"permessage-deflate; server_no_context_takeover=1"}, true},
		{"client_no_context with val", []string{"permessage-deflate; client_no_context_takeover=true"}, true},
		{"server_max_window_bits no val", []string{"permessage-deflate; server_max_window_bits"}, true},
		{"client_max_window_bits no val", []string{"permessage-deflate; client_max_window_bits"}, true},
		{"window bits 7", []string{"permessage-deflate; server_max_window_bits=7"}, true},
		{"window bits 16", []string{"permessage-deflate; client_max_window_bits=16"}, true},
		{"window bits leading zero", []string{"permessage-deflate; server_max_window_bits=08"}, true},
		{"window bits leading zero quoted", []string{`permessage-deflate; server_max_window_bits="015"`}, true},
		{"window bits alpha", []string{"permessage-deflate; client_max_window_bits=abc"}, true},
		{"dup window bits", []string{"permessage-deflate; server_max_window_bits=10; server_max_window_bits=12"}, true},
		{"trailing semicolon", []string{"permessage-deflate;"}, true},
		{"trailing comma", []string{"permessage-deflate,"}, true},
		{"leading comma", []string{",permessage-deflate"}, true},
		{"unclosed quote", []string{`permessage-deflate; server_max_window_bits="12`}, true},
		{"empty param value", []string{"permessage-deflate; server_max_window_bits="}, true},
		{"empty then permessage-deflate", []string{"", "permessage-deflate"}, true},
		{"whitespace then permessage-deflate", []string{" \t ", "permessage-deflate"}, true},
		{"permessage-deflate then empty", []string{"permessage-deflate", ""}, true},
		{"two empty headers", []string{"", " "}, true},
	}
	for _, tc := range invalid {
		t.Run("invalid/"+tc.name, func(t *testing.T) {
			if _, _, err := parseWSExtensions(tc.values, tc.offered); !errors.Is(err, ErrWebSocketHandshake) {
				t.Errorf("parseWSExtensions(%v, %v) = %v, want ErrWebSocketHandshake", tc.values, tc.offered, err)
			}
		})
	}
}

func FuzzWSExtensions(f *testing.F) {
	f.Add("permessage-deflate", "", true)
	f.Add("permessage-deflate; server_no_context_takeover; client_max_window_bits=15", "", true)
	f.Add(`permessage-deflate; server_max_window_bits="10"`, "permessage-deflate", true)
	f.Add("permessage-deflate; server_max_window_bits=08", "", true)
	f.Add("permessage-deflate", "", false)
	f.Add(" ", "permessage-deflate", true)
	f.Fuzz(func(t *testing.T, v1, v2 string, offered bool) {
		if len(v1) > 4096 || len(v2) > 4096 {
			return
		}
		fuzzcheck.Run(t, func() {
			var vals []string
			if v1 != "" {
				vals = append(vals, v1)
			}
			if v2 != "" {
				vals = append(vals, v2)
			}
			ext, cfg, err := parseWSExtensions(vals, offered)
			if err == nil && cfg.Enabled {
				if !offered {
					t.Fatal("enabled deflate when not offered")
				}
				if cfg.ServerMaxWindowBits < 8 || cfg.ServerMaxWindowBits > 15 {
					t.Fatalf("bad server window bits: %d", cfg.ServerMaxWindowBits)
				}
				if cfg.ClientMaxWindowBits < 8 || cfg.ClientMaxWindowBits > 15 {
					t.Fatalf("bad client window bits: %d", cfg.ClientMaxWindowBits)
				}
				if !strings.HasPrefix(ext, "permessage-deflate") {
					t.Fatalf("bad canonical ext: %q", ext)
				}
			}
		}, v1, v2, offered)
	})
}

// Verify WithUserAgent context is respected by DialWebSocket when
// WebSocketRequest.UserAgent is empty.
func TestDialWebSocketContextUserAgent(t *testing.T) {
	addr, ch := rawWSHandshakeCapture(t)
	u := mustURL(t, "ws://"+addr+"/ws")
	page := mustURL(t, "http://"+addr+"/")
	id, _ := ParseUAIdentity("chrome-macos")
	wantUA := id.Resolve(false).UA
	l := NewLoader()
	ctx, cancel := context.WithTimeout(WithUserAgent(context.Background(), wantUA), 5*time.Second)
	defer cancel()
	wc, err := l.DialWebSocket(ctx, WebSocketRequest{URL: u, Initiator: page, Origin: "http://" + addr})
	if err != nil {
		t.Fatal(err)
	}
	wc.Conn.Close()
	lines := <-ch
	found := false
	for _, ln := range lines {
		if ln == "User-Agent: "+wantUA {
			found = true
		}
	}
	if !found {
		t.Errorf("context User-Agent not sent: %v", lines)
	}
}
