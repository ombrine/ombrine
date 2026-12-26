package webapi

import (
	"bufio"
	"bytes"
	"compress/flate"
	"errors"
	"fmt"
	"io"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"browser/internal/fuzzcheck"
	"browser/netload"
)

func TestWSDeflateCodecTakeoverAndWindowBits(t *testing.T) {
	msg := bytes.Repeat([]byte("The quick brown fox jumps over the lazy dog. 0123456789! "), 40)

	t.Run("context takeover shrinks repeated messages", func(t *testing.T) {
		cfg := netload.WebSocketDeflate{Enabled: true, ServerMaxWindowBits: 15, ClientMaxWindowBits: 15}
		def := newWSDeflater(cfg)
		inf := newWSInflater(cfg)

		c1, err := def.compress(msg)
		if err != nil {
			t.Fatal(err)
		}
		c1Copy := append([]byte(nil), c1...)
		c2, err := def.compress(msg)
		if err != nil {
			t.Fatal(err)
		}
		c2Copy := append([]byte(nil), c2...)
		if len(c2Copy) >= len(c1Copy) {
			t.Errorf("context takeover did not shrink 2nd message: len1=%d len2=%d", len(c1Copy), len(c2Copy))
		}

		out1, _, err := inf.inflate(c1Copy, nil)
		if err != nil || !bytes.Equal(out1, msg) {
			t.Fatalf("inflate 1: err=%v len=%d", err, len(out1))
		}
		out2, _, err := inf.inflate(c2Copy, nil)
		if err != nil || !bytes.Equal(out2, msg) {
			t.Fatalf("inflate 2: err=%v len=%d", err, len(out2))
		}
	})

	t.Run("no_context_takeover resets state between messages", func(t *testing.T) {
		cfg := netload.WebSocketDeflate{
			Enabled:                 true,
			ServerNoContextTakeover: true,
			ClientNoContextTakeover: true,
			ServerMaxWindowBits:     15,
			ClientMaxWindowBits:     15,
		}
		def := newWSDeflater(cfg)
		inf := newWSInflater(cfg)

		c1, err := def.compress(msg)
		if err != nil {
			t.Fatal(err)
		}
		c1Copy := append([]byte(nil), c1...)
		if def.w != nil {
			t.Error("stateless deflater retained persistent flate.Writer")
		}
		c2, err := def.compress(msg)
		if err != nil {
			t.Fatal(err)
		}
		c2Copy := append([]byte(nil), c2...)
		if !bytes.Equal(c1Copy, c2Copy) {
			t.Errorf("no_context_takeover produced different output: len1=%d len2=%d", len(c1Copy), len(c2Copy))
		}
		out1, _, err := inf.inflate(c1Copy, nil)
		if err != nil || !bytes.Equal(out1, msg) {
			t.Fatalf("inflate 1: err=%v", err)
		}
		if len(inf.dict) != 0 {
			t.Errorf("dict retained under server_no_context_takeover: %d", len(inf.dict))
		}
		out2, _, err := inf.inflate(c2Copy, nil)
		if err != nil || !bytes.Equal(out2, msg) {
			t.Fatalf("inflate 2: err=%v", err)
		}
	})

	t.Run("small window bits", func(t *testing.T) {
		for _, bits := range []int{8, 9, 10, 12} {
			cfg := netload.WebSocketDeflate{
				Enabled:             true,
				ServerMaxWindowBits: bits,
				ClientMaxWindowBits: bits,
			}
			def := newWSDeflater(cfg)
			inf := newWSInflater(cfg)
			if !def.huffmanOnly {
				t.Errorf("bits=%d: expected huffmanOnly deflater", bits)
			}
			if inf.winSize != 1<<bits {
				t.Errorf("bits=%d: winSize=%d, want %d", bits, inf.winSize, 1<<bits)
			}
			c1, err := def.compress(msg)
			if err != nil {
				t.Fatalf("bits=%d compress: %v", bits, err)
			}
			if def.w != nil {
				t.Errorf("bits=%d: huffmanOnly deflater retained persistent flate.Writer", bits)
			}
			c1Copy := append([]byte(nil), c1...)
			out1, _, err := inf.inflate(c1Copy, nil)
			if err != nil || !bytes.Equal(out1, msg) {
				t.Fatalf("bits=%d inflate: err=%v len=%d", bits, err, len(out1))
			}
			if len(inf.dict) > 1<<bits {
				t.Errorf("bits=%d: dict grew to %d > %d", bits, len(inf.dict), 1<<bits)
			}
		}
	})

	t.Run("empty message and BFINAL=1", func(t *testing.T) {
		cfg := netload.WebSocketDeflate{Enabled: true, ServerMaxWindowBits: 15, ClientMaxWindowBits: 15}
		def := newWSDeflater(cfg)
		inf := newWSInflater(cfg)
		comp, err := def.compress(nil)
		if err != nil {
			t.Fatal(err)
		}
		out, _, err := inf.inflate(append([]byte(nil), comp...), nil)
		if err != nil || len(out) != 0 {
			t.Fatalf("empty round-trip: err=%v out=%q", err, out)
		}
		// BFINAL=1 compressed message (flate.Writer.Close)
		var b bytes.Buffer
		fw, _ := flate.NewWriter(&b, flate.DefaultCompression)
		fw.Write([]byte("final-block-message"))
		fw.Close()
		out, _, err = inf.inflate(b.Bytes(), nil)
		if err != nil || string(out) != "final-block-message" {
			t.Fatalf("BFINAL=1: err=%v out=%q", err, out)
		}
		// BFINAL=1 with trailing garbage must fail
		withGarbage := append(append([]byte(nil), b.Bytes()...), 0xde, 0xad, 0xbe, 0xef)
		if _, _, err := inf.inflate(withGarbage, nil); !errors.Is(err, errWSDeflateCorrupt) {
			t.Errorf("trailing garbage: err=%v, want errWSDeflateCorrupt", err)
		}
		// Empty wire payload with RSV1=1 is invalid DEFLATE
		if _, _, err := inf.inflate(nil, nil); !errors.Is(err, errWSDeflateCorrupt) {
			t.Errorf("empty payload: err=%v, want errWSDeflateCorrupt", err)
		}
		// BFINAL=1 empty stored block with 4-byte tail stripped (0x01) is valid
		out, _, err = inf.inflate([]byte{0x01}, nil)
		if err != nil || len(out) != 0 {
			t.Fatalf("BFINAL=1 stripped empty stored block: err=%v out=%q", err, out)
		}
		// Truncated BFINAL=1 stored block must not borrow bytes from our synthetic EOF tail
		if _, _, err := inf.inflate([]byte{0x01, 0x05, 0x00, 0xfa, 0xff}, nil); !errors.Is(err, errWSDeflateCorrupt) {
			t.Errorf("truncated BFINAL=1 stored block: err=%v, want errWSDeflateCorrupt", err)
		}
		// Truncated BFINAL=1 fixed-Huffman block (missing final EOB zero bits) must not borrow from wsInflateTail
		if _, _, err := inf.inflate([]byte{0x03}, nil); !errors.Is(err, errWSDeflateCorrupt) {
			t.Errorf("truncated BFINAL=1 huffman block: err=%v, want errWSDeflateCorrupt", err)
		}
	})
}

func TestWSDeflaterTrimScratchAndTakeover(t *testing.T) {
	cfg := netload.WebSocketDeflate{Enabled: true, ServerMaxWindowBits: 15, ClientMaxWindowBits: 15}
	def := newWSDeflater(cfg)
	inf := newWSInflater(cfg)

	// Build a >512 KiB pseudo-random (incompressible) payload so d.buf exceeds wsDeflateMaxScratch.
	big := make([]byte, 512<<10)
	var x uint32 = 0x12345678
	for i := range big {
		x ^= x << 13
		x ^= x >> 17
		x ^= x << 5
		big[i] = byte(x)
	}
	c1, err := def.compress(big)
	if err != nil {
		t.Fatal(err)
	}
	c1Copy := append([]byte(nil), c1...)
	if def.buf.Cap() <= wsDeflateMaxScratch {
		t.Fatalf("expected scratch cap > %d, got %d", wsDeflateMaxScratch, def.buf.Cap())
	}
	def.trimScratch()
	if def.buf.Cap() > wsDeflateMaxScratch {
		t.Fatalf("trimScratch did not release oversized buffer: cap=%d", def.buf.Cap())
	}

	// Verify the persistent flate.Writer still writes to &d.buf and keeps
	// context takeover working after trimScratch replaces d.buf's backing slice.
	// Use a normal message twice (compress/flate's skipLiterals heuristic skips
	// match searches right after a 512 KiB incompressible run until a match resets it).
	msg := bytes.Repeat([]byte("takeover-after-trim-scratch-check-0123456789! "), 40)
	c2, err := def.compress(msg)
	if err != nil {
		t.Fatal(err)
	}
	c2Copy := append([]byte(nil), c2...)
	def.trimScratch()
	c3, err := def.compress(msg)
	if err != nil {
		t.Fatal(err)
	}
	c3Copy := append([]byte(nil), c3...)
	def.trimScratch()
	if len(c3Copy) >= len(c2Copy) {
		t.Errorf("context takeover broken after trimScratch: len2=%d len3=%d", len(c2Copy), len(c3Copy))
	}

	out1, _, err := inf.inflate(c1Copy, nil)
	if err != nil || !bytes.Equal(out1, big) {
		t.Fatalf("inflate 1: err=%v len=%d", err, len(out1))
	}
	out2, _, err := inf.inflate(c2Copy, nil)
	if err != nil || !bytes.Equal(out2, msg) {
		t.Fatalf("inflate 2: err=%v len=%d", err, len(out2))
	}
	out3, _, err := inf.inflate(c3Copy, nil)
	if err != nil || !bytes.Equal(out3, msg) {
		t.Fatalf("inflate 3: err=%v len=%d", err, len(out3))
	}
}

func TestWSInflaterDoesNotPinCompressedInput(t *testing.T) {
	cfg := netload.WebSocketDeflate{Enabled: true, ServerMaxWindowBits: 15, ClientMaxWindowBits: 15}
	def := newWSDeflater(cfg)
	inf := newWSInflater(cfg)

	var freed atomic.Bool
	func() {
		raw := bytes.Repeat([]byte("pin-check-payload-"), 1024)
		comp, err := def.compress(raw)
		if err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, len(comp))
		copy(buf, comp)
		runtime.AddCleanup(&buf[0], func(f *atomic.Bool) { f.Store(true) }, &freed)
		out, _, err := inf.inflate(buf, nil)
		if err != nil || !bytes.Equal(out, raw) {
			t.Fatalf("inflate failed: err=%v len=%d", err, len(out))
		}
	}()

	for i := 0; i < 20 && !freed.Load(); i++ {
		runtime.GC()
		time.Sleep(5 * time.Millisecond)
	}
	runtime.KeepAlive(inf)
	if !freed.Load() {
		t.Fatal("wsInflater retained compressed input slice after inflate returned")
	}
}

func TestWSInflaterBombLimits(t *testing.T) {
	// Compress 8 MiB of zeros (~8 KiB on wire, ratio ~1000x).
	zeros := make([]byte, 8<<20)
	def := newWSDeflater(netload.WebSocketDeflate{Enabled: true, ClientMaxWindowBits: 15})
	bomb, err := def.compress(zeros)
	if err != nil {
		t.Fatal(err)
	}
	bomb = append([]byte(nil), bomb...)
	if len(bomb) > 32<<10 {
		t.Fatalf("unexpected bomb compressed size: %d", len(bomb))
	}

	// Ratio bomb tripped above wsBombMinBytes (4 MiB).
	inf := newWSInflater(netload.WebSocketDeflate{Enabled: true, ServerMaxWindowBits: 15})
	var charged int64
	_, c, err := inf.inflate(bomb, func(k int64) bool { charged += k; return true })
	if !errors.Is(err, errWSDeflateBomb) {
		t.Fatalf("ratio bomb: err=%v, want errWSDeflateBomb", err)
	}
	if c != charged || charged > wsBombMinBytes+2*wsReadChunk {
		t.Errorf("bomb charged %d bytes (expected <= %d)", charged, wsBombMinBytes+2*wsReadChunk)
	}

	// Max message size cap tripped when maxMsg < ratioCap.
	inf2 := newWSInflater(netload.WebSocketDeflate{Enabled: true, ServerMaxWindowBits: 15})
	inf2.maxMsg = 512 << 10
	inf2.bombMin = 1 << 20
	if _, _, err := inf2.inflate(bomb, nil); !errors.Is(err, errWSDeflateTooLarge) {
		t.Fatalf("maxMsg cap: err=%v, want errWSDeflateTooLarge", err)
	}

	// Legitimate highly-compressible message under wsBombMinBytes succeeds.
	smallZeros := make([]byte, 256<<10)
	smallDef := newWSDeflater(netload.WebSocketDeflate{Enabled: true, ClientMaxWindowBits: 15})
	smallComp, err := smallDef.compress(smallZeros)
	if err != nil {
		t.Fatal(err)
	}
	inf3 := newWSInflater(netload.WebSocketDeflate{Enabled: true, ServerMaxWindowBits: 15})
	out, _, err := inf3.inflate(append([]byte(nil), smallComp...), nil)
	if err != nil || len(out) != len(smallZeros) {
		t.Fatalf("small compressible message: err=%v len=%d", err, len(out))
	}
}

func TestReadWSFrameHeaderValidation(t *testing.T) {
	cases := []struct {
		name    string
		raw     []byte
		deflate bool
		wantErr int
	}{
		{"rsv1 without deflate", []byte{0xc1, 0x00}, false, 1002},
		{"rsv1 with deflate", []byte{0xc1, 0x00}, true, 0},
		{"rsv1 on continuation", []byte{0xc0, 0x00}, true, 1002},
		{"rsv1 on ping", []byte{0xc9, 0x00}, true, 1002},
		{"rsv1 on close", []byte{0xc8, 0x00}, true, 1002},
		{"rsv2", []byte{0xa1, 0x00}, true, 1002},
		{"rsv3", []byte{0x91, 0x00}, true, 1002},
		{"reserved opcode 3", []byte{0x83, 0x00}, true, 1002},
		{"reserved control opcode 11", []byte{0x8b, 0x00}, true, 1002},
		{"masked server frame", []byte{0x81, 0x80}, true, 1002},
		{"fragmented ping", []byte{0x09, 0x00}, true, 1002},
		{"oversized ping", []byte{0x89, 126, 0, 126}, true, 1002},
		{"64-bit length MSB set", []byte{0x82, 127, 0x80, 0, 0, 0, 0, 0, 0, 1}, true, 1002},
		{"length exceeds maxMsg", []byte{0x82, 127, 0, 0, 0, 0, 0x05, 0, 0, 0}, true, 1009},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			br := bufio.NewReader(bytes.NewReader(tc.raw))
			_, _, _, _, protoErr, ioErr := readWSFrameHeader(br, tc.deflate, wsMaxMessage)
			if ioErr != nil {
				t.Fatalf("unexpected ioErr: %v", ioErr)
			}
			if protoErr != tc.wantErr {
				t.Errorf("protoErr=%d, want %d", protoErr, tc.wantErr)
			}
		})
	}
}

// BenchmarkWSDeflate measures compression ratio and throughput on a
// realistic sequence of JSON chat/event messages.
func BenchmarkWSDeflate(b *testing.B) {
	const batch = 32
	msgs := make([][]byte, batch)
	var rawTotal int64
	for i := range msgs {
		msgs[i] = []byte(fmt.Sprintf(
			`{"type":"message.create","channel_id":"1048576234","seq":%d,"author":{"id":"88412","username":"alice","roles":["member","eng"]},"content":"Status update #%d: build green on linux/amd64, latency p95=18ms, queued=0","ts":17351424%02d}`,
			i, i, i%60,
		))
		rawTotal += int64(len(msgs[i]))
	}
	for _, tc := range []struct {
		name string
		cfg  netload.WebSocketDeflate
	}{
		{"takeover", netload.WebSocketDeflate{Enabled: true, ServerMaxWindowBits: 15, ClientMaxWindowBits: 15}},
		{"no_takeover", netload.WebSocketDeflate{Enabled: true, ServerNoContextTakeover: true, ClientNoContextTakeover: true, ServerMaxWindowBits: 15, ClientMaxWindowBits: 15}},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.SetBytes(rawTotal)
			var wireTotal int64
			for b.Loop() {
				def := newWSDeflater(tc.cfg)
				inf := newWSInflater(tc.cfg)
				var wire int64
				for _, m := range msgs {
					comp, err := def.compress(m)
					if err != nil {
						b.Fatal(err)
					}
					wire += int64(len(comp))
					out, _, err := inf.inflate(comp, nil)
					if err != nil || len(out) != len(m) {
						b.Fatalf("inflate err=%v len=%d", err, len(out))
					}
					def.trimScratch()
				}
				wireTotal = wire
			}
			b.ReportMetric(float64(wireTotal)/float64(rawTotal)*100, "%wire")
		})
	}
}

// FuzzWSFrameAndInflate fuzzes the WebSocket frame header parser,
// fragment reassembly, and permessage-deflate inflater directly in
// memory under fuzzcheck bounds.
func FuzzWSFrameAndInflate(f *testing.F) {
	// Valid compressed text frame ("hello")
	def := newWSDeflater(netload.WebSocketDeflate{Enabled: true, ClientMaxWindowBits: 15})
	helloComp, _ := def.compress([]byte("hello world hello world"))
	f1 := append([]byte{0xc1, byte(len(helloComp))}, helloComp...)
	f.Add(f1, uint8(0))
	// Fragmented compressed message with interleaved ping
	if len(helloComp) > 4 {
		var frag []byte
		frag = append(frag, 0x41, 2)
		frag = append(frag, helloComp[:2]...)
		frag = append(frag, 0x89, 2, 'p', 'i') // ping
		frag = append(frag, 0x80, byte(len(helloComp)-2))
		frag = append(frag, helloComp[2:]...)
		f.Add(frag, uint8(1))
	}
	// Invalid RSV1 on continuation and control frames
	f.Add([]byte{0x41, 1, 0x00, 0xc0, 1, 0x00}, uint8(2))
	f.Add([]byte{0xc9, 0x00}, uint8(3))
	// Decompression bomb seed
	zeros := make([]byte, 2<<20)
	bombComp, _ := def.compress(zeros)
	bombFrame := []byte{0xc2, 126, byte(len(bombComp) >> 8), byte(len(bombComp))}
	bombFrame = append(bombFrame, bombComp...)
	f.Add(bombFrame, uint8(4))
	// Raw corrupt deflate payload
	f.Add([]byte("\xc1\x05hello"), uint8(5))
	f.Add([]byte("\xc1\x01\x00\xc1\x00"), uint8(6))
	f.Add([]byte(strings.Repeat("\x00\x00", 2048)), uint8(7))

	f.Fuzz(func(t *testing.T, stream []byte, mode uint8) {
		if len(stream) > 64<<10 {
			return
		}
		fuzzcheck.Run(t, func() {
			defl := netload.WebSocketDeflate{
				Enabled:                 mode&1 == 0,
				ServerNoContextTakeover: mode&2 != 0,
				ServerMaxWindowBits:     8 + int((mode>>2)&7), // 8..15
			}
			const fuzzMaxMsg = 1 << 20
			inf := newWSInflater(defl)
			inf.maxMsg = fuzzMaxMsg
			inf.bombMin = 128 << 10
			inf.bombRatio = 50

			br := bufio.NewReader(bytes.NewReader(stream))
			var msg []byte
			var msgOp byte
			var msgComp bool
			emptyFrames := 0
			for frames := 0; frames < 2048; frames++ {
				fin, rsv1, op, n, protoErr, ioErr := readWSFrameHeader(br, defl.Enabled, fuzzMaxMsg)
				if ioErr != nil || protoErr != 0 {
					return
				}
				if op >= 8 {
					if _, err := io.CopyN(io.Discard, br, int64(n)); err != nil {
						return
					}
					if op == 8 {
						return
					}
					continue
				}
				if op == 0 && msgOp == 0 || op != 0 && msgOp != 0 {
					return
				}
				if uint64(len(msg))+n > fuzzMaxMsg {
					return
				}
				if op == 0 && !fin && n == 0 {
					emptyFrames++
					if emptyFrames > wsMaxEmptyFrames {
						return
					}
				}
				if n > 0 {
					off := len(msg)
					buf := make([]byte, off+int(n))
					copy(buf, msg)
					if _, err := io.ReadFull(br, buf[off:]); err != nil {
						return
					}
					msg = buf
				}
				if op != 0 {
					msgOp = op
					msgComp = rsv1
				}
				if !fin {
					continue
				}
				data, comp := msg, msgComp
				msg, msgOp, msgComp, emptyFrames = nil, 0, false, 0
				if comp {
					out, _, err := inf.inflate(data, nil)
					if err != nil {
						return
					}
					if int64(len(out)) > fuzzMaxMsg {
						t.Fatalf("inflated size %d > max %d", len(out), fuzzMaxMsg)
					}
				}
			}
		}, stream, mode)
	})
}
