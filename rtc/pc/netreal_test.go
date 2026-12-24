package pc_test

import (
	"errors"
	"os"
	"runtime"
	"sync/atomic"
	"testing"
	"time"
	"weak"

	"browser/internal/rtctest/fake"
	"browser/internal/rtctest/vnet"
	"browser/media/codec/video"
	"browser/media/mstream"
	"browser/rtc"
	"browser/rtc/datachannel"
	"browser/rtc/dtls"
	"browser/rtc/pc"
)

// pageLoop is a page event loop for real-time tests: both peers post
// their events to it, and the test goroutine runs them.
type pageLoop chan func()

func (l pageLoop) post(fn func()) { l <- fn }

// until runs page tasks until cond holds or the deadline passes.
func (l pageLoop) until(t *testing.T, d time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.NewTimer(d)
	defer deadline.Stop()
	for !cond() {
		select {
		case fn := <-l:
			fn()
		case <-deadline.C:
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

type rtPeer struct {
	*pc.PeerConnection
	other   *rtPeer
	pending []pc.ICECandidateInit
	dcs     []*pc.DataChannel
	conn    string
	onTrack func(*pc.Receiver, []*mstream.Stream)
}

func (p *rtPeer) OnICECandidate(c *pc.ICECandidateInit, _ string) {
	if c != nil {
		p.pending = append(p.pending, *c)
	}
	p.flush()
}

func (p *rtPeer) flush() {
	if p.other.Snapshot().RemoteDescription() == nil {
		return
	}
	for _, c := range p.pending {
		p.other.AddICECandidate(c, nil)
	}
	p.pending = nil
}

func (p *rtPeer) OnICECandidateError(string, int, string, int, string) {}
func (p *rtPeer) OnTrack(r *pc.Receiver, _ *pc.Transceiver, ss []*mstream.Stream) {
	if p.onTrack != nil {
		p.onTrack(r, ss)
	}
}
func (p *rtPeer) OnDataChannel(d *pc.DataChannel)   { p.dcs = append(p.dcs, d) }
func (p *rtPeer) OnSignalingStateChange(string)     {}
func (p *rtPeer) OnICEConnectionStateChange(string) {}
func (p *rtPeer) OnICEGatheringStateChange(string)  {}
func (p *rtPeer) OnConnectionStateChange(s string)  { p.conn = s }
func (p *rtPeer) OnNegotiationNeeded()              {}

// TestSystemNetLoopback connects two peer connections over the host's
// loopback interface with real sockets, goroutine transport loops and
// real time: the Go side of the "loopback in one page" gate.
func TestSystemNetLoopback(t *testing.T) {
	if testing.Short() {
		t.Skip("real sockets")
	}
	loop := make(pageLoop, 1024)
	a, b, dc, ao := loopbackPair(t, loop, nil)
	defer a.Close()
	defer b.Close()
	bo := &dcObs{}
	b.dcs[0].SetObserver(bo)
	if err := dc.Send(false, []byte("ping")); err != nil {
		t.Fatal(err)
	}
	loop.until(t, 5*time.Second, "message", func() bool { return len(bo.msgs) == 1 })
	if bo.msgs[0] != "ping" || a.conn != "connected" || b.conn != "connected" || !ao.open {
		t.Fatalf("msgs %v, conn %s/%s", bo.msgs, a.conn, b.conn)
	}
}

// loopbackPair connects two peer connections over real loopback sockets
// with a data channel (and, with probe set, an audio and a video track
// from a to b) and waits for the channel to open.
func loopbackPair(t *testing.T, loop pageLoop, probe pc.CodecProbe) (a, b *rtPeer, dc *pc.DataChannel, ao *dcObs) {
	t.Helper()
	return loopbackPairWith(t, loop, probe, nil, nil)
}

// loopbackPairWith is loopbackPair sending the given local tracks (nil:
// fresh idle fake tracks when probe is set); onTrack sees b's remote
// tracks.
func loopbackPairWith(t *testing.T, loop pageLoop, probe pc.CodecProbe, tracks []*mstream.Track, onTrack func(*pc.Receiver, []*mstream.Stream)) (a, b *rtPeer, dc *pc.DataChannel, ao *dcObs) {
	t.Helper()
	mk := func() *rtPeer {
		env := &pc.Env{Net: pc.SystemNet(), Clock: rtc.SystemClock, Post: loop.post, Codecs: probe,
			Policy: func() rtc.Policy { return rtc.Policy{IPHandling: rtc.AllInterfaces, AllowLoopback: true} }}
		p, err := pc.New(env, pc.Configuration{Certificates: []*dtls.Certificate{testCert()}})
		if err != nil {
			t.Fatal(err)
		}
		r := &rtPeer{PeerConnection: p}
		p.SetObserver(r)
		return r
	}
	a, b = mk(), mk()
	a.other, b.other = b, a
	b.onTrack = onTrack
	if probe != nil {
		if tracks == nil {
			clk := vnet.NewClock(time.Now()) // sources stay idle: the pipelines exist, no frames flow
			tracks = []*mstream.Track{mstream.NewTrack(fake.NewAudioSource(clk, 48000)), mstream.NewTrack(fake.NewVideoSource(clk, 160, 120, 30))}
		}
		for _, tr := range tracks {
			if _, err := a.AddTrack(tr, "s"); err != nil {
				t.Fatal(err)
			}
		}
	}
	dc, err := a.CreateDataChannel(datachannel.Init{Label: "loop", Ordered: true})
	if err != nil {
		t.Fatal(err)
	}
	ao = &dcObs{}
	dc.SetObserver(ao)

	var offer, answer string
	var opErr error
	step := func(what string, start func(done func(error))) {
		t.Helper()
		finished := false
		start(func(e error) { opErr, finished = e, true })
		loop.until(t, 5*time.Second, what, func() bool { return finished })
		if opErr != nil {
			t.Fatalf("%s: %v", what, opErr)
		}
	}
	step("createOffer", func(done func(error)) {
		a.CreateOffer(pc.OfferOptions{}, func(s string, e error) { offer = s; done(e) })
	})
	step("a.SLD", func(done func(error)) { a.SetLocalDescription("offer", offer, done) })
	step("b.SRD", func(done func(error)) { b.SetRemoteDescription("offer", offer, done) })
	step("createAnswer", func(done func(error)) {
		b.CreateAnswer(func(s string, e error) { answer = s; done(e) })
	})
	step("b.SLD", func(done func(error)) { b.SetLocalDescription("answer", answer, done) })
	step("a.SRD", func(done func(error)) { a.SetRemoteDescription("answer", answer, done) })
	a.flush()
	b.flush()
	loop.until(t, 10*time.Second, "data channel open", func() bool { return ao.open && len(b.dcs) == 1 })
	return a, b, dc, ao
}

// TestCreateCloseNoLeak connects and closes many pairs (data channel,
// audio and video over real sockets, goroutine loops and workers) and
// checks that goroutines and heap return to their baseline.
func TestCreateCloseNoLeak(t *testing.T) {
	if testing.Short() {
		t.Skip("real sockets")
	}
	setupFake()
	n := 50
	if os.Getenv("BROWSER_RTC_SOAK") != "" {
		n = 1000
	}
	loop := make(pageLoop, 4096)
	drain := func(d time.Duration) {
		end := time.Now().Add(d)
		for time.Now().Before(end) {
			select {
			case fn := <-loop:
				fn()
			case <-time.After(10 * time.Millisecond):
			}
		}
	}
	// Every consumer of media around a call, as a page keeps them: the
	// local camera and microphone tracks live across calls (each call's
	// send pipelines are their sinks), and each remote track gets an
	// audio or video sink and joins a page-lifetime stream; all are
	// removed after hang-up. Closed connections must become garbage.
	clk := vnet.NewClock(time.Now())
	shared := []*mstream.Track{mstream.NewTrack(fake.NewAudioSource(clk, 48000)), mstream.NewTrack(fake.NewVideoSource(clk, 160, 120, 30))}
	defer func() {
		for _, tr := range shared {
			tr.Stop()
		}
	}()
	page := mstream.NewStream()
	var remote []*mstream.Track
	sink := &nopSink{}
	onTrack := func(r *pc.Receiver, _ []*mstream.Stream) {
		tr := r.Track()
		remote = append(remote, tr)
		tr.AddAudioSink(sink)
		tr.AddVideoSink(sink)
		page.AddTrack(tr)
	}
	hangUp := func(a, b *rtPeer) {
		a.Close()
		b.Close()
		for _, tr := range remote {
			tr.RemoveAudioSink(sink)
			tr.RemoveVideoSink(sink)
			page.RemoveTrack(tr)
		}
		remote = nil
	}
	// One warm-up pair so lazily started process singletons are counted
	// in the baseline.
	a, b, _, _ := loopbackPairWith(t, loop, probeFake, shared, onTrack)
	hangUp(a, b)
	drain(200 * time.Millisecond)
	runtime.GC()
	base := runtime.NumGoroutine()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	baseHeap := ms.HeapAlloc
	var gone []weak.Pointer[pc.PeerConnection]
	for i := 0; i < n; i++ {
		a, b, dc, _ := loopbackPairWith(t, loop, probeFake, shared, onTrack)
		if len(remote) != 2 {
			t.Fatalf("pair %d: %d remote tracks", i, len(remote))
		}
		_ = dc.Send(false, []byte("x"))
		drain(20 * time.Millisecond)
		gone = append(gone, weak.Make(a.PeerConnection), weak.Make(b.PeerConnection))
		hangUp(a, b)
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		drain(50 * time.Millisecond)
		runtime.GC()
		g := runtime.NumGoroutine()
		if g <= base+2 {
			break
		}
		if time.Now().After(deadline) {
			buf := make([]byte, 1<<20)
			t.Fatalf("goroutines %d after %d pairs, baseline %d\n%s", g, n, base, buf[:runtime.Stack(buf, true)])
		}
	}
	// (a stopped runtime timer can keep its closure until its P next
	// runs timers, and a closed connection's pending timers fire up to
	// a few seconds later: wait for that, bounded; a real leak stays)
	var alive []int
	collectDeadline := time.Now().Add(30 * time.Second)
	for {
		alive = alive[:0]
		for i, w := range gone {
			if w.Value() != nil {
				alive = append(alive, i)
			}
		}
		if len(alive) == 0 || time.Now().After(collectDeadline) {
			break
		}
		drain(50 * time.Millisecond)
		runtime.GC()
	}
	if len(alive) > 0 {
		t.Errorf("%d of %d closed peer connections still reachable (indices %v)", len(alive), len(gone), alive)
	}
	runtime.ReadMemStats(&ms)
	if grow := int64(ms.HeapAlloc) - int64(baseHeap); grow > 16<<20 {
		t.Fatalf("heap grew by %d MiB over %d pairs", grow>>20, n)
	}
	t.Logf("%d pairs: goroutines %d (baseline %d), heap %+d KiB", n, runtime.NumGoroutine(), base, (int64(ms.HeapAlloc)-int64(baseHeap))>>10)
}

// nopSink consumes nothing (goroutine-safe).
type nopSink struct{}

func (*nopSink) OnAudio(*mstream.AudioChunk)     {}
func (*nopSink) OnFrame(*video.Frame, time.Time) {}

// TestDataChannelSendWhileGetStats: RTCDataChannel.send on the page
// goroutine racing getStats on the transport loop (collectStats holds
// p.mu and takes each channel's lock) must not deadlock. Before the fix
// Send held the channel lock and then took p.mu (maxMessage): a frozen
// page within seconds of a real call. The test runs both for 3 s and
// fails when getStats stops completing for 5 s; it skips Close then, so a
// deadlock fails fast instead of hanging. Run with -race too.
func TestDataChannelSendWhileGetStats(t *testing.T) {
	if testing.Short() {
		t.Skip("real sockets")
	}
	loop := make(pageLoop, 4096)
	a, b, dc, _ := loopbackPair(t, loop, nil)
	stop := make(chan struct{})
	var reports, last atomic.Int64
	last.Store(time.Now().UnixNano())
	go func() { // getStats back to back
		for {
			got := make(chan struct{})
			a.GetStats(nil, func(pc.Report) { close(got) })
			select {
			case <-got:
				reports.Add(1)
				last.Store(time.Now().UnixNano())
			case <-stop:
				return
			}
		}
	}()
	// GetStats completions are posted to the page loop: serve it while
	// sending from it, as a page does.
	msg := []byte("ping")
	end := time.Now().Add(3 * time.Second)
	sent := 0
	for time.Now().Before(end) || reports.Load() < 20 {
		if stall := time.Since(time.Unix(0, last.Load())); stall > 5*time.Second {
			t.Fatalf("deadlock: no getStats for %v (%d reports, %d sends)", stall, reports.Load(), sent)
		}
		select {
		case fn := <-loop:
			fn()
		default:
		}
		if dc.BufferedAmount() > 64<<10 {
			// The race needs sends, not a flood that only fills the
			// receive queues.
			continue
		}
		if err := dc.Send(false, msg); err != nil && !errors.Is(err, rtc.ErrBudget) {
			t.Fatal(err)
		}
		sent++
	}
	close(stop)
	t.Logf("%d reports, %d sends", reports.Load(), sent)
	a.Close()
	b.Close()
}
