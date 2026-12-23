package rtp

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"io"
	"os"
	"path/filepath"
	"sort"
	"testing"

	"browser/media"
	"browser/media/codec/video"
	_ "browser/media/codec/video/av1"
	"browser/media/codec/video/h264"
	_ "browser/media/codec/video/vp8"
	_ "browser/media/codec/video/vp9"
)

// Conformance against Chromium: testdata/rtc/pcap/chromium-<ver>-<codec>.rtp.gz
// hold clear RTP/RTCP packets of a Chromium-to-Chromium call with fake
// devices, captured with --force-fieldtrials=WebRTC-Debugging-RtpDump/Enabled/
// (the "# RTP_DUMP" lines of the verbose log: packets before SRTP protect
// and after unprotect). Format: gzip of "RTPDUMP1\n<codec>\n" then records
// of direction ('O' sent by the logging peer, 'I' received), a big-endian
// uint16 length and the packet. Each file keeps the first 140 packets per
// payload type and direction (40 for audio) and up to 400 RTCP packets.
// Payload types are those of testdata/rtc/sdp/chromium-156-*: Opus 111,
// VP8 96, VP9 98, H.264 102, AV1 45, RED 118 (with ULPFEC 120 inside),
// RTX 97/99/103/46/119. Extension ids: 1 audio level, 2 abs-send-time,
// 3 transport-cc, 4 mid.

type capRec struct {
	dir byte
	b   []byte
}

func loadCapture(t *testing.T, path string) (string, []capRec) {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	r := bufio.NewReader(z)
	magic, _ := r.ReadString('\n')
	codec, _ := r.ReadString('\n')
	if magic != "RTPDUMP1\n" {
		t.Fatalf("%s: bad magic", path)
	}
	var recs []capRec
	for {
		var h [3]byte
		if _, err := io.ReadFull(r, h[:]); err != nil {
			break
		}
		b := make([]byte, binary.BigEndian.Uint16(h[1:]))
		if _, err := io.ReadFull(r, b); err != nil {
			t.Fatal(err)
		}
		recs = append(recs, capRec{h[0], b})
	}
	return codec[:len(codec)-1], recs
}

var chromiumPT = map[string]uint8{"vp8": 96, "vp9": 98, "h264": 102, "av1": 45}

const (
	chromiumRED    = 118
	chromiumULPFEC = 120
	chromiumOpus   = 111
)

type mediaPkt struct {
	h       Header
	payload []byte
	raw     []byte // packet as protected by FEC (RED stripped)
}

func TestChromiumCaptures(t *testing.T) {
	files, _ := filepath.Glob("../../testdata/rtc/pcap/chromium-*.rtp.gz")
	if len(files) == 0 {
		t.Skip("no captures")
	}
	for _, path := range files {
		codec, recs := loadCapture(t, path)
		t.Run(codec, func(t *testing.T) { checkCapture(t, codec, recs) })
	}
}

func checkCapture(t *testing.T, codec string, recs []capRec) {
	var ids ExtensionMap
	ids.Set(1, ExtAudioLevel)
	ids.Set(2, ExtAbsSendTime)
	ids.Set(3, ExtTransportCC)
	ids.Set(4, ExtMID)
	pt := chromiumPT[codec]
	streams := map[uint32][]mediaPkt{} // video media packets per SSRC
	var nRTP, nRED, nFEC, nRTX, nAudio int
	fecs := map[uint32][][]byte{}
	for _, r := range recs {
		b := r.b
		if b[1] >= 192 && b[1] <= 223 {
			continue // RTCP: see the rtcp package's test
		}
		var h Header
		if err := h.Unmarshal(b); err != nil {
			t.Fatalf("RTP header: %v (%x)", err, b[:min(len(b), 32)])
		}
		nRTP++
		// The header re-marshals to the same bytes.
		out := make([]byte, h.MarshalSize())
		if _, err := h.MarshalTo(out); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(out, b[:h.PayloadOffset]) {
			t.Fatalf("header round trip\n got %x\nwant %x", out, b[:h.PayloadOffset])
		}
		if v := ids.Lookup(&h, ExtAbsSendTime); v != nil {
			if _, ok := ParseAbsSendTime(v); !ok {
				t.Fatalf("abs-send-time %x", v)
			}
		}
		if v := ids.Lookup(&h, ExtTransportCC); v != nil {
			if _, _, _, ok := ParseTransportSeq(v); !ok {
				t.Fatalf("transport seq %x", v)
			}
		}
		if v := ids.Lookup(&h, ExtMID); v != nil && !ValidMID(TrimSDES(v)) {
			t.Fatalf("mid %q", v)
		}
		payload := h.Payload(b)
		switch {
		case h.PayloadType == chromiumOpus:
			nAudio++
			if _, _, ok := ParseAudioLevel(ids.Lookup(&h, ExtAudioLevel)); !ok {
				t.Fatal("audio packet without audio level")
			}
		case h.PayloadType == pt:
			streams[h.SSRC] = append(streams[h.SSRC], mediaPkt{h: h.Clone(), payload: payload, raw: b})
		case h.PayloadType == chromiumRED:
			nRED++
			err := ParseRED(payload, func(blk REDBlock) {
				switch blk.PT {
				case pt:
					// The FEC-protected form: the RTP header with the media
					// payload type and the RED header removed.
					mh := h.Clone()
					mh.PayloadType = pt
					mh.PaddingLen = 0
					raw, _ := AppendPacket(nil, &mh, blk.Data)
					streams[h.SSRC] = append(streams[h.SSRC], mediaPkt{h: mh, payload: blk.Data, raw: raw})
				case chromiumULPFEC:
					nFEC++
					if _, err := ParseULPFEC(blk.Data); err != nil {
						t.Fatalf("ULPFEC: %v", err)
					}
					fecs[h.SSRC] = append(fecs[h.SSRC], append([]byte(nil), blk.Data...))
				default:
					t.Fatalf("RED block PT %d", blk.PT)
				}
			})
			if err != nil {
				t.Fatalf("RED: %v", err)
			}
		default: // RTX (retransmissions and padding-only probes)
			nRTX++
			if _, _, err := ParseRTX(payload); err != nil && len(payload) > 0 {
				t.Fatalf("RTX: %v", err)
			}
		}
	}
	if len(streams) == 0 {
		t.Fatal("no video stream")
	}
	frames, decoded, keyW, keyH := 0, 0, 0, 0
	for ssrc, pkts := range streams {
		sort.Slice(pkts, func(i, j int) bool {
			return int16(pkts[i].h.SequenceNumber-pkts[j].h.SequenceNumber) < 0
		})
		d, err := NewDepacketizer(codec, nil)
		if err != nil {
			t.Fatal(err)
		}
		rp := newRepacketizer(t, codec)
		dec := video.New(codec)
		var h264v *h264.Validator
		if codec == CodecH264 {
			h264v = h264.NewValidator(h264.Limits{}) // no software decoder: validate the access units
		}
		var frame []byte
		inFrame, key := false, false
		var prevSeq uint16
		for i, p := range pkts {
			if i > 0 && p.h.SequenceNumber == prevSeq {
				continue // duplicate (RED and plain copies)
			}
			if i > 0 && p.h.SequenceNumber != prevSeq+1 {
				inFrame = false // gap in the capture window
			}
			prevSeq = p.h.SequenceNumber
			info, err := d.Push(&p.h, p.payload)
			if err != nil {
				t.Fatalf("ssrc %x seq %d: depacketize: %v", ssrc, p.h.SequenceNumber, err)
			}
			if info.StartOfFrame {
				frame, inFrame, key = frame[:0], true, info.Key
				if info.Width > 0 && keyW == 0 {
					keyW, keyH = info.Width, info.Height
				}
			}
			if !inFrame {
				continue
			}
			frame = append(frame, info.Payload...)
			if info.EndOfPicture {
				frames++
				inFrame = false
				rp.check(t, frame, key, p.h.Timestamp)
				if h264v != nil {
					au, err := h264v.Parse(frame, h264.AnnexB)
					if err != nil || !au.HasPicture() {
						t.Fatalf("ssrc %x: H.264 access unit %d (%d bytes, key %v) rejected: %v", ssrc, frames, len(frame), key, err)
					}
					if w, h := au.SPS.CodedSize(); keyW > 0 && (w < keyW || h < keyH || w-keyW >= 16 || h-keyH >= 16) {
						t.Errorf("SPS coded size %dx%d, ParseH264SPSSize said %dx%d", w, h, keyW, keyH)
					}
					decoded++
				}
				if dec != nil {
					out, err := dec.Decode(media.Sample{Data: frame, Key: key})
					if err != nil {
						t.Fatalf("ssrc %x: %s decoder rejected frame %d (%d bytes, key %v): %v", ssrc, codec, frames, len(frame), key, err)
					}
					for _, f := range out {
						if keyW > 0 && (f.Width != keyW || f.Height != keyH) {
							t.Errorf("decoded %dx%d, descriptor said %dx%d", f.Width, f.Height, keyW, keyH)
						}
						decoded++
					}
				}
			}
		}
		if dec != nil {
			dec.Close()
		}
		// FEC: every recoverable packet rebuilt from the capture matches
		// the real one.
		if fl := fecs[ssrc]; len(fl) > 0 {
			bySeq := map[uint16][]byte{}
			for _, p := range pkts {
				bySeq[p.h.SequenceNumber] = p.raw
			}
			for _, fec := range fl {
				f, _ := ParseULPFEC(fec)
				for drop := uint16(0); drop < 48; drop++ {
					if !f.Protects(f.SNBase + drop) {
						continue
					}
					want, ok := bySeq[f.SNBase+drop]
					if !ok {
						continue
					}
					r := &FECReceiver{SSRC: ssrc}
					complete := true
					for i := uint16(0); i < 48; i++ {
						if i == drop || !f.Protects(f.SNBase+i) {
							continue
						}
						p, ok := bySeq[f.SNBase+i]
						if !ok {
							complete = false
							break
						}
						r.AddMedia(p, nil)
					}
					if !complete {
						continue
					}
					var got []byte
					_ = r.AddFEC(fec, func(b []byte) { got = append([]byte(nil), b...) })
					if !bytes.Equal(got, want) {
						t.Fatalf("ULPFEC recovery of seq %d\n got %x\nwant %x", f.SNBase+drop, got[:min(40, len(got))], want[:min(40, len(want))])
					}
				}
			}
		}
	}
	t.Logf("%s: %d RTP packets (%d audio, %d RED, %d ULPFEC, %d RTX), %d video streams, %d complete frames, %d decoded or validated, key frame %dx%d",
		codec, nRTP, nAudio, nRED, nFEC, nRTX, len(streams), frames, decoded, keyW, keyH)
	if frames == 0 {
		t.Fatal("no complete frame")
	}
	if decoded == 0 && (codec == CodecH264 || video.New(codec) != nil) {
		t.Fatal("nothing decoded")
	}
}

// repacketizer payloads each reassembled Chromium frame with our payloader
// and depacketizes it again: the result must equal the frame (as NAL units
// for H.264, whose start-code lengths may differ).
type repacketizer struct {
	codec string
	pay   Payloader
	dep   Depacketizer
	seq   uint16
	buf   []byte
}

func newRepacketizer(t *testing.T, codec string) *repacketizer {
	pay, err := NewPayloader(codec, nil)
	if err != nil {
		t.Fatal(err)
	}
	dep, err := NewDepacketizer(codec, nil)
	if err != nil {
		t.Fatal(err)
	}
	return &repacketizer{codec: codec, pay: pay, dep: dep}
}

func (r *repacketizer) check(t *testing.T, frame []byte, key bool, ts uint32) {
	t.Helper()
	r.buf = r.buf[:0]
	var perr error
	r.pay.Payload(&Unit{Data: frame, Key: key, Timestamp: ts}, 1200, func(payload []byte, marker bool) {
		h := Header{PayloadType: 96, SequenceNumber: r.seq, Timestamp: ts, Marker: marker}
		r.seq++
		info, err := r.dep.Push(&h, payload)
		if err != nil && perr == nil {
			perr = err
		}
		r.buf = append(r.buf, info.Payload...)
	})
	if perr != nil {
		t.Fatalf("%s: re-depacketize our packets: %v", r.codec, perr)
	}
	if r.codec == CodecH264 {
		var fa, fb [][]byte
		SplitAnnexB(frame, func(n []byte) {
			if len(n) > 0 && n[0]&0x1F != 9 { // AUDs are dropped by design
				fa = append(fa, n)
			}
		})
		SplitAnnexB(r.buf, func(n []byte) { fb = append(fb, n) })
		if len(fa) != len(fb) {
			t.Fatalf("H.264 repacketized: %d NAL units, want %d", len(fb), len(fa))
		}
		for i := range fa {
			if !bytes.Equal(fa[i], fb[i]) {
				t.Fatalf("H.264 repacketized NAL %d differs", i)
			}
		}
		return
	}
	if !bytes.Equal(r.buf, frame) {
		t.Fatalf("%s repacketized frame differs: %d bytes, want %d", r.codec, len(r.buf), len(frame))
	}
}
