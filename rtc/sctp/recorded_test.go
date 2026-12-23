package sctp

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// The testdata/chromium-*.bin files are the first SCTP packets Chromium
// 156 (dcSCTP) sent in the interop test of rtc/datachannel (2-byte length
// prefixed): INIT, INIT ACK, COOKIE ECHO, COOKIE ACK, then DCEP and data.
func recorded(t *testing.T) map[string][][]byte {
	files, _ := filepath.Glob("testdata/chromium-*.bin")
	if len(files) == 0 {
		t.Skip("no recordings")
	}
	out := map[string][][]byte{}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for len(b) >= 2 {
			n := int(binary.BigEndian.Uint16(b))
			out[f] = append(out[f], b[2:2+n])
			b = b[2+n:]
		}
	}
	return out
}

func TestRecordedChromiumPackets(t *testing.T) {
	for f, pkts := range recorded(t) {
		var sawInit, sawData bool
		for i, b := range pkts {
			if !checksumOK(b) {
				t.Fatalf("%s packet %d: bad CRC32c", f, i)
			}
			p, err := parsePacket(b, nil)
			if err != nil {
				t.Fatalf("%s packet %d: %v", f, i, err)
			}
			for _, c := range p.chunks {
				switch c.typ {
				case ctInit, ctInitAck:
					in, err := parseInit(c.value)
					if err != nil {
						t.Fatalf("%s: INIT: %v", f, err)
					}
					if !in.forwardTSN || !in.reconfig || in.numOut != 65535 || in.numIn != 65535 || in.arwnd == 0 {
						t.Fatalf("%s: INIT parameters %+v", f, in)
					}
					if c.typ == ctInitAck && len(in.cookie) == 0 {
						t.Fatalf("%s: INIT ACK without cookie", f)
					}
					sawInit = true
				case ctData, ctIData:
					d, err := parseData(c)
					if err != nil || len(d.data) == 0 {
						t.Fatalf("%s: DATA: %v", f, err)
					}
					sawData = true
				case ctSack:
					if _, err := parseSack(c.value, nil); err != nil {
						t.Fatalf("%s: SACK: %v", f, err)
					}
				}
			}
		}
		if !sawInit || !sawData {
			t.Fatalf("%s: init %v data %v", f, sawInit, sawData)
		}
	}
}

// TestRecordedChromiumInit answers Chromium's INIT and checks the
// association it creates from our cookie adopts Chromium's parameters.
func TestRecordedChromiumInit(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	for f, pkts := range recorded(t) {
		a := New(Config{Rand: newRand(3), EnableInterleaving: true})
		a.HandlePacket(now, pkts[0])
		out, _ := a.Poll(now)
		if len(out) != 1 {
			t.Fatalf("%s: %d packets in answer to INIT", f, len(out))
		}
		p, err := parsePacket(out[0], nil)
		if err != nil || p.chunks[0].typ != ctInitAck {
			t.Fatalf("%s: answer %v %v", f, err, p.chunks)
		}
		ack, _ := parseInit(p.chunks[0].value)
		// Echo our cookie as Chromium would (its verification tag is our
		// initiate tag).
		w := newPacketWriter(5000, 5000, ack.initiateTag, 256)
		off := w.beginChunk(ctCookieEcho, 0)
		w.bytes(ack.cookie)
		w.endChunk(off)
		a.HandlePacket(now, w.finish(false))
		if !a.Connected() {
			t.Fatalf("%s: not established from our cookie", f)
		}
		in, _ := parseInit(mustChunk(t, pkts[0]).value)
		if a.peerTag != in.initiateTag || a.useIData != in.idata || !a.useForwardTSN || !a.useReconfig {
			t.Fatalf("%s: adopted tag %x idata %v", f, a.peerTag, a.useIData)
		}
	}
}

func mustChunk(t *testing.T, b []byte) chunk {
	p, err := parsePacket(b, nil)
	if err != nil {
		t.Fatal(err)
	}
	return p.chunks[0]
}
