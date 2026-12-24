package pc_test

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/internal/rtctest/fake"
	"browser/internal/rtctest/vnet"
	"browser/media/mstream"
	"browser/rtc/pc"
	"browser/rtc/pc/pctest"
	"browser/rtc/rtp"
)

// tapTransport records the SSRC and rid extension of every RTP packet a
// peer sends.
type tapTransport struct {
	*pctest.Transport
	ridExt, rridExt uint8

	mu      sync.Mutex
	packets map[uint32]int
	rids    map[uint32]string
}

func (t *tapTransport) WriteRTP(pkt []byte) error {
	var h rtp.Header
	if h.Unmarshal(pkt) == nil {
		t.mu.Lock()
		t.packets[h.SSRC]++
		if v := h.GetExtension(t.ridExt); v != nil {
			t.rids[h.SSRC] = string(v)
		} else if v := h.GetExtension(t.rridExt); v != nil {
			t.rids[h.SSRC] = "rtx-" + string(v)
		}
		t.mu.Unlock()
	}
	return t.Transport.WriteRTP(pkt)
}

// counts returns packets per rid.
func (t *tapTransport) counts() map[string]int {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := map[string]int{}
	for ssrc, n := range t.packets {
		out[t.rids[ssrc]] += n
	}
	return out
}

func outboundByRID(t *testing.T, p *pc.PeerConnection) map[string]map[string]any {
	t.Helper()
	var r pc.Report
	got := false
	p.GetStats(nil, func(rep pc.Report) { r, got = rep, true })
	if !got {
		t.Fatal("GetStats did not complete inline")
	}
	out := map[string]map[string]any{}
	for _, s := range r.Stats {
		if s.Type == "outbound-rtp" && s.Fields["kind"] == "video" {
			rid, _ := s.Fields["rid"].(string)
			out[rid] = s.Fields
		}
	}
	return out
}

var errNotDone = errors.New("not done")

// TestSimulcastSend: three rids are offered, accepted by the answer and
// sent as three RTP streams carrying their rid, each scaled down (1/4,
// 1/2, 1); on a narrow link the congestion controller pauses the top
// layers and keeps the bottom one.
func TestSimulcastSend(t *testing.T) {
	for _, tc := range []struct {
		name string
		link vnet.LinkConfig
	}{
		{"open", vnet.LinkConfig{Delay: 20 * time.Millisecond}},
		{"narrow", vnet.LinkConfig{Delay: 20 * time.Millisecond, BandwidthBps: 250_000, QueueBytes: 30_000}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setupFake()
			clk := vnet.NewClock(time.Unix(1_800_000_000, 0))
			ta, tb, _ := pctest.NewTransportPair(clk, tc.link, 3)
			tap := &tapTransport{Transport: ta, packets: map[uint32]int{}, rids: map[uint32]string{}}
			w := &world{clk: clk, ta: ta, tb: tb}
			a, b := w.peer(t, tap, probeFake), w.peer(t, tb, probeFake)
			vs := fake.NewVideoSource(clk, 320, 240, 30)
			tr, err := a.AddTransceiver(mstream.Video, mstream.NewTrack(vs), pc.TransceiverInit{Direction: "sendonly",
				SendEncodings: []pc.Encoding{{RID: "q", Active: true}, {RID: "h", Active: true}, {RID: "f", Active: true}}})
			must(t, err)
			// Our answers do not accept simulcast (as Chromium's); an SFU's
			// do: add the rids as recv to the answer a sees.
			off := offer(t, a)
			must(t, setLocal(a, "offer", off))
			must(t, setRemote(b, "offer", off))
			ans := answer(t, b)
			must(t, setLocal(b, "answer", ans))
			if _, ok := parse(t, ans).Media[0].Simulcast(); ok {
				t.Fatalf("answer accepts simulcast:\n%s", ans)
			}
			sfu := strings.Replace(ans, "a=rtcp-mux\r\n",
				"a=rtcp-mux\r\na=rid:q recv\r\na=rid:h recv\r\na=rid:f recv\r\na=simulcast:recv q;h;f\r\n", 1)
			must(t, setRemote(a, "answer", sfu))
			for _, x := range parse(t, off).Media[0].Extmaps() {
				switch x.URI {
				case "urn:ietf:params:rtp-hdrext:sdes:rtp-stream-id":
					tap.ridExt = uint8(x.ID)
				case "urn:ietf:params:rtp-hdrext:sdes:repaired-rtp-stream-id":
					tap.rridExt = uint8(x.ID)
				}
			}
			if tap.ridExt == 0 || tap.rridExt == 0 {
				t.Fatalf("no rid extension offered:\n%s", off)
			}
			vs.Start()
			for i := 0; i < 2000; i++ { // 20 s
				clk.Advance(10 * time.Millisecond)
			}
			before := tap.counts()
			for i := 0; i < 500; i++ { // 5 s
				clk.Advance(10 * time.Millisecond)
			}
			after := tap.counts()
			st := outboundByRID(t, a.PeerConnection)
			wantW := map[string]int{"q": 80, "h": 160, "f": 320}
			for _, rid := range []string{"q", "h", "f"} {
				f := st[rid]
				t.Logf("%s: %d packets in 5 s, width %v target %v", rid, after[rid]-before[rid], f["frameWidth"], f["targetBitrate"])
				if f == nil {
					t.Fatalf("no outbound-rtp for rid %s: %v", rid, st)
				}
				if f["frameWidth"] != wantW[rid] {
					t.Errorf("rid %s width %v, want %d", rid, f["frameWidth"], wantW[rid])
				}
			}
			if n := after[""]; n != 0 {
				t.Errorf("%d packets without a rid", n)
			}
			sent := func(rid string) int { return after[rid] - before[rid] }
			switch tc.name {
			case "open":
				for _, rid := range []string{"q", "h", "f"} {
					if sent(rid) < 100 {
						t.Errorf("rid %s sent %d packets in 5 s", rid, sent(rid))
					}
				}
				// setParameters active=false stops the top layer
				sp := tr.Sender().Parameters()
				sp.Encodings[2].Active = false
				var perr error = errNotDone
				tr.Sender().SetParameters(sp, func(e error) { perr = e })
				must(t, perr)
				for i := 0; i < 100; i++ {
					clk.Advance(10 * time.Millisecond)
				}
				c0 := tap.counts()
				for i := 0; i < 300; i++ {
					clk.Advance(10 * time.Millisecond)
				}
				c1 := tap.counts()
				if n := c1["f"] - c0["f"]; n != 0 {
					t.Errorf("inactive layer sent %d packets in 3 s", n)
				}
				if n := c1["h"] - c0["h"]; n < 60 {
					t.Errorf("layer h sent %d packets in 3 s after f was disabled", n)
				}
			case "narrow":
				if sent("q") < 100 {
					t.Errorf("bottom layer sent %d packets in 5 s", sent("q"))
				}
				if sent("f") > 20 {
					t.Errorf("top layer sent %d packets in 5 s on a 250 kb/s link", sent("f"))
				}
			}
		})
	}
}

// TestSimulcastNotAccepted: an answer without a=simulcast (Chromium's, or
// ours) leaves one plain stream for encodings[0], unscaled and without a
// rid.
func TestSimulcastNotAccepted(t *testing.T) {
	setupFake()
	clk := vnet.NewClock(time.Unix(1_800_000_000, 0))
	ta, tb, _ := pctest.NewTransportPair(clk, vnet.LinkConfig{Delay: 10 * time.Millisecond}, 4)
	tap := &tapTransport{Transport: ta, packets: map[uint32]int{}, rids: map[uint32]string{}, ridExt: 10, rridExt: 11}
	w := &world{clk: clk, ta: ta, tb: tb}
	a, b := w.peer(t, tap, probeFake), w.peer(t, tb, probeFake)
	vs := fake.NewVideoSource(clk, 320, 240, 30)
	_, err := a.AddTransceiver(mstream.Video, mstream.NewTrack(vs), pc.TransceiverInit{Direction: "sendonly",
		SendEncodings: []pc.Encoding{{RID: "q", Active: true}, {RID: "f", Active: true}}})
	must(t, err)
	negotiate(t, a, b)
	sink := &fake.FrameSink{}
	if len(b.o.tracks) != 1 {
		t.Fatalf("ontrack %d", len(b.o.tracks))
	}
	b.o.tracks[0].Receiver().Track().AddVideoSink(sink)
	vs.Start()
	for i := 0; i < 300; i++ {
		clk.Advance(10 * time.Millisecond)
	}
	c := tap.counts()
	st := outboundByRID(t, a.PeerConnection)
	if len(st) != 1 || st[""] == nil || st[""]["frameWidth"] != 320 {
		t.Fatalf("outbound %v", st)
	}
	if len(c) != 1 || c[""] < 80 {
		t.Fatalf("packets by rid %v", c)
	}
	if sink.Count() < 75 {
		t.Fatalf("received %d frames of ~90", sink.Count())
	}
}

// mungeSIM adds SSRC simulcast to the first video m-section the way
// lib-jitsi-meet does: the primary SSRC (from the FID group) plus n-1 new
// layers, each with an RTX partner, in a=ssrc-group:SIM order low to high.
func mungeSIM(t *testing.T, offer string, n int) (string, []uint32) {
	t.Helper()
	var primary, primaryRTX uint32
	var cname, msid string
	lines := strings.Split(offer, "\r\n")
	video := false
	for _, l := range lines {
		if strings.HasPrefix(l, "m=") {
			video = strings.HasPrefix(l, "m=video")
		}
		if !video {
			continue
		}
		if strings.HasPrefix(l, "a=ssrc-group:FID ") {
			fmt.Sscanf(l, "a=ssrc-group:FID %d %d", &primary, &primaryRTX)
		}
		if strings.HasPrefix(l, "a=ssrc:") && strings.Contains(l, " cname:") {
			cname = l[strings.Index(l, " cname:")+7:]
		}
		if strings.HasPrefix(l, "a=ssrc:") && strings.Contains(l, " msid:") {
			msid = l[strings.Index(l, " msid:")+6:]
		}
	}
	if primary == 0 {
		t.Fatalf("no FID group in the offer:\n%s", offer)
	}
	sim := []uint32{primary}
	rtx := []uint32{primaryRTX}
	for i := 1; i < n; i++ {
		sim = append(sim, 1000+uint32(i))
		rtx = append(rtx, 2000+uint32(i))
	}
	var add []string
	ids := make([]string, n)
	for i := range sim {
		ids[i] = fmt.Sprint(sim[i])
	}
	add = append(add, "a=ssrc-group:SIM "+strings.Join(ids, " "))
	for i := 1; i < n; i++ {
		add = append(add, fmt.Sprintf("a=ssrc-group:FID %d %d", sim[i], rtx[i]))
		for _, id := range []uint32{sim[i], rtx[i]} {
			add = append(add, fmt.Sprintf("a=ssrc:%d cname:%s", id, cname), fmt.Sprintf("a=ssrc:%d msid:%s", id, msid))
		}
	}
	var out []string
	video = false
	done := false
	for _, l := range lines {
		if strings.HasPrefix(l, "m=") {
			video = strings.HasPrefix(l, "m=video")
		}
		if video && !done && strings.HasPrefix(l, "a=ssrc-group:FID ") {
			out = append(out, add...)
			done = true
		}
		out = append(out, l)
	}
	return strings.Join(out, "\r\n"), sim
}

// TestSSRCSimulcast: a local description munged with a=ssrc-group:SIM
// (lib-jitsi-meet) makes the sender send one stream per SSRC, scaled
// 1/4, 1/2, 1, with RTX on the FID partners, and the next offer keeps the
// groups. The receiver of such a description decodes one layer: the
// highest one flowing, moving down when the link narrows and the top
// layers pause.
func TestSSRCSimulcast(t *testing.T) {
	setupFake()
	clk := vnet.NewClock(time.Unix(1_800_000_000, 0))
	ta, tb, pipe := pctest.NewTransportPair(clk, vnet.LinkConfig{Delay: 20 * time.Millisecond}, 5)
	tap := &tapTransport{Transport: ta, packets: map[uint32]int{}, rids: map[uint32]string{}, ridExt: 10, rridExt: 11}
	w := &world{clk: clk, ta: ta, tb: tb}
	a, b := w.peer(t, tap, probeFake), w.peer(t, tb, probeFake)
	vs := fake.NewVideoSource(clk, 320, 240, 30)
	tr, err := a.AddTrack(mstream.NewTrack(vs), "s")
	must(t, err)
	off := offer(t, a)
	munged, sim := mungeSIM(t, off, 3)
	must(t, setLocal(a, "offer", munged))
	must(t, setRemote(b, "offer", munged))
	ans := answer(t, b)
	must(t, setLocal(b, "answer", ans))
	must(t, setRemote(a, "answer", ans))
	if n := len(tr.Parameters().Encodings); n != 3 {
		t.Fatalf("%d encodings after SIM, want 3", n)
	}
	if again := offer(t, a); !strings.Contains(again, "a=ssrc-group:SIM "+fmt.Sprint(sim[0])) || strings.Count(again, "a=ssrc-group:FID") != 3 {
		t.Fatalf("next offer lost the SIM/FID groups:\n%s", again)
	}
	if len(b.o.tracks) != 1 {
		t.Fatalf("ontrack %d", len(b.o.tracks))
	}
	sink := &fake.FrameSink{}
	b.o.tracks[0].Receiver().Track().AddVideoSink(sink)
	vs.Start()
	run := func(d time.Duration) {
		for el := time.Duration(0); el < d; el += 10 * time.Millisecond {
			clk.Advance(10 * time.Millisecond)
		}
	}
	run(10 * time.Second)
	c0 := map[uint32]int{}
	tap.mu.Lock()
	for k, v := range tap.packets {
		c0[k] = v
	}
	tap.mu.Unlock()
	n0 := sink.Count()
	run(3 * time.Second)
	tap.mu.Lock()
	for i, id := range sim {
		if d := tap.packets[id] - c0[id]; d < 80 {
			t.Errorf("layer %d (ssrc %d) sent %d packets in 3 s", i, id, d)
		}
	}
	tap.mu.Unlock()
	widths := map[any]any{}
	var rep pc.Report
	a.GetStats(nil, func(r pc.Report) { rep = r })
	for _, s := range rep.Stats {
		if s.Type == "outbound-rtp" && s.Fields["kind"] == "video" {
			widths[s.Fields["encodingIndex"]] = s.Fields["frameWidth"]
		}
	}
	t.Logf("widths %v, receiver width %d", widths, sink.Last.Width)
	if widths[0] != 80 || widths[1] != 160 || widths[2] != 320 {
		t.Errorf("layer widths %v, want 80/160/320", widths)
	}
	if n := sink.Count() - n0; n < 75 {
		t.Errorf("receiver decoded %d frames in 3 s", n)
	}
	if sink.Last == nil || sink.Last.Width != 320 {
		t.Errorf("receiver decodes %v, want the 320 px layer", sink.Last)
	}

	// The link narrows: the sender pauses the top layers, the receiver
	// moves down and keeps decoding.
	pipe.Link.AB.SetConfig(vnet.LinkConfig{Delay: 20 * time.Millisecond, BandwidthBps: 200_000, QueueBytes: 20_000})
	run(20 * time.Second)
	n1 := sink.Count()
	run(3 * time.Second)
	t.Logf("after narrowing: %d frames in 3 s, width %d", sink.Count()-n1, sink.Last.Width)
	if n := sink.Count() - n1; n < 60 {
		t.Errorf("after narrowing, decoded %d frames in 3 s", n)
	}
	if sink.Last == nil || sink.Last.Width == 320 {
		t.Errorf("after narrowing, decoding %v; want a lower layer", sink.Last)
	}
}

// twTap records transport-wide sequence numbers and RTX packets.
type twTap struct {
	*pctest.Transport
	mu    sync.Mutex
	seqs  map[uint16]int
	rtx   int
	total int
}

func (t *twTap) WriteRTP(pkt []byte) error {
	var h rtp.Header
	if h.Unmarshal(pkt) == nil {
		t.mu.Lock()
		t.total++
		if v := h.GetExtension(3); len(v) == 2 {
			t.seqs[uint16(v[0])<<8|uint16(v[1])]++
		}
		if h.PayloadType == 121 {
			t.rtx++
		}
		t.mu.Unlock()
	}
	return t.Transport.WriteRTP(pkt)
}

// TestPacerProbesAndTransportSeq: with transport-cc every packet that
// leaves (media, retransmission, probe padding) has its own
// transport-wide sequence number; the start probes go out (on a clean
// link the only RTX packets are probe padding) and lift the target well
// above the 300 kb/s start within 2 s; retransmissions on a lossy link
// get fresh numbers too.
func TestPacerProbesAndTransportSeq(t *testing.T) {
	for _, loss := range []float64{0, 0.05} {
		setupFake()
		clk := vnet.NewClock(time.Unix(1_800_000_000, 0))
		ta, tb, _ := pctest.NewTransportPair(clk, vnet.LinkConfig{Delay: 20 * time.Millisecond, Loss: loss}, 6)
		tap := &twTap{Transport: ta, seqs: map[uint16]int{}}
		w := &world{clk: clk, ta: ta, tb: tb}
		a, b := w.peer(t, tap, probeFake), w.peer(t, tb, probeFake)
		// a small, application-limited stream: probes need padding
		vs := fake.NewVideoSource(clk, 160, 120, 15)
		_, err := a.AddTrack(mstream.NewTrack(vs), "s")
		must(t, err)
		negotiate(t, a, b)
		vs.Start()
		for i := 0; i < 200; i++ {
			clk.Advance(10 * time.Millisecond)
		}
		tap.mu.Lock()
		dups := 0
		for _, n := range tap.seqs {
			if n > 1 {
				dups++
			}
		}
		t.Logf("loss %.2f: %d packets, %d transport seqs, %d RTX, %d duplicated seqs, target %d", loss, tap.total, len(tap.seqs), tap.rtx, dups, a.CCTargetBps())
		if dups != 0 || len(tap.seqs) != tap.total {
			t.Errorf("loss %.2f: %d packets but %d distinct transport seqs (%d reused)", loss, tap.total, len(tap.seqs), dups)
		}
		if loss == 0 && tap.rtx == 0 {
			t.Error("no probe padding on an application-limited stream")
		}
		tap.mu.Unlock()
		if tg := a.CCTargetBps(); loss == 0 && tg < 450_000 {
			t.Errorf("target %d b/s after 2 s", tg)
		}
	}
}

// TestSignalledSSRCOverridesLearned: packets of an SSRC the receiver has
// not been told about bind to the one receiver their payload type fits;
// a later description signalling that SSRC on another m-line moves it
// there. Jitsi's JVB sends a new source before its source-add, and its
// first description carries placeholder SSRCs that never flow.
func TestSignalledSSRCOverridesLearned(t *testing.T) {
	setupFake()
	clk := vnet.NewClock(time.Unix(1_800_000_000, 0))
	ta, tb, _ := pctest.NewTransportPair(clk, vnet.LinkConfig{Delay: 10 * time.Millisecond}, 5)
	w := &world{clk: clk, ta: ta, tb: tb}
	a, b := w.peer(t, ta, probeFake), w.peer(t, tb, probeFake)
	vs := fake.NewVideoSource(clk, 160, 120, 30)
	_, err := a.AddTrack(mstream.NewTrack(vs), "s")
	must(t, err)
	// rewrite: per m-line index, SSRC replacements; no MID extension
	// (packets then bind by payload type) and no cname lines.
	rewrite := func(sdp string, repl []map[string]string) string {
		var out []string
		m := -1
		for _, l := range strings.Split(sdp, "\r\n") {
			if strings.HasPrefix(l, "m=") {
				m++
			}
			if strings.Contains(l, "urn:ietf:params:rtp-hdrext:sdes:mid") ||
				strings.HasPrefix(l, "a=ssrc:") && strings.Contains(l, " cname:") {
				continue // no MID; SSRCs signalled by msid only, as the JVB does
			}
			if m >= 0 && m < len(repl) && (strings.HasPrefix(l, "a=ssrc:") || strings.HasPrefix(l, "a=ssrc-group:")) {
				for from, to := range repl[m] {
					l = strings.ReplaceAll(l, from, to)
				}
			}
			out = append(out, l)
		}
		return strings.Join(out, "\r\n")
	}
	ssrcs := func(sdp string, mline int) (ssrc, rtx string) {
		m := -1
		for _, l := range strings.Split(sdp, "\r\n") {
			if strings.HasPrefix(l, "m=") {
				m++
			}
			if m == mline && strings.HasPrefix(l, "a=ssrc-group:FID ") {
				f := strings.Fields(l)
				return f[1], f[2]
			}
		}
		t.Fatalf("no FID group in m-line %d:\n%s", mline, sdp)
		return "", ""
	}
	off := offer(t, a)
	real, realRTX := ssrcs(off, 0)
	must(t, setLocal(a, "offer", off))
	must(t, setRemote(b, "offer", rewrite(off, []map[string]string{{real: "1111", realRTX: "1112"}})))
	ans := answer(t, b)
	must(t, setLocal(b, "answer", ans))
	must(t, setRemote(a, "answer", ans))
	if len(b.o.tracks) != 1 {
		t.Fatalf("ontrack %d", len(b.o.tracks))
	}
	first := &fake.FrameSink{}
	b.o.tracks[0].Receiver().Track().AddVideoSink(first)
	vs.Start()
	run := func(d time.Duration) {
		for el := time.Duration(0); el < d; el += 10 * time.Millisecond {
			clk.Advance(10 * time.Millisecond)
		}
	}
	run(2 * time.Second)
	if first.Count() < 30 {
		t.Fatalf("unsignalled SSRC: first receiver decoded %d frames", first.Count())
	}

	// Renegotiate with a second m-line that now claims the real SSRC.
	_, err = a.AddTransceiver(mstream.Video, nil, pc.TransceiverInit{Direction: "sendonly"})
	must(t, err)
	off2 := offer(t, a)
	s1, r1 := ssrcs(off2, 1)
	must(t, setLocal(a, "offer", off2))
	must(t, setRemote(b, "offer", rewrite(off2, []map[string]string{{real: "1111", realRTX: "1112"}, {s1: real, r1: realRTX}})))
	ans2 := answer(t, b)
	must(t, setLocal(b, "answer", ans2))
	must(t, setRemote(a, "answer", ans2))
	if len(b.o.tracks) != 2 {
		t.Fatalf("ontrack %d after renegotiation", len(b.o.tracks))
	}
	second := &fake.FrameSink{}
	b.o.tracks[1].Receiver().Track().AddVideoSink(second)
	run(time.Second)
	n1, n2 := first.Count(), second.Count()
	run(2 * time.Second)
	t.Logf("after source-add: first +%d, second +%d frames in 2 s", first.Count()-n1, second.Count()-n2)
	if d := first.Count() - n1; d > 0 {
		t.Errorf("first receiver still decodes the moved SSRC (%d frames)", d)
	}
	if d := second.Count() - n2; d < 30 {
		t.Errorf("second receiver decoded %d frames of its signalled SSRC", d)
	}
	// getStats: the moved SSRC is reported once, by the receiver it
	// moved to (the first one used to keep its stale inbound-rtp, whose
	// id equals the live one's: the page saw the stale one only).
	var rep pc.Report
	b.GetStats(nil, func(r pc.Report) { rep = r })
	ids := map[string]bool{}
	var in []map[string]any
	for _, st := range rep.Stats {
		if ids[st.ID] {
			t.Errorf("duplicate stats id %s", st.ID)
		}
		ids[st.ID] = true
		if st.Type == "inbound-rtp" {
			in = append(in, st.Fields)
		}
	}
	mid2 := b.o.tracks[1].Mid()
	if len(in) != 1 || fmt.Sprint(in[0]["ssrc"]) != real || in[0]["mid"] != mid2 {
		t.Errorf("inbound-rtp after source-add: want one, ssrc %s mid %s; got %v", real, mid2, in)
	} else if n, _ := in[0]["packetsReceived"].(uint32); n < 50 {
		t.Errorf("moved stream: %d packets reported", n)
	}
}

// TestSimulcastAnswerEdgeCases: an answer pausing every offered layer
// ("~q;~h;~f", RFC 8853) sends nothing (not one unscaled stream), and an
// answer accepting a single non-first layer sends it at its own scale
// and reports its own encodingIndex and active.
func TestSimulcastAnswerEdgeCases(t *testing.T) {
	for _, tc := range []struct {
		name, sim string
	}{
		{"all-paused", "a=rid:q recv\r\na=rid:h recv\r\na=rid:f recv\r\na=simulcast:recv ~q;~h;~f\r\n"},
		{"only-h", "a=rid:h recv\r\na=simulcast:recv h\r\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setupFake()
			clk := vnet.NewClock(time.Unix(1_800_000_000, 0))
			ta, tb, _ := pctest.NewTransportPair(clk, vnet.LinkConfig{Delay: 20 * time.Millisecond}, 3)
			tap := &tapTransport{Transport: ta, packets: map[uint32]int{}, rids: map[uint32]string{}}
			w := &world{clk: clk, ta: ta, tb: tb}
			a, b := w.peer(t, tap, probeFake), w.peer(t, tb, probeFake)
			vs := fake.NewVideoSource(clk, 320, 240, 30)
			_, err := a.AddTransceiver(mstream.Video, mstream.NewTrack(vs), pc.TransceiverInit{Direction: "sendonly",
				SendEncodings: []pc.Encoding{{RID: "q", Active: true, ScaleResolutionDownBy: 4},
					{RID: "h", Active: true, ScaleResolutionDownBy: 2}, {RID: "f", Active: true}}})
			must(t, err)
			off := offer(t, a)
			must(t, setLocal(a, "offer", off))
			must(t, setRemote(b, "offer", off))
			ans := answer(t, b)
			must(t, setLocal(b, "answer", ans))
			must(t, setRemote(a, "answer", strings.Replace(ans, "a=rtcp-mux\r\n", "a=rtcp-mux\r\n"+tc.sim, 1)))
			vs.Start()
			for i := 0; i < 500; i++ { // 5 s
				clk.Advance(10 * time.Millisecond)
			}
			total := 0
			for _, n := range tap.counts() {
				total += n
			}
			st := outboundByRID(t, a.PeerConnection)
			switch tc.name {
			case "all-paused":
				if total > 0 {
					t.Errorf("all layers paused, %d video packets sent: %v", total, tap.counts())
				}
				for rid, f := range st {
					if f["active"] != false {
						t.Errorf("paused rid %q reports active %v", rid, f["active"])
					}
				}
			case "only-h":
				f := st["h"]
				if f == nil || f["frameWidth"] != 160 || f["encodingIndex"] != 1 || f["active"] != true {
					t.Errorf("rid h stats %v, want width 160, encodingIndex 1, active", f)
				}
				if total < 50 {
					t.Errorf("rid h sent %d packets in 5 s", total)
				}
			}
		})
	}
}

// TestSimulcastLadder: a 720p camera's layers get libwebrtc's ladder
// (about 150/500/1700 kb/s at 180p/360p/720p): each layer's target is
// above the one below, as SFUs allocating layers in order expect, and a
// link too narrow for the top layer feeds the middle one before it.
func TestSimulcastLadder(t *testing.T) {
	for _, tc := range []struct {
		name string
		bw   int64
		top  bool // the 720p layer runs
	}{
		{"wide", 6_000_000, true},
		{"900k", 900_000, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setupFake()
			clk := vnet.NewClock(time.Unix(1_800_000_000, 0))
			ta, tb, _ := pctest.NewTransportPair(clk, vnet.LinkConfig{Delay: 20 * time.Millisecond, BandwidthBps: tc.bw, QueueBytes: 100_000}, 3)
			w := &world{clk: clk, ta: ta, tb: tb}
			a, b := w.peer(t, ta, probeFake), w.peer(t, tb, probeFake)
			vs := fake.NewVideoSource(clk, 1280, 720, 30)
			_, err := a.AddTransceiver(mstream.Video, mstream.NewTrack(vs), pc.TransceiverInit{Direction: "sendonly",
				SendEncodings: []pc.Encoding{{RID: "q", Active: true}, {RID: "h", Active: true}, {RID: "f", Active: true}}})
			must(t, err)
			off := offer(t, a)
			must(t, setLocal(a, "offer", off))
			must(t, setRemote(b, "offer", off))
			ans := answer(t, b)
			must(t, setLocal(b, "answer", ans))
			must(t, setRemote(a, "answer", strings.Replace(ans, "a=rtcp-mux\r\n",
				"a=rtcp-mux\r\na=rid:q recv\r\na=rid:h recv\r\na=rid:f recv\r\na=simulcast:recv q;h;f\r\n", 1)))
			vs.Start()
			for i := 0; i < 3000; i++ { // 30 s
				clk.Advance(10 * time.Millisecond)
			}
			st := outboundByRID(t, a.PeerConnection)
			tgt := func(rid string) int64 {
				switch v := st[rid]["targetBitrate"].(type) {
				case float64:
					return int64(v)
				case int:
					return int64(v)
				case int64:
					return v
				}
				return 0
			}
			q, h, f := tgt("q"), tgt("h"), tgt("f")
			t.Logf("targets q %d h %d f %d", q, h, f)
			if q < 100_000 || q > 200_000 {
				t.Errorf("180p target %d, want about 150k", q)
			}
			if h <= q {
				t.Errorf("360p target %d not above 180p %d", h, q)
			}
			if tc.top {
				if f <= h || f < 600_000 {
					t.Errorf("720p target %d, want above 360p %d and 600k", f, h)
				}
			} else if f > 0 {
				t.Errorf("720p layer runs at %d on a 900 kb/s link", f)
			}
		})
	}
}

// descTap records the RTP timestamps of the video packets per SSRC.
type descTap struct {
	*pctest.Transport
	pt uint8

	mu   sync.Mutex
	ts   map[uint32]map[uint32]bool
	seen map[uint32]int
}

func (t *descTap) WriteRTP(pkt []byte) error {
	var h rtp.Header
	if h.Unmarshal(pkt) == nil && h.PayloadType == t.pt {
		t.mu.Lock()
		if t.ts[h.SSRC] == nil {
			t.ts[h.SSRC] = map[uint32]bool{}
		}
		t.ts[h.SSRC][h.Timestamp] = true
		t.seen[h.SSRC]++
		t.mu.Unlock()
	}
	return t.Transport.WriteRTP(pkt)
}

// TestSimulcastLayersShareTimestamps: the layers of one sender stamp a
// captured frame with the same RTP timestamp (as libwebrtc does), which
// SFUs switching layers rely on. (The VP8 descriptors: TestVP8LayerPayloader.)
func TestSimulcastLayersShareTimestamps(t *testing.T) {
	setupFake()
	clk := vnet.NewClock(time.Unix(1_800_000_000, 0))
	ta, tb, _ := pctest.NewTransportPair(clk, vnet.LinkConfig{Delay: 20 * time.Millisecond}, 3)
	tap := &descTap{Transport: ta, ts: map[uint32]map[uint32]bool{}, seen: map[uint32]int{}}
	w := &world{clk: clk, ta: ta, tb: tb}
	a, b := w.peer(t, tap, probeFake), w.peer(t, tb, probeFake)
	vs := fake.NewVideoSource(clk, 320, 240, 30)
	_, err := a.AddTransceiver(mstream.Video, mstream.NewTrack(vs), pc.TransceiverInit{Direction: "sendonly",
		SendEncodings: []pc.Encoding{{RID: "q", Active: true}, {RID: "h", Active: true}, {RID: "f", Active: true}}})
	must(t, err)
	off := offer(t, a)
	must(t, setLocal(a, "offer", off))
	must(t, setRemote(b, "offer", off))
	ans := answer(t, b)
	must(t, setLocal(b, "answer", ans))
	must(t, setRemote(a, "answer", strings.Replace(ans, "a=rtcp-mux\r\n",
		"a=rtcp-mux\r\na=rid:q recv\r\na=rid:h recv\r\na=rid:f recv\r\na=simulcast:recv q;h;f\r\n", 1)))
	for _, c := range parse(t, off).Media[0].Codecs() {
		if !strings.EqualFold(c.Name, "rtx") {
			tap.pt = c.PT
			break
		}
	}
	vs.Start()
	for i := 0; i < 300; i++ { // 3 s
		clk.Advance(10 * time.Millisecond)
	}
	tap.mu.Lock()
	defer tap.mu.Unlock()
	if len(tap.ts) != 3 {
		t.Fatalf("%d VP8 streams, want 3: %v", len(tap.ts), tap.seen)
	}
	var sets []map[uint32]bool
	for _, m := range tap.ts {
		sets = append(sets, m)
	}
	common := 0
	for ts := range sets[0] {
		if sets[1][ts] && sets[2][ts] {
			common++
		}
	}
	if common < len(sets[0])/2 {
		t.Errorf("only %d of %d frame timestamps shared by the three layers", common, len(sets[0]))
	}
}
