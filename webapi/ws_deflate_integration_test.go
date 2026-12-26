package webapi_test

import (
	"bufio"
	"bytes"
	"compress/flate"
	"encoding/binary"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// wsRawFrame is one WebSocket frame read or written by the test server.
type wsRawFrame struct {
	fin     bool
	rsv1    bool
	op      byte
	payload []byte
}

func readClientFrame(br *bufio.Reader) (wsRawFrame, error) {
	var h [2]byte
	if _, err := io.ReadFull(br, h[:]); err != nil {
		return wsRawFrame{}, err
	}
	f := wsRawFrame{
		fin:  h[0]&0x80 != 0,
		rsv1: h[0]&0x40 != 0,
		op:   h[0] & 0x0f,
	}
	masked := h[1]&0x80 != 0
	n := uint64(h[1] & 0x7f)
	switch n {
	case 126:
		var b [2]byte
		if _, err := io.ReadFull(br, b[:]); err != nil {
			return wsRawFrame{}, err
		}
		n = uint64(binary.BigEndian.Uint16(b[:]))
	case 127:
		var b [8]byte
		if _, err := io.ReadFull(br, b[:]); err != nil {
			return wsRawFrame{}, err
		}
		n = binary.BigEndian.Uint64(b[:])
	}
	var mask [4]byte
	if masked {
		if _, err := io.ReadFull(br, mask[:]); err != nil {
			return wsRawFrame{}, err
		}
	}
	payload := make([]byte, n)
	if _, err := io.ReadFull(br, payload); err != nil {
		return wsRawFrame{}, err
	}
	if masked {
		for i := range payload {
			payload[i] ^= mask[i&3]
		}
	}
	f.payload = payload
	return f, nil
}

func writeServerFrame(w io.Writer, fin, rsv1 bool, op byte, payload []byte) error {
	var hdr []byte
	b0 := op
	if fin {
		b0 |= 0x80
	}
	if rsv1 {
		b0 |= 0x40
	}
	hdr = append(hdr, b0)
	n := len(payload)
	switch {
	case n < 126:
		hdr = append(hdr, byte(n))
	case n < 1<<16:
		hdr = append(hdr, 126, byte(n>>8), byte(n))
	default:
		hdr = append(hdr, 127)
		hdr = binary.BigEndian.AppendUint64(hdr, uint64(n))
	}
	if _, err := w.Write(hdr); err != nil {
		return err
	}
	if len(payload) > 0 {
		_, err := w.Write(payload)
		return err
	}
	return nil
}

// testDeflateServer runs a custom RFC 6455 / RFC 7692 server.
func testDeflateServer(t *testing.T, extResp string, fn func(r *http.Request, br *bufio.Reader, w io.Writer)) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hj, ok := w.(http.Hijacker)
		if !ok {
			return
		}
		c, brw, err := hj.Hijack()
		if err != nil {
			return
		}
		defer c.Close()
		c.SetDeadline(time.Now().Add(15 * time.Second))
		fmt.Fprintf(c, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n", wsAccept(r.Header.Get("Sec-WebSocket-Key")))
		if extResp != "" {
			fmt.Fprintf(c, "Sec-WebSocket-Extensions: %s\r\n", extResp)
		}
		fmt.Fprintf(c, "\r\n")
		fn(r, brw.Reader, c)
	}))
	t.Cleanup(srv.Close)
	return srv
}

type srvFlatePair struct {
	serverNoTakeover bool
	clientNoTakeover bool
	clientWinSize    int
	inDict           []byte
	outBuf           bytes.Buffer
	outW             *flate.Writer
}

func (p *srvFlatePair) inflate(in []byte) ([]byte, error) {
	tail := append(append([]byte(nil), in...), 0x00, 0x00, 0xff, 0xff, 0x01, 0x00, 0x00, 0xff, 0xff)
	var dict []byte
	if !p.clientNoTakeover {
		dict = p.inDict
	}
	r := flate.NewReaderDict(bytes.NewReader(tail), dict)
	defer r.Close()
	out, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	if !p.clientNoTakeover {
		win := p.clientWinSize
		if win <= 0 {
			win = 32 << 10
		}
		p.inDict = append(p.inDict, out...)
		if len(p.inDict) > win {
			p.inDict = append([]byte(nil), p.inDict[len(p.inDict)-win:]...)
		}
	}
	return out, nil
}

func (p *srvFlatePair) deflate(plain []byte) ([]byte, error) {
	p.outBuf.Reset()
	if p.outW == nil {
		w, err := flate.NewWriter(&p.outBuf, flate.DefaultCompression)
		if err != nil {
			return nil, err
		}
		p.outW = w
	} else if p.serverNoTakeover {
		p.outW.Reset(&p.outBuf)
	}
	if len(plain) > 0 {
		if _, err := p.outW.Write(plain); err != nil {
			return nil, err
		}
	}
	if err := p.outW.Flush(); err != nil {
		return nil, err
	}
	b := p.outBuf.Bytes()
	return append([]byte(nil), b[:len(b)-4]...), nil
}

// End-to-end echo servers: plain (no deflate), default context takeover,
// no_context_takeover on both sides, and reduced window bits (< 15).
func TestWebSocketDeflateEchoVariants(t *testing.T) {
	cases := []struct {
		name             string
		extResp          string
		wantExt          string
		serverNoTakeover bool
		clientNoTakeover bool
		clientWinBits    int
		expectCompressed bool
	}{
		{
			name:             "no deflate",
			extResp:          "",
			wantExt:          "",
			expectCompressed: false,
		},
		{
			name:             "default context takeover",
			extResp:          "permessage-deflate",
			wantExt:          "permessage-deflate",
			clientWinBits:    15,
			expectCompressed: true,
		},
		{
			name:             "both no_context_takeover",
			extResp:          "permessage-deflate; server_no_context_takeover; client_no_context_takeover",
			wantExt:          "permessage-deflate; server_no_context_takeover; client_no_context_takeover",
			serverNoTakeover: true,
			clientNoTakeover: true,
			clientWinBits:    15,
			expectCompressed: true,
		},
		{
			name:             "server_no_context_takeover only",
			extResp:          "permessage-deflate; server_no_context_takeover",
			wantExt:          "permessage-deflate; server_no_context_takeover",
			serverNoTakeover: true,
			clientWinBits:    15,
			expectCompressed: true,
		},
		{
			name:             "window bits 9",
			extResp:          "permessage-deflate; server_max_window_bits=9; client_max_window_bits=9",
			wantExt:          "permessage-deflate; server_max_window_bits=9; client_max_window_bits=9",
			clientWinBits:    9,
			expectCompressed: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var wireLens []int
			var sawRSV1 []bool
			srv := testDeflateServer(t, tc.extResp, func(r *http.Request, br *bufio.Reader, w io.Writer) {
				pair := &srvFlatePair{
					serverNoTakeover: tc.serverNoTakeover,
					clientNoTakeover: tc.clientNoTakeover,
					clientWinSize:    1 << tc.clientWinBits,
				}
				for {
					f, err := readClientFrame(br)
					if err != nil {
						return
					}
					if f.op == 8 {
						writeServerFrame(w, true, false, 8, f.payload)
						return
					}
					if f.op == 1 || f.op == 2 {
						mu.Lock()
						wireLens = append(wireLens, len(f.payload))
						sawRSV1 = append(sawRSV1, f.rsv1)
						mu.Unlock()
						plain := f.payload
						if f.rsv1 {
							plain, err = pair.inflate(f.payload)
							if err != nil {
								return
							}
						}
						if tc.expectCompressed {
							comp, err := pair.deflate(plain)
							if err != nil {
								return
							}
							if err := writeServerFrame(w, true, true, f.op, comp); err != nil {
								return
							}
						} else {
							if err := writeServerFrame(w, true, false, f.op, plain); err != nil {
								return
							}
						}
					}
				}
			})

			e := netEnv(t, srv.URL+"/", "")
			defer e.W.Close()
			wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/echo"
			e.Run(fmt.Sprintf(`
				var done = false, ext = "", got = [];
				const big = "Hello permessage-deflate world! ".repeat(150);
				const bin = new Uint8Array(2048);
				for (let i = 0; i < bin.length; i++) bin[i] = (i * 7) & 0xff;
				const ws = new WebSocket(%q);
				ws.binaryType = "arraybuffer";
				ws.onopen = () => {
					ext = ws.extensions;
					ws.send(big);
					ws.send(big);
					ws.send(bin);
				};
				ws.onmessage = ev => {
					if (typeof ev.data === "string") {
						got.push("T:" + (ev.data === big));
					} else {
						const u = new Uint8Array(ev.data);
						let ok = u.length === bin.length;
						for (let i = 0; ok && i < u.length; i++) if (u[i] !== bin[i]) ok = false;
						got.push("B:" + ok);
					}
					if (got.length === 3) ws.close(1000, "ok");
				};
				ws.onclose = ev => { done = ev.wasClean + ":" + ev.code; };
			`, wsURL))
			if !e.WaitJS(10*time.Second, `done !== false`) {
				t.Fatalf("timed out; got=%s console=%s", e.String(`JSON.stringify(got)`), e.ConsoleText())
			}
			e.Expect(`ext`, tc.wantExt)
			e.Expect(`got.join(",")`, "T:true,T:true,B:true")
			e.Expect(`done`, "true:1000")

			mu.Lock()
			defer mu.Unlock()
			if len(sawRSV1) != 3 {
				t.Fatalf("server saw %d data frames, want 3", len(sawRSV1))
			}
			for i, r := range sawRSV1 {
				if r != tc.expectCompressed {
					t.Errorf("frame %d RSV1=%v, want %v", i, r, tc.expectCompressed)
				}
			}
			if tc.expectCompressed && !tc.clientNoTakeover && tc.clientWinBits == 15 {
				// 2nd identical text message must shrink under context takeover.
				if wireLens[1] >= wireLens[0] {
					t.Errorf("expected client context takeover shrink: len0=%d len1=%d", wireLens[0], wireLens[1])
				}
			}
			if tc.expectCompressed && tc.clientNoTakeover {
				if wireLens[1] != wireLens[0] {
					t.Errorf("expected identical wire length under client_no_context_takeover: len0=%d len1=%d", wireLens[0], wireLens[1])
				}
			}
		})
	}
}

// Fragmented compressed messages with interleaved Ping/Pong control frames,
// plus uncompressed (RSV1=0) messages mixed into a context-takeover stream.
func TestWebSocketDeflateFragmentedAndInterleavedControl(t *testing.T) {
	var pongPayloads []string
	var mu sync.Mutex
	srv := testDeflateServer(t, "permessage-deflate", func(r *http.Request, br *bufio.Reader, w io.Writer) {
		pair := &srvFlatePair{}
		msg1 := strings.Repeat("fragmented-compressed-payload-alpha-", 20)
		comp1, _ := pair.deflate([]byte(msg1))
		// Split comp1 into 3 fragments, interleaving Ping frames in between.
		p1, p2, p3 := comp1[:len(comp1)/3], comp1[len(comp1)/3:2*len(comp1)/3], comp1[2*len(comp1)/3:]
		writeServerFrame(w, false, true, 1, p1)
		writeServerFrame(w, true, false, 9, []byte("ping-1"))
		writeServerFrame(w, false, false, 0, p2)
		writeServerFrame(w, true, false, 9, []byte("ping-2"))
		writeServerFrame(w, true, false, 0, p3)

		// Send an uncompressed message (RSV1=0) — must not disturb deflate context!
		writeServerFrame(w, true, false, 1, []byte("plain-middle-message"))

		// Send a second compressed message reusing context from msg1 (also fragmented).
		comp2, _ := pair.deflate([]byte(msg1))
		writeServerFrame(w, false, true, 1, comp2[:len(comp2)/2])
		writeServerFrame(w, true, false, 10, []byte("unsolicited-pong"))
		writeServerFrame(w, true, false, 0, comp2[len(comp2)/2:])

		// Read client's pongs and close frame.
		for {
			f, err := readClientFrame(br)
			if err != nil {
				return
			}
			if f.op == 10 {
				if f.rsv1 {
					return // Pong must never have RSV1 set
				}
				mu.Lock()
				pongPayloads = append(pongPayloads, string(f.payload))
				mu.Unlock()
			}
			if f.op == 8 {
				writeServerFrame(w, true, false, 8, f.payload)
				return
			}
		}
	})

	e := netEnv(t, srv.URL+"/", "")
	defer e.W.Close()
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/frag"
	e.Run(fmt.Sprintf(`
		var done = false, got = [];
		const want1 = "fragmented-compressed-payload-alpha-".repeat(20);
		const ws = new WebSocket(%q);
		ws.onmessage = ev => {
			got.push(ev.data);
			if (got.length === 3) ws.close(1000, "done");
		};
		ws.onclose = ev => { done = ev.wasClean + ":" + ev.code; };
	`, wsURL))
	if !e.WaitJS(10*time.Second, `done !== false`) {
		t.Fatalf("timed out; got=%d console=%s", len(e.String(`got.length`)), e.ConsoleText())
	}
	e.Expect(`got.length === 3 && got[0] === want1 && got[1] === "plain-middle-message" && got[2] === want1`, "true")
	e.Expect(`done`, "true:1000")

	mu.Lock()
	defer mu.Unlock()
	if len(pongPayloads) == 0 {
		t.Error("server received no pongs for interleaved pings")
	}
}

// Hostile server sending a permessage-deflate decompression bomb and
// protocol violations (RSV1 on continuation, RSV1 on control, corrupt
// deflate, invalid UTF-8 inside compressed text).
func TestWebSocketDeflateBombAndProtocolErrors(t *testing.T) {
	// Build a 16 MiB zero bomb (~16 KiB compressed, ratio ~1000x).
	var bombBuf bytes.Buffer
	fw, _ := flate.NewWriter(&bombBuf, flate.DefaultCompression)
	fw.Write(make([]byte, 16<<20))
	fw.Flush()
	bombBytes := append([]byte(nil), bombBuf.Bytes()[:bombBuf.Len()-4]...)

	// Build a compressed invalid-UTF-8 text payload.
	var badUTF8Buf bytes.Buffer
	fw2, _ := flate.NewWriter(&badUTF8Buf, flate.DefaultCompression)
	fw2.Write([]byte{0xff, 0xfe, 0xfd})
	fw2.Flush()
	badUTF8Bytes := append([]byte(nil), badUTF8Buf.Bytes()[:badUTF8Buf.Len()-4]...)

	cases := []struct {
		name     string
		send     func(w io.Writer)
		wantCode uint16
	}{
		{
			name: "bomb",
			send: func(w io.Writer) {
				writeServerFrame(w, true, true, 2, bombBytes)
			},
			wantCode: 1009,
		},
		{
			name: "rsv1_continuation",
			send: func(w io.Writer) {
				writeServerFrame(w, false, true, 1, []byte{0x00})
				writeServerFrame(w, true, true, 0, []byte{0x00})
			},
			wantCode: 1002,
		},
		{
			name: "rsv1_ping",
			send: func(w io.Writer) {
				writeServerFrame(w, true, true, 9, []byte("hi"))
			},
			wantCode: 1002,
		},
		{
			name: "corrupt_deflate",
			send: func(w io.Writer) {
				writeServerFrame(w, true, true, 1, []byte("not valid deflate"))
			},
			wantCode: 1007,
		},
		{
			name: "bad_utf8_compressed",
			send: func(w io.Writer) {
				writeServerFrame(w, true, true, 1, badUTF8Bytes)
			},
			wantCode: 1007,
		},
	}

	var before runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			closeCodeCh := make(chan uint16, 1)
			srv := testDeflateServer(t, "permessage-deflate", func(r *http.Request, br *bufio.Reader, w io.Writer) {
				tc.send(w)
				for {
					f, err := readClientFrame(br)
					if err != nil {
						return
					}
					if f.op == 8 && len(f.payload) >= 2 {
						closeCodeCh <- binary.BigEndian.Uint16(f.payload[:2])
						return
					}
				}
			})
			e := netEnv(t, srv.URL+"/", "")
			defer e.W.Close()
			wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/" + tc.name
			e.Run(fmt.Sprintf(`
				var res = "", errs = 0;
				const ws = new WebSocket(%q);
				ws.onerror = () => errs++;
				ws.onclose = ev => { res = ev.wasClean + ":" + ev.code; };
			`, wsURL))
			if !e.WaitJS(10*time.Second, `res !== ""`) {
				t.Fatalf("%s: did not close", tc.name)
			}
			e.Expect(`res`, "false:1006")
			e.Expect(`errs > 0`, "true")
			select {
			case gotCode := <-closeCodeCh:
				if gotCode != tc.wantCode {
					t.Errorf("%s: client close frame code = %d, want %d", tc.name, gotCode, tc.wantCode)
				}
			case <-time.After(2 * time.Second):
				t.Errorf("%s: did not receive client close frame", tc.name)
			}
		})
	}

	var after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&after)
	if d := int64(after.HeapInuse) - int64(before.HeapInuse); d > 32<<20 {
		t.Errorf("heap grew by %d MiB after bomb test", d>>20)
	}
}
