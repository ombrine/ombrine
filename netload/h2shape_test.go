package netload

import (
	"bytes"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"
)

type h2CapturedReq struct {
	streamID    uint32
	hasPriority bool
	priority    http2.PriorityParam
	pseudos     []hpack.HeaderField
	regulars    []hpack.HeaderField
	pathHPACKOp string
	body        []byte
}

type h2CapturedConn struct {
	preface        string
	settings       []http2.Setting
	connWinUpdate  uint32
	priorityFrames int
	requests       []h2CapturedReq
}

func (c *h2CapturedConn) settingsWire() string {
	parts := make([]string, len(c.settings))
	for i, s := range c.settings {
		parts[i] = fmt.Sprintf("%d:%d", s.ID, s.Val)
	}
	return strings.Join(parts, ";")
}

func (c *h2CapturedConn) akamaiFingerprint() string {
	if len(c.requests) == 0 {
		return ""
	}
	var p []string
	for _, f := range c.requests[0].pseudos {
		switch f.Name {
		case ":method":
			p = append(p, "m")
		case ":authority":
			p = append(p, "a")
		case ":scheme":
			p = append(p, "s")
		case ":path":
			p = append(p, "p")
		default:
			p = append(p, f.Name)
		}
	}
	win := "00"
	if c.connWinUpdate > 0 {
		win = fmt.Sprintf("%d", c.connWinUpdate)
	}
	return fmt.Sprintf("%s|%s|%d|%s", c.settingsWire(), win, c.priorityFrames, strings.Join(p, ","))
}

// inspectFieldHPACKOp describes the HPACK representation of the
// targetIdx-th field of block.
func inspectFieldHPACKOp(block []byte, targetIdx int) string {
	i := 0
	readInt := func(bits uint) (uint64, bool) {
		if i >= len(block) {
			return 0, false
		}
		mask := byte((1 << bits) - 1)
		v := uint64(block[i] & mask)
		i++
		if v < uint64(mask) {
			return v, true
		}
		var m uint
		for i < len(block) {
			b := block[i]
			i++
			v += uint64(b&0x7f) << m
			m += 7
			if b&0x80 == 0 {
				return v, true
			}
		}
		return 0, false
	}
	skipStr := func() bool {
		l, ok := readInt(7)
		if !ok || i+int(l) > len(block) {
			return false
		}
		i += int(l)
		return true
	}
	fieldIdx := 0
	for i < len(block) {
		b := block[i]
		if b&0xe0 == 0x20 {
			if _, ok := readInt(5); !ok {
				return "err"
			}
			continue
		}
		var op string
		switch {
		case b&0x80 != 0:
			idx, ok := readInt(7)
			if !ok {
				return "err"
			}
			op = fmt.Sprintf("indexed(%d)", idx)
		case b&0xc0 == 0x40:
			idx, ok := readInt(6)
			if !ok {
				return "err"
			}
			if idx == 0 && !skipStr() {
				return "err"
			}
			if !skipStr() {
				return "err"
			}
			op = fmt.Sprintf("lit-inc(idx=%d)", idx)
		default:
			kind := "lit-noidx"
			if b&0xf0 == 0x10 {
				kind = "lit-never"
			}
			idx, ok := readInt(4)
			if !ok {
				return "err"
			}
			if idx == 0 && !skipStr() {
				return "err"
			}
			if !skipStr() {
				return "err"
			}
			op = fmt.Sprintf("%s(idx=%d)", kind, idx)
		}
		if fieldIdx == targetIdx {
			return op
		}
		fieldIdx++
	}
	return ""
}

type h2TestReply struct {
	status  string
	headers [][2]string
	body    []byte
}

// startH2CaptureServer launches a loopback TLS+HTTP/2 Framer server recording
// wire frames and header orders.
func startH2CaptureServer(t *testing.T, host string, srvSettings []http2.Setting, handler func(path string, req h2CapturedReq) h2TestReply) (*Loader, string, func() []*h2CapturedConn) {
	t.Helper()
	cert, pool := testCert(t, host)
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		Certificates: []tls.Certificate{cert},
		NextProtos:   []string{"h2"},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })

	var mu sync.Mutex
	var conns []*h2CapturedConn

	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				conn.SetDeadline(time.Now().Add(15 * time.Second))
				tc := conn.(*tls.Conn)
				if err := tc.Handshake(); err != nil {
					return
				}
				rec := &h2CapturedConn{}
				mu.Lock()
				conns = append(conns, rec)
				mu.Unlock()

				pre := make([]byte, len(http2.ClientPreface))
				if _, err := io.ReadFull(tc, pre); err != nil {
					return
				}
				mu.Lock()
				rec.preface = string(pre)
				mu.Unlock()

				fr := http2.NewFramer(tc, tc)
				var wmu sync.Mutex
				writeF := func(fn func() error) error {
					wmu.Lock()
					defer wmu.Unlock()
					return fn()
				}
				srvSet := srvSettings
				if srvSet == nil {
					srvSet = []http2.Setting{
						{ID: http2.SettingMaxConcurrentStreams, Val: 100},
						{ID: http2.SettingInitialWindowSize, Val: 65535},
						{ID: http2.SettingMaxFrameSize, Val: 16384},
					}
				}
				_ = writeF(func() error { return fr.WriteSettings(srvSet...) })

				hdec := hpack.NewDecoder(65536, nil)
				for _, s := range srvSet {
					if s.ID == http2.SettingHeaderTableSize {
						hdec.SetMaxDynamicTableSize(s.Val)
					}
				}
				var hbuf bytes.Buffer
				henc := hpack.NewEncoder(&hbuf)

				type pendingStream struct {
					req       h2CapturedReq
					block     []byte
					endStream bool
				}
				var curHdr *pendingStream
				streams := map[uint32]*pendingStream{}

				finishReq := func(ps *pendingStream) {
					path := ""
					for _, f := range ps.req.pseudos {
						if f.Name == ":path" {
							path = f.Value
						}
					}
					mu.Lock()
					rec.requests = append(rec.requests, ps.req)
					mu.Unlock()
					rep := h2TestReply{status: "200", body: []byte("ok")}
					if handler != nil {
						rep = handler(path, ps.req)
					}
					if rep.status == "" {
						rep.status = "200"
					}
					_ = writeF(func() error {
						hbuf.Reset()
						_ = henc.WriteField(hpack.HeaderField{Name: ":status", Value: rep.status})
						_ = henc.WriteField(hpack.HeaderField{Name: "content-type", Value: "text/plain"})
						_ = henc.WriteField(hpack.HeaderField{Name: "content-length", Value: fmt.Sprintf("%d", len(rep.body))})
						for _, kv := range rep.headers {
							_ = henc.WriteField(hpack.HeaderField{Name: kv[0], Value: kv[1]})
						}
						if err := fr.WriteHeaders(http2.HeadersFrameParam{
							StreamID:      ps.req.streamID,
							BlockFragment: append([]byte(nil), hbuf.Bytes()...),
							EndHeaders:    true,
							EndStream:     len(rep.body) == 0,
						}); err != nil {
							return err
						}
						if len(rep.body) > 0 {
							return fr.WriteData(ps.req.streamID, true, rep.body)
						}
						return nil
					})
				}

				gotInitSettings := false
				gotFirstHdr := false
				for {
					f, err := fr.ReadFrame()
					if err != nil {
						return
					}
					switch f := f.(type) {
					case *http2.SettingsFrame:
						if f.IsAck() {
							continue
						}
						var list []http2.Setting
						_ = f.ForeachSetting(func(s http2.Setting) error {
							list = append(list, s)
							if s.ID == http2.SettingHeaderTableSize {
								hdec.SetMaxDynamicTableSize(s.Val)
							}
							return nil
						})
						if !gotInitSettings {
							gotInitSettings = true
							mu.Lock()
							rec.settings = list
							mu.Unlock()
						}
						_ = writeF(func() error { return fr.WriteSettingsAck() })
					case *http2.WindowUpdateFrame:
						if f.StreamID == 0 && !gotFirstHdr {
							mu.Lock()
							if rec.connWinUpdate == 0 {
								rec.connWinUpdate = f.Increment
							}
							mu.Unlock()
						}
					case *http2.PriorityFrame:
						if !gotFirstHdr {
							mu.Lock()
							rec.priorityFrames++
							mu.Unlock()
						}
					case *http2.HeadersFrame:
						gotFirstHdr = true
						curHdr = &pendingStream{
							req: h2CapturedReq{
								streamID:    f.StreamID,
								hasPriority: f.HasPriority(),
								priority:    f.Priority,
							},
							block:     append([]byte(nil), f.HeaderBlockFragment()...),
							endStream: f.StreamEnded(),
						}
						if f.HeadersEnded() {
							fields, err := hdec.DecodeFull(curHdr.block)
							if err != nil {
								return
							}
							pathIdx := -1
							for idx, hf := range fields {
								if strings.HasPrefix(hf.Name, ":") {
									curHdr.req.pseudos = append(curHdr.req.pseudos, hf)
									if hf.Name == ":path" {
										pathIdx = idx
									}
								} else {
									curHdr.req.regulars = append(curHdr.req.regulars, hf)
								}
							}
							if pathIdx >= 0 {
								curHdr.req.pathHPACKOp = inspectFieldHPACKOp(curHdr.block, pathIdx)
							}
							if curHdr.endStream {
								finishReq(curHdr)
							} else {
								streams[curHdr.req.streamID] = curHdr
							}
							curHdr = nil
						}
					case *http2.ContinuationFrame:
						if curHdr == nil || curHdr.req.streamID != f.StreamID {
							return
						}
						curHdr.block = append(curHdr.block, f.HeaderBlockFragment()...)
						if f.HeadersEnded() {
							fields, err := hdec.DecodeFull(curHdr.block)
							if err != nil {
								return
							}
							pathIdx := -1
							for idx, hf := range fields {
								if strings.HasPrefix(hf.Name, ":") {
									curHdr.req.pseudos = append(curHdr.req.pseudos, hf)
									if hf.Name == ":path" {
										pathIdx = idx
									}
								} else {
									curHdr.req.regulars = append(curHdr.req.regulars, hf)
								}
							}
							if pathIdx >= 0 {
								curHdr.req.pathHPACKOp = inspectFieldHPACKOp(curHdr.block, pathIdx)
							}
							if curHdr.endStream {
								finishReq(curHdr)
							} else {
								streams[curHdr.req.streamID] = curHdr
							}
							curHdr = nil
						}
					case *http2.DataFrame:
						if n := uint32(len(f.Data())); n > 0 {
							_ = writeF(func() error {
								if err := fr.WriteWindowUpdate(0, n); err != nil {
									return err
								}
								if !f.StreamEnded() {
									return fr.WriteWindowUpdate(f.StreamID, n)
								}
								return nil
							})
						}
						if ps := streams[f.StreamID]; ps != nil {
							ps.req.body = append(ps.req.body, f.Data()...)
							if f.StreamEnded() {
								delete(streams, f.StreamID)
								finishReq(ps)
							}
						}
					case *http2.PingFrame:
						if !f.IsAck() {
							_ = writeF(func() error { return fr.WritePing(true, f.Data) })
						}
					}
				}
			}(c)
		}
	}()

	_, port, _ := net.SplitHostPort(ln.Addr().String())
	l := &Loader{
		Jar:                 NewCookieJar(),
		Cache:               NewCache(0),
		AllowPrivateNetwork: true,
		LookupIP: func(ctx context.Context, name string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
		},
	}
	l.init()
	l.pools.configure = func(p *connPool) {
		p.tr.Proxy = nil
		p.tr.TLSClientConfig.RootCAs = pool
	}
	t.Cleanup(l.CloseIdleConnections)

	getConns := func() []*h2CapturedConn {
		mu.Lock()
		defer mu.Unlock()
		out := make([]*h2CapturedConn, len(conns))
		copy(out, conns)
		return out
	}
	return l, "https://" + host + ":" + port, getConns
}

func headerNames(fs []hpack.HeaderField) []string {
	out := make([]string, len(fs))
	for i, f := range fs {
		out[i] = f.Name
	}
	return out
}

func headerVal(fs []hpack.HeaderField, name string) string {
	for _, f := range fs {
		if f.Name == name {
			return f.Value
		}
	}
	return ""
}

func TestHTTP2ChromiumWireFingerprint(t *testing.T) {
	for _, tc := range []struct {
		name     string
		identity string
	}{
		{"chrome-linux", "chrome-linux"},
		{"edge-windows", "edge-windows"},
		{"default-auto", "auto"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l, base, getConns := startH2CaptureServer(t, "h2fp.test", nil, nil)
			id, ok := ParseUAIdentity(tc.identity)
			if !ok {
				t.Fatalf("bad identity %q", tc.identity)
			}
			ctx := WithUserAgent(context.Background(), id.Resolve(false).UA)
			topURL, _ := url.Parse(base + "/")

			// Pre-populate two cookies for the later subresource test.
			l.Jar.SetCookies(topURL, []*http.Cookie{
				{Name: "c1", Value: "v1", Path: "/"},
				{Name: "c2", Value: "v2", Path: "/"},
			})

			cases := []struct {
				path       string
				dest       Destination
				ini        *url.URL
				extra      http.Header
				wantPrio   string
				wantWeight byte
				wantAccept string
				wantOrder  []string
			}{
				{
					path:       "/",
					dest:       DestDocument,
					wantPrio:   "u=0, i",
					wantWeight: 255,
					wantAccept: id.Resolve(false).Accept(DestDocument),
					wantOrder: []string{
						"sec-ch-ua", "sec-ch-ua-mobile", "sec-ch-ua-platform",
						"upgrade-insecure-requests", "user-agent", "accept",
						"sec-fetch-site", "sec-fetch-mode", "sec-fetch-user", "sec-fetch-dest",
						"accept-encoding", "accept-language", "cookie", "cookie", "priority",
					},
				},
				{
					path:       "/style.css",
					dest:       DestStyle,
					ini:        topURL,
					wantPrio:   "u=0",
					wantWeight: 255,
					wantAccept: "text/css,*/*;q=0.1",
					wantOrder: []string{
						"sec-ch-ua-platform", "user-agent", "sec-ch-ua", "sec-ch-ua-mobile",
						"accept", "sec-fetch-site", "sec-fetch-mode", "sec-fetch-dest",
						"referer", "accept-encoding", "accept-language", "cookie", "cookie", "priority",
					},
				},
				{
					path:       "/app.js",
					dest:       DestScript,
					ini:        topURL,
					wantPrio:   "u=2",
					wantWeight: 182,
					wantAccept: "*/*",
					wantOrder: []string{
						"sec-ch-ua-platform", "user-agent", "sec-ch-ua", "sec-ch-ua-mobile",
						"accept", "sec-fetch-site", "sec-fetch-mode", "sec-fetch-dest",
						"referer", "accept-encoding", "accept-language", "cookie", "cookie", "priority",
					},
				},
				{
					path:       "/img.png",
					dest:       DestImage,
					ini:        topURL,
					wantPrio:   "i",
					wantWeight: 146,
					wantAccept: id.Resolve(false).Accept(DestImage),
					wantOrder: []string{
						"sec-ch-ua-platform", "user-agent", "sec-ch-ua", "sec-ch-ua-mobile",
						"accept", "sec-fetch-site", "sec-fetch-mode", "sec-fetch-dest",
						"referer", "accept-encoding", "accept-language", "cookie", "cookie", "priority",
					},
				},
				{
					path:       "/api/data",
					dest:       DestEmpty,
					ini:        topURL,
					wantPrio:   "u=1, i",
					wantWeight: 219,
					wantAccept: "*/*",
					wantOrder: []string{
						"sec-ch-ua-platform", "user-agent", "sec-ch-ua", "sec-ch-ua-mobile",
						"accept", "sec-fetch-site", "sec-fetch-mode", "sec-fetch-dest",
						"referer", "accept-encoding", "accept-language", "cookie", "cookie", "priority",
					},
				},
				{
					path:       "/font.woff2",
					dest:       DestFont,
					ini:        topURL,
					extra:      http.Header{"Origin": {base}},
					wantPrio:   "u=0",
					wantWeight: 255,
					wantAccept: id.Resolve(false).Accept(DestFont),
					wantOrder: []string{
						"origin", "sec-ch-ua-platform", "user-agent", "sec-ch-ua", "sec-ch-ua-mobile",
						"accept", "sec-fetch-site", "sec-fetch-mode", "sec-fetch-dest",
						"referer", "accept-encoding", "accept-language", "cookie", "cookie", "priority",
					},
				},
				{
					path:       "/frame.html",
					dest:       DestIframe,
					ini:        topURL,
					wantPrio:   "u=0, i",
					wantWeight: 255,
					wantAccept: id.Resolve(false).Accept(DestIframe),
					wantOrder: []string{
						"sec-ch-ua", "sec-ch-ua-mobile", "sec-ch-ua-platform",
						"upgrade-insecure-requests", "user-agent", "accept",
						"sec-fetch-site", "sec-fetch-mode", "sec-fetch-dest",
						"referer", "accept-encoding", "accept-language", "cookie", "cookie", "priority",
					},
				},
			}

			for _, c := range cases {
				req := Request{
					URL:       mustURL(t, base+c.path),
					Dest:      c.dest,
					Initiator: c.ini,
					TopLevel:  topURL,
					Header:    c.extra,
					Cache:     CacheNoStore,
				}
				resp, err := l.Fetch(ctx, req)
				if err != nil {
					t.Fatalf("Fetch %s: %v", c.path, err)
				}
				if resp.Proto != "HTTP/2.0" {
					t.Fatalf("%s: proto %q, want HTTP/2.0", c.path, resp.Proto)
				}
			}

			cs := getConns()
			if len(cs) != 1 {
				t.Fatalf("expected 1 multiplexed H2 connection, got %d", len(cs))
			}
			conn := cs[0]
			if conn.preface != http2.ClientPreface {
				t.Errorf("preface mismatch: %q", conn.preface)
			}
			const wantFP = "1:65536;2:0;4:6291456;6:262144|15663105|0|m,a,s,p"
			if got := conn.akamaiFingerprint(); got != wantFP {
				t.Errorf("Akamai H2 fingerprint:\n got %s\nwant %s", got, wantFP)
			}
			if len(conn.requests) != len(cases) {
				t.Fatalf("captured %d requests, want %d", len(conn.requests), len(cases))
			}
			for i, c := range cases {
				r := conn.requests[i]
				gotPseudo := headerNames(r.pseudos)
				wantPseudo := []string{":method", ":authority", ":scheme", ":path"}
				if !slices.Equal(gotPseudo, wantPseudo) {
					t.Errorf("%s pseudo order: %v, want %v", c.path, gotPseudo, wantPseudo)
				}
				if !r.hasPriority || !r.priority.Exclusive || r.priority.StreamDep != 0 || r.priority.Weight != c.wantWeight {
					t.Errorf("%s HEADERS PRIORITY: has=%v excl=%v dep=%d rawWeight=%d, want excl=true dep=0 rawWeight=%d",
						c.path, r.hasPriority, r.priority.Exclusive, r.priority.StreamDep, r.priority.Weight, c.wantWeight)
				}
				if c.path == "/" {
					if r.pathHPACKOp != "indexed(4)" {
						t.Errorf("%s :path HPACK op = %q, want indexed(4)", c.path, r.pathHPACKOp)
					}
				} else if r.pathHPACKOp != "lit-noidx(idx=4)" {
					t.Errorf("%s :path HPACK op = %q, want lit-noidx(idx=4)", c.path, r.pathHPACKOp)
				}
				if got := headerVal(r.regulars, "priority"); got != c.wantPrio {
					t.Errorf("%s priority header = %q, want %q", c.path, got, c.wantPrio)
				}
				if got := headerVal(r.regulars, "accept"); got != c.wantAccept {
					t.Errorf("%s accept header = %q, want %q", c.path, got, c.wantAccept)
				}
				if got := headerVal(r.regulars, "accept-encoding"); got != "gzip, deflate, br, zstd" {
					t.Errorf("%s accept-encoding = %q", c.path, got)
				}
				if got := headerVal(r.regulars, "accept-language"); got != DefaultAcceptLanguage {
					t.Errorf("%s accept-language = %q", c.path, got)
				}
				gotOrder := headerNames(r.regulars)
				if !slices.Equal(gotOrder, c.wantOrder) {
					t.Errorf("%s header order:\n got %v\nwant %v", c.path, gotOrder, c.wantOrder)
				}
			}
		})
	}
}

func TestHTTP2NonChromiumIdentitiesUnshaped(t *testing.T) {
	for _, name := range []string{"firefox-linux", "safari-macos", "curl", "wget"} {
		t.Run(name, func(t *testing.T) {
			l, base, getConns := startH2CaptureServer(t, "h2other.test", nil, nil)
			id, ok := ParseUAIdentity(name)
			if !ok {
				t.Fatal(name)
			}
			ctx := WithUserAgent(context.Background(), id.Resolve(false).UA)
			resp, err := l.Fetch(ctx, Request{URL: mustURL(t, base+"/"), Dest: DestDocument, Cache: CacheNoStore})
			if err != nil {
				t.Fatal(err)
			}
			if resp.Proto != "HTTP/2.0" {
				t.Fatalf("proto %q, want HTTP/2.0", resp.Proto)
			}
			cs := getConns()
			if len(cs) != 1 || len(cs[0].requests) != 1 {
				t.Fatalf("unexpected capture counts: conns=%d", len(cs))
			}
			conn := cs[0]
			if conn.akamaiFingerprint() == "1:65536;2:0;4:6291456;6:262144|15663105|0|m,a,s,p" {
				t.Errorf("%s unexpectedly received Chromium H2 fingerprint", name)
			}
			req := conn.requests[0]
			if req.hasPriority {
				t.Errorf("%s unexpectedly set Chromium HEADERS PRIORITY flag", name)
			}
			if p := headerVal(req.regulars, "priority"); p != "" {
				t.Errorf("%s unexpectedly sent Chromium priority header %q", name, p)
			}
		})
	}
}

func TestHTTP2CriticalCHRetryAndBound(t *testing.T) {
	t.Run("retry-over-h2-even-with-cache-control", func(t *testing.T) {
		var mu sync.Mutex
		var hits []string
		l, base, getConns := startH2CaptureServer(t, "h2ch.test", nil, func(path string, req h2CapturedReq) h2TestReply {
			mu.Lock()
			hits = append(hits, path+" arch="+headerVal(req.regulars, "sec-ch-ua-arch"))
			mu.Unlock()
			if path == "/ch" {
				return h2TestReply{
					status: "200",
					headers: [][2]string{
						{"cache-control", "max-age=60"},
						{"accept-ch", "Sec-CH-UA-Arch, Sec-CH-UA-Full-Version-List, Sec-CH-UA-Bitness"},
						{"critical-ch", "Sec-CH-UA-Arch, Sec-CH-UA-Full-Version-List"},
					},
					body: []byte("ch-ok"),
				}
			}
			return h2TestReply{status: "200", body: []byte("sub-ok")}
		})
		id, _ := ParseUAIdentity("chrome-linux")
		ctx := WithUserAgent(context.Background(), id.Resolve(false).UA)
		top := mustURL(t, base+"/ch")
		resp, err := l.Fetch(ctx, Request{URL: top, Dest: DestDocument})
		if err != nil {
			t.Fatal(err)
		}
		if string(resp.Body) != "ch-ok" {
			t.Fatalf("body %q", resp.Body)
		}
		if _, err := l.Fetch(ctx, Request{URL: mustURL(t, base+"/sub.js"), Dest: DestScript, Initiator: top, TopLevel: top}); err != nil {
			t.Fatal(err)
		}
		cs := getConns()
		if len(cs) != 1 || len(cs[0].requests) != 3 {
			t.Fatalf("expected 1 conn with 3 requests (initial + 1 retry + subresource), got conns=%d", len(cs))
		}
		r0, r1, r2 := cs[0].requests[0], cs[0].requests[1], cs[0].requests[2]
		if headerVal(r0.regulars, "sec-ch-ua-arch") != "" {
			t.Errorf("initial request carried high-entropy hint: %v", r0.regulars)
		}
		if headerVal(r1.regulars, "sec-ch-ua-arch") == "" || headerVal(r1.regulars, "sec-ch-ua-full-version-list") == "" {
			t.Errorf("Critical-CH retry missing high-entropy hints: %v", r1.regulars)
		}
		if headerVal(r2.regulars, "sec-ch-ua-arch") == "" || headerVal(r2.regulars, "sec-ch-ua-bitness") == "" {
			t.Errorf("same-origin subresource missing high-entropy hints: %v", r2.regulars)
		}
		// Verify high-entropy hints sit between low-entropy sec-ch-ua-* and upgrade-insecure-requests on navigation.
		names := headerNames(r1.regulars)
		archIdx := slices.Index(names, "sec-ch-ua-arch")
		platIdx := slices.Index(names, "sec-ch-ua-platform")
		uirIdx := slices.Index(names, "upgrade-insecure-requests")
		if !(platIdx >= 0 && platIdx < archIdx && archIdx < uirIdx) {
			t.Errorf("navigation high-entropy hint order unexpected: %v", names)
		}
	})

	t.Run("bounded-to-one-retry-against-hostile-server", func(t *testing.T) {
		var mu sync.Mutex
		n := 0
		l, base, _ := startH2CaptureServer(t, "h2chloop.test", nil, func(path string, req h2CapturedReq) h2TestReply {
			mu.Lock()
			n++
			hit := n
			mu.Unlock()
			// Server keeps demanding a brand-new critical hint on every response.
			hint := "Sec-CH-UA-Arch"
			if hit == 2 {
				hint = "Sec-CH-UA-Bitness"
			} else if hit >= 3 {
				hint = "Sec-CH-UA-Model"
			}
			return h2TestReply{
				status: "200",
				headers: [][2]string{
					{"accept-ch", hint},
					{"critical-ch", hint},
				},
				body: []byte("ok"),
			}
		})
		id, _ := ParseUAIdentity("chrome-linux")
		ctx := WithUserAgent(context.Background(), id.Resolve(false).UA)
		if _, err := l.Fetch(ctx, Request{URL: mustURL(t, base+"/loop"), Dest: DestDocument}); err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		got := n
		mu.Unlock()
		if got != 2 {
			t.Errorf("hostile Critical-CH server received %d requests, want 2 (1 initial + 1 bounded retry)", got)
		}
	})
}

func TestHTTP2ShaperEdgeCases(t *testing.T) {
	t.Run("post-body-and-server-table-size-zero", func(t *testing.T) {
		// Server disables HPACK dynamic table (SETTINGS_HEADER_TABLE_SIZE=0).
		srvSet := []http2.Setting{
			{ID: http2.SettingHeaderTableSize, Val: 0},
			{ID: http2.SettingMaxConcurrentStreams, Val: 100},
		}
		l, base, getConns := startH2CaptureServer(t, "h2post.test", srvSet, func(path string, req h2CapturedReq) h2TestReply {
			return h2TestReply{status: "200", body: append([]byte("echo:"), req.body...)}
		})
		id, _ := ParseUAIdentity("chrome-linux")
		ctx := WithUserAgent(context.Background(), id.Resolve(false).UA)
		payload := bytes.Repeat([]byte("hello-h2-data-"), 4096) // 57 KiB > 1 frame
		for i := 0; i < 2; i++ {
			resp, err := l.Fetch(ctx, Request{
				URL:    mustURL(t, fmt.Sprintf("%s/submit/%d", base, i)),
				Method: "POST",
				Body:   payload,
				Header: http.Header{"Content-Type": {"application/octet-stream"}},
				Dest:   DestEmpty,
				Cache:  CacheNoStore,
			})
			if err != nil {
				t.Fatalf("POST %d: %v", i, err)
			}
			if !bytes.Equal(resp.Body, append([]byte("echo:"), payload...)) {
				t.Fatalf("POST %d body mismatch: got %d bytes", i, len(resp.Body))
			}
		}
		cs := getConns()
		if len(cs) != 1 || len(cs[0].requests) != 2 {
			t.Fatalf("conns=%d", len(cs))
		}
		names := headerNames(cs[0].requests[0].regulars)
		if names[0] != "content-length" {
			t.Errorf("POST first regular header = %q, want content-length (all: %v)", names[0], names)
		}
	})

	t.Run("continuation-large-headers", func(t *testing.T) {
		l, base, getConns := startH2CaptureServer(t, "h2cont.test", nil, nil)
		id, _ := ParseUAIdentity("chrome-linux")
		ctx := WithUserAgent(context.Background(), id.Resolve(false).UA)
		hdr := http.Header{}
		for i := 0; i < 20; i++ {
			hdr.Set(fmt.Sprintf("X-Pad-%02d", i), strings.Repeat("a", 1200))
		}
		resp, err := l.Fetch(ctx, Request{
			URL:    mustURL(t, base+"/largehdr"),
			Header: hdr,
			Dest:   DestEmpty,
			Cache:  CacheNoStore,
		})
		if err != nil {
			t.Fatalf("large headers: %v", err)
		}
		if string(resp.Body) != "ok" {
			t.Fatalf("body %q", resp.Body)
		}
		cs := getConns()
		if len(cs) != 1 || len(cs[0].requests) != 1 {
			t.Fatalf("conns=%d", len(cs))
		}
		if got := headerVal(cs[0].requests[0].regulars, "x-pad-19"); len(got) != 1200 {
			t.Errorf("x-pad-19 len = %d, want 1200", len(got))
		}
	})

	t.Run("oversized-headers-bounded", func(t *testing.T) {
		var sink bytes.Buffer
		sc := newH2ShapeConn(&fakeConn{w: &sink}, nil)
		if _, err := sc.Write([]byte(http2.ClientPreface)); err != nil {
			t.Fatal(err)
		}
		// Advertise a single HEADERS frame exceeding h2MaxRequestHeaderBlock.
		hdr := appendFrameHeader(nil, h2MaxRequestHeaderBlock+1, http2.FrameHeaders, http2.FlagHeadersEndHeaders, 1)
		if _, err := sc.Write(hdr); err != errH2RequestHeadersTooLarge {
			t.Errorf("oversized HEADERS err = %v, want %v", err, errH2RequestHeadersTooLarge)
		}
	})

	t.Run("concurrent-multiplexed-streams", func(t *testing.T) {
		l, base, getConns := startH2CaptureServer(t, "h2conc.test", nil, func(path string, req h2CapturedReq) h2TestReply {
			return h2TestReply{status: "200", body: []byte(path)}
		})
		id, _ := ParseUAIdentity("chrome-linux")
		ctx := WithUserAgent(context.Background(), id.Resolve(false).UA)
		// Warm connection so all goroutines multiplex onto 1 H2 session.
		if _, err := l.Fetch(ctx, Request{URL: mustURL(t, base+"/warm"), Dest: DestDocument, Cache: CacheNoStore}); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		errs := make(chan error, 12)
		for i := 0; i < 12; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				p := fmt.Sprintf("/item/%d", i)
				resp, err := l.Fetch(ctx, Request{URL: mustURL(t, base+p), Dest: DestEmpty, Cache: CacheNoStore})
				if err != nil {
					errs <- err
					return
				}
				if string(resp.Body) != p {
					errs <- fmt.Errorf("%s: got %q", p, resp.Body)
				}
			}(i)
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Error(err)
		}
		cs := getConns()
		if len(cs) != 1 || len(cs[0].requests) != 13 {
			t.Errorf("conns=%d reqs=%d, want 1 conn and 13 reqs", len(cs), len(cs[0].requests))
		}
	})
}

type fakeConn struct {
	net.Conn
	w io.Writer
}

func (f *fakeConn) Write(p []byte) (int, error) { return f.w.Write(p) }

// The SETTINGS frame on the wire carries the transport's own values in
// Chromium's order: only MAX_FRAME_SIZE is dropped and
// MAX_HEADER_LIST_SIZE lowered, so no window or table size differs from
// what the transport keeps.
func TestH2ShapeSettingsKeepTransportValues(t *testing.T) {
	var sink bytes.Buffer
	sc := newH2ShapeConn(&fakeConn{w: &sink}, nil)
	var in bytes.Buffer
	in.WriteString(http2.ClientPreface)
	fr := http2.NewFramer(&in, nil)
	fr.WriteSettings(
		http2.Setting{ID: http2.SettingEnablePush, Val: 0},
		http2.Setting{ID: http2.SettingInitialWindowSize, Val: 12345},
		http2.Setting{ID: http2.SettingMaxFrameSize, Val: 65536},
		http2.Setting{ID: http2.SettingMaxHeaderListSize, Val: 262464},
		http2.Setting{ID: http2.SettingHeaderTableSize, Val: 65536},
		http2.Setting{ID: http2.SettingMaxConcurrentStreams, Val: 100},
	)
	fr.WriteWindowUpdate(0, 777)
	fr.WriteSettingsAck()
	// byte by byte: the shaper must hold partial frames
	for _, b := range in.Bytes() {
		if _, err := sc.Write([]byte{b}); err != nil {
			t.Fatal(err)
		}
	}
	out := sink.Bytes()
	if !bytes.HasPrefix(out, []byte(http2.ClientPreface)) {
		t.Fatal("preface changed")
	}
	rd := http2.NewFramer(nil, bytes.NewReader(out[len(http2.ClientPreface):]))
	f, err := rd.ReadFrame()
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	f.(*http2.SettingsFrame).ForeachSetting(func(s http2.Setting) error {
		got = append(got, fmt.Sprintf("%d:%d", s.ID, s.Val))
		return nil
	})
	if want := "1:65536;2:0;3:100;4:12345;6:262144"; strings.Join(got, ";") != want {
		t.Errorf("SETTINGS %s, want %s", strings.Join(got, ";"), want)
	}
	if f, err := rd.ReadFrame(); err != nil || f.(*http2.WindowUpdateFrame).Increment != 777 {
		t.Errorf("WINDOW_UPDATE changed: %v %v", f, err)
	}
	if f, err := rd.ReadFrame(); err != nil || !f.(*http2.SettingsFrame).IsAck() {
		t.Errorf("SETTINGS ACK changed: %v %v", f, err)
	}
}

// chunkWriter writes to w in pieces of random sizes, as the transport's
// buffered writer may.
type chunkWriter struct {
	w   io.Writer
	rnd *rand.Rand
}

func (c *chunkWriter) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		k := min(len(p), 1+c.rnd.IntN(700))
		if _, err := c.w.Write(p[:k]); err != nil {
			return 0, err
		}
		p = p[k:]
	}
	return n, nil
}

// Many requests through one shaped connection, with the transport's
// encoder indexing, evicting and resizing its table, the server shrinking
// the shaper's table, CONTINUATION frames and DATA in between: the
// server's decoder must see every request's fields (reordered), and
// every other frame unchanged.
func TestH2ShapeHPACKStaysInSync(t *testing.T) {
	rnd := rand.New(rand.NewPCG(1, 2))
	var sink bytes.Buffer
	sc := newH2ShapeConn(&fakeConn{w: &sink}, nil)
	cw := &chunkWriter{w: sc, rnd: rnd}
	if _, err := cw.Write([]byte(http2.ClientPreface)); err != nil {
		t.Fatal(err)
	}
	fr := http2.NewFramer(cw, nil)
	var hbuf bytes.Buffer
	enc := hpack.NewEncoder(&hbuf) // the transport's
	names := []string{"user-agent", "accept", "cookie", "x-a", "x-b", "x-c", "referer", "sec-fetch-dest", "accept-language"}
	type sent struct {
		fields []hpack.HeaderField
		data   []byte
	}
	var want []sent
	const n = 300
	for i := range n {
		id := uint32(2*i + 1)
		switch {
		case i == 100:
			enc.SetMaxDynamicTableSize(1024) // the server's table shrank
		case i == 150:
			enc.SetMaxDynamicTableSize(4096)
		case i == 120:
			// the server limits the shaper's table too
			var s bytes.Buffer
			http2.NewFramer(&s, nil).WriteSettings(http2.Setting{ID: http2.SettingHeaderTableSize, Val: 512})
			sc.sniffServerFrames(s.Bytes())
		case i == 200:
			var s bytes.Buffer
			http2.NewFramer(&s, nil).WriteSettings(http2.Setting{ID: http2.SettingHeaderTableSize, Val: 0})
			sc.sniffServerFrames(s.Bytes())
		}
		fields := []hpack.HeaderField{
			{Name: ":authority", Value: "a.test"},
			{Name: ":method", Value: []string{"GET", "POST"}[rnd.IntN(2)]},
			{Name: ":path", Value: fmt.Sprintf("/p/%d", rnd.IntN(40))},
			{Name: ":scheme", Value: "https"},
		}
		for range 2 + rnd.IntN(10) {
			v := fmt.Sprintf("v%d", rnd.IntN(30))
			if rnd.IntN(8) == 0 {
				v = strings.Repeat("z", 50+rnd.IntN(3000)) // evicts
			}
			fields = append(fields, hpack.HeaderField{Name: names[rnd.IntN(len(names))], Value: v})
		}
		hbuf.Reset()
		for _, f := range fields {
			enc.WriteField(f)
		}
		block := hbuf.Bytes()
		var data []byte
		if fields[1].Value == "POST" {
			data = bytes.Repeat([]byte{byte(i)}, 1+rnd.IntN(3000))
		}
		// split into HEADERS + CONTINUATION at random
		cut := len(block)
		if len(block) > 10 && rnd.IntN(3) == 0 {
			cut = 1 + rnd.IntN(len(block)-1)
		}
		fr.WriteHeaders(http2.HeadersFrameParam{StreamID: id, BlockFragment: block[:cut], EndHeaders: cut == len(block), EndStream: data == nil})
		for rest := block[cut:]; len(rest) > 0; {
			k := min(len(rest), 1+rnd.IntN(500))
			fr.WriteContinuation(id, k == len(rest), rest[:k])
			rest = rest[k:]
		}
		if data != nil {
			fr.WriteData(id, true, data)
		}
		if rnd.IntN(4) == 0 {
			fr.WriteRSTStream(id, http2.ErrCodeCancel)
		}
		want = append(want, sent{fields, data})
	}

	rd := http2.NewFramer(nil, bytes.NewReader(sink.Bytes()[len(http2.ClientPreface):]))
	rd.ReadMetaHeaders = hpack.NewDecoder(4096, nil) // the server's
	rd.SetMaxReadFrameSize(1 << 20)
	got := 0
	var lastData []byte
	for {
		f, err := rd.ReadFrame()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("after %d requests: %v", got, err)
		}
		switch f := f.(type) {
		case *http2.MetaHeadersFrame:
			if f.Truncated || f.StreamID != uint32(2*got+1) || !f.HasPriority() {
				t.Fatalf("request %d: stream %d truncated=%v priority=%v", got, f.StreamID, f.Truncated, f.HasPriority())
			}
			w := want[got]
			var gotF, wantF []string
			for _, hf := range f.Fields {
				gotF = append(gotF, hf.Name+": "+hf.Value)
			}
			for _, hf := range w.fields {
				wantF = append(wantF, hf.Name+": "+hf.Value)
			}
			wantF = append(wantF, "priority: "+chromiumPriorityFor(headerVal(w.fields, "sec-fetch-dest")))
			if p := headerNames(f.Fields[:4]); !slices.Equal(p, []string{":method", ":authority", ":scheme", ":path"}) {
				t.Errorf("request %d pseudo order %v", got, p)
			}
			slices.Sort(gotF)
			slices.Sort(wantF)
			if !slices.Equal(gotF, wantF) {
				t.Fatalf("request %d fields:\n got %q\nwant %q", got, gotF, wantF)
			}
			if f.StreamEnded() != (w.data == nil) {
				t.Errorf("request %d END_STREAM %v", got, f.StreamEnded())
			}
			if got > 0 && lastData != nil {
				t.Errorf("request %d: data of the previous request missing", got)
			}
			lastData = w.data
			got++
		case *http2.DataFrame:
			if !bytes.Equal(f.Data(), lastData) || f.StreamID != uint32(2*got-1) {
				t.Fatalf("DATA of stream %d changed", f.StreamID)
			}
			lastData = nil
		case *http2.RSTStreamFrame:
		default:
			t.Fatalf("unexpected frame %v", f)
		}
	}
	if got != n {
		t.Fatalf("%d requests decoded, want %d", got, n)
	}
	// the server's table size limits reach the shaper's encoder: the
	// first block after each opens with a size update within it
	var blocks [][]byte // each request's header block (first frame)
	for b := sink.Bytes()[len(http2.ClientPreface):]; len(b) >= 9; {
		l := int(b[0])<<16 | int(b[1])<<8 | int(b[2])
		if http2.FrameType(b[3]) == http2.FrameHeaders {
			blocks = append(blocks, b[9+5:9+l]) // after the priority fields
		}
		b = b[9+l:]
	}
	if len(blocks) != n {
		t.Fatalf("%d HEADERS frames", len(blocks))
	}
	sizeUpdate := func(b []byte) int { // -1: none
		if len(b) == 0 || b[0]&0xe0 != 0x20 {
			return -1
		}
		v := int(b[0] & 0x1f)
		if v < 31 {
			return v
		}
		for i, m := 1, 0; i < len(b) && m < 28; i, m = i+1, m+7 {
			v += int(b[i]&0x7f) << m
			if b[i]&0x80 == 0 {
				return v
			}
		}
		return -1
	}
	if v := sizeUpdate(blocks[120]); v < 0 || v > 512 {
		t.Errorf("request 120: table size update %d, want one to at most 512", v)
	}
	if v := sizeUpdate(blocks[200]); v != 0 {
		t.Errorf("request 200: table size update %d, want one to 0", v)
	}
}

// The server's table size reaches the encoder however its SETTINGS
// frames come: large frames read in pieces, and a lowered size raised
// again before the next block (the block must still open with the
// lowest value, RFC 7541 §4.2).
func TestH2ShapeServerTableSize(t *testing.T) {
	var sink bytes.Buffer
	sc := newH2ShapeConn(&fakeConn{w: &sink}, nil)
	sc.Write([]byte(http2.ClientPreface))
	fr := http2.NewFramer(sc, nil)
	var hbuf bytes.Buffer
	enc := hpack.NewEncoder(&hbuf)
	req := func(id uint32) {
		hbuf.Reset()
		for _, f := range []hpack.HeaderField{{Name: ":method", Value: "GET"}, {Name: ":path", Value: "/x"},
			{Name: ":scheme", Value: "https"}, {Name: ":authority", Value: "a.test"}, {Name: "x-k", Value: "v"}} {
			enc.WriteField(f)
		}
		fr.WriteHeaders(http2.HeadersFrameParam{StreamID: id, BlockFragment: hbuf.Bytes(), EndHeaders: true, EndStream: true})
	}
	server := func(sets ...[]http2.Setting) {
		var b bytes.Buffer
		f := http2.NewFramer(&b, nil)
		for _, s := range sets {
			f.WriteSettings(s...)
		}
		for p := b.Bytes(); len(p) > 0; { // in 5-byte reads
			k := min(len(p), 5)
			sc.sniffServerFrames(p[:k])
			p = p[k:]
		}
	}
	req(1)
	// a SETTINGS frame of 1.2 KB (unknown settings are allowed), the
	// table size last
	var big []http2.Setting
	for i := range 200 {
		big = append(big, http2.Setting{ID: http2.SettingID(0x100 + i), Val: 1})
	}
	big = append(big, http2.Setting{ID: http2.SettingHeaderTableSize, Val: 100})
	server(big)
	req(3)
	server([]http2.Setting{{ID: http2.SettingHeaderTableSize, Val: 0}}, []http2.Setting{{ID: http2.SettingHeaderTableSize, Val: 4096}})
	req(5)
	req(7)

	rd := http2.NewFramer(nil, bytes.NewReader(sink.Bytes()[len(http2.ClientPreface):]))
	dec := hpack.NewDecoder(4096, nil) // the server's
	var opens []string
	for range 4 {
		f, err := rd.ReadFrame()
		if err != nil {
			t.Fatal(err)
		}
		h := f.(*http2.HeadersFrame)
		b := h.HeaderBlockFragment()
		if fs, err := dec.DecodeFull(b); err != nil || len(fs) != 6 {
			t.Fatalf("stream %d: %d fields, %v", h.StreamID, len(fs), err)
		}
		// the table size updates opening the block
		var ups []string
		for len(b) > 0 && b[0]&0xe0 == 0x20 {
			v, n := int(b[0]&0x1f), 1
			if v == 31 {
				for m := 0; n < len(b); n, m = n+1, m+7 {
					v += int(b[n]&0x7f) << m
					if b[n]&0x80 == 0 {
						n++
						break
					}
				}
			}
			ups = append(ups, fmt.Sprint(v))
			b = b[n:]
		}
		opens = append(opens, strings.Join(ups, ","))
	}
	if want := []string{"", "100", "0,4096", ""}; !slices.Equal(opens, want) {
		t.Errorf("table size updates per block %q, want %q", opens, want)
	}
}

// The RFC 7540 priorities follow Chromium's tree: a new stream depends,
// exclusively, on the newest open stream of the same or a higher
// priority; ended streams leave it.
func TestH2ShapePriorityTree(t *testing.T) {
	var p h2StreamPrios
	steps := []struct {
		id    uint32
		level int
		want  uint32
	}{
		{1, 0, 0}, // document
		{3, 0, 1}, // style after it
		{5, 2, 3}, // script
		{7, 3, 5}, // image
		{9, 1, 3}, // fetch: after the newest of levels 0..1
		{11, 3, 7},
	}
	for _, s := range steps {
		if got := p.add(s.id, s.level); got != s.want {
			t.Errorf("stream %d: parent %d, want %d", s.id, got, s.want)
		}
	}
	p.remove(3)
	p.remove(1)
	if got := p.add(13, 0); got != 0 {
		t.Errorf("after the ends: parent %d, want 0", got)
	}
	if got := p.add(15, 1); got != 9 {
		t.Errorf("parent %d, want 9", got)
	}
	// bounded: ends never seen do not grow it without limit
	for i := range 3 * h2MaxTrackedStreams {
		p.add(uint32(101+2*i), 3)
	}
	if p.n > h2MaxTrackedStreams {
		t.Errorf("%d tracked streams", p.n)
	}

	// on the wire: the server's END_STREAM and RST_STREAM end streams
	var sink bytes.Buffer
	sc := newH2ShapeConn(&fakeConn{w: &sink}, nil)
	sc.Write([]byte(http2.ClientPreface))
	fr := http2.NewFramer(sc, nil)
	var hbuf bytes.Buffer
	enc := hpack.NewEncoder(&hbuf)
	req := func(id uint32, dest string) {
		hbuf.Reset()
		for _, f := range []hpack.HeaderField{{Name: ":method", Value: "GET"}, {Name: ":path", Value: "/"},
			{Name: ":scheme", Value: "https"}, {Name: ":authority", Value: "a.test"}, {Name: "sec-fetch-dest", Value: dest}} {
			enc.WriteField(f)
		}
		fr.WriteHeaders(http2.HeadersFrameParam{StreamID: id, BlockFragment: hbuf.Bytes(), EndHeaders: true, EndStream: true})
	}
	server := func(write func(*http2.Framer)) {
		var b bytes.Buffer
		write(http2.NewFramer(&b, nil))
		sc.sniffServerFrames(b.Bytes())
	}
	req(1, "document")
	req(3, "image")
	server(func(f *http2.Framer) { f.WriteData(1, true, []byte("x")) })
	req(5, "image")
	server(func(f *http2.Framer) { f.WriteRSTStream(3, http2.ErrCodeCancel); f.WriteData(5, true, nil) })
	req(7, "script")
	rd := http2.NewFramer(nil, bytes.NewReader(sink.Bytes()[len(http2.ClientPreface):]))
	for _, w := range []struct {
		dep    uint32
		weight uint8
	}{{0, 255}, {1, 146}, {3, 146}, {0, 182}} {
		f, err := rd.ReadFrame()
		if err != nil {
			t.Fatal(err)
		}
		h := f.(*http2.HeadersFrame)
		if !h.Priority.Exclusive || h.Priority.StreamDep != w.dep || h.Priority.Weight != w.weight {
			t.Errorf("stream %d priority %+v, want dep %d weight %d", h.StreamID, h.Priority, w.dep, w.weight)
		}
	}
}

// The Priority header is an HTTP/2 header (Chromium sends none over
// HTTP/1.1), and preconnects of an identity with net/http's shape warm
// the pool its requests use.
func TestH2ShapeHTTP1AndPreconnect(t *testing.T) {
	var prio sync.Map
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		prio.Store(r.URL.Path, r.Header.Get("Priority")+"|"+r.Proto)
		w.Write([]byte("ok"))
	}))
	cert, roots := testCert(t, "a.test")
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	var conns atomic.Int32
	srv.Config.ConnState = func(c net.Conn, s http.ConnState) {
		if s == http.StateNew {
			conns.Add(1)
		}
	}
	srv.EnableHTTP2 = false
	srv.StartTLS()
	t.Cleanup(srv.Close)
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	l := NewLoader()
	l.AllowPrivateNetwork = true
	l.LookupIP = func(ctx context.Context, host string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
	}
	l.init()
	l.pools.configure = func(p *connPool) {
		p.tr.Proxy = nil
		p.tr.TLSClientConfig.RootCAs = roots
	}
	t.Cleanup(l.CloseIdleConnections)
	base := "https://a.test:" + port
	chrome, _ := ParseUAIdentity("chrome-linux")
	if _, err := l.Fetch(WithUserAgent(context.Background(), chrome.Resolve(false).UA),
		Request{URL: mustURL(t, base+"/c"), Dest: DestDocument, Cache: CacheNoStore}); err != nil {
		t.Fatal(err)
	}
	if v, _ := prio.Load("/c"); v != "|HTTP/1.1" {
		t.Errorf("HTTP/1.1 request: Priority|proto = %q", v)
	}

	ff, _ := ParseUAIdentity("firefox-linux")
	ctx := WithUserAgent(context.Background(), ff.Resolve(false).UA)
	before := conns.Load()
	if err := l.Preconnect(ctx, Request{URL: mustURL(t, base+"/"), Dest: DestDocument}); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Fetch(ctx, Request{URL: mustURL(t, base+"/f"), Dest: DestDocument, Cache: CacheNoStore}); err != nil {
		t.Fatal(err)
	}
	if n := conns.Load() - before; n != 1 {
		t.Errorf("Firefox preconnect + fetch opened %d connections, want 1", n)
	}
}
