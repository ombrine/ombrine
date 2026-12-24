package pc_test

import (
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/internal/rtctest/fake"
	"browser/internal/rtctest/vnet"
	"browser/media"
	"browser/media/mstream"
	"browser/rtc"
	"browser/rtc/datachannel"
	"browser/rtc/dtls"
	"browser/rtc/pc"
	"browser/rtc/pc/pctest"
	"browser/rtc/sdp"
)

// probeAll pretends every codec can be encoded and decoded.
func probeAll(kind mstream.Kind, send bool) []string {
	if kind == mstream.Audio {
		return []string{media.CodecOpus}
	}
	return []string{media.CodecVP8, media.CodecH264, media.CodecVP9, media.CodecAV1}
}

// probeNoVideoEncoders is a machine without hardware video encoders.
func probeNoVideoEncoders(kind mstream.Kind, send bool) []string {
	if kind == mstream.Video && send {
		return nil
	}
	return probeAll(kind, send)
}

type obs struct {
	signaling []string
	tracks    []*pc.Transceiver
	streams   [][]*mstream.Stream
	nn        int
	dcs       []*pc.DataChannel
	conn      []string
	order     []string // signaling and track events, in firing order
}

func (o *obs) OnICECandidate(*pc.ICECandidateInit, string)          {}
func (o *obs) OnICECandidateError(string, int, string, int, string) {}
func (o *obs) OnTrack(r *pc.Receiver, t *pc.Transceiver, s []*mstream.Stream) {
	o.tracks = append(o.tracks, t)
	o.streams = append(o.streams, s)
	o.order = append(o.order, "track")
}
func (o *obs) OnDataChannel(d *pc.DataChannel) { o.dcs = append(o.dcs, d) }
func (o *obs) OnSignalingStateChange(s string) {
	o.signaling = append(o.signaling, s)
	o.order = append(o.order, s)
}
func (o *obs) OnICEConnectionStateChange(string) {}
func (o *obs) OnICEGatheringStateChange(string)  {}
func (o *obs) OnConnectionStateChange(s string)  { o.conn = append(o.conn, s) }
func (o *obs) OnNegotiationNeeded()              { o.nn++ }

// testCert is shared by the test peers (generation dominates fuzzing).
var testCert = sync.OnceValue(func() *dtls.Certificate {
	c, err := dtls.GenerateCertificate(dtls.ECDSAP256, 0, rand.Reader)
	if err != nil {
		panic(err)
	}
	return c
})

type peer struct {
	*pc.PeerConnection
	o *obs
}

type world struct {
	clk    *vnet.Clock
	ta, tb *pctest.Transport
}

func newWorld() *world {
	clk := vnet.NewClock(time.Unix(1_800_000_000, 0))
	ta, tb, _ := pctest.NewTransportPair(clk, vnet.LinkConfig{}, 1)
	return &world{clk: clk, ta: ta, tb: tb}
}

func (w *world) peer(t *testing.T, tr pc.Transport, probe pc.CodecProbe) *peer {
	t.Helper()
	env := &pc.Env{Clock: w.clk, Scheduler: w.clk.Scheduler(), Inline: true, Codecs: probe}
	if tr != nil {
		env.NewTransport = func(bool) (pc.Transport, error) { return tr, nil }
	}
	p, err := pc.New(env, pc.Configuration{Certificates: []*dtls.Certificate{testCert()}})
	if err != nil {
		t.Fatal(err)
	}
	o := &obs{}
	p.SetObserver(o)
	t.Cleanup(p.Close)
	return &peer{p, o}
}

func newPeers(t *testing.T, probe pc.CodecProbe) (a, b *peer, w *world) {
	w = newWorld()
	return w.peer(t, w.ta, probe), w.peer(t, w.tb, probe), w
}

// The tests run with Inline and a nil Post, so callbacks complete before
// the call returns.

func offer(t *testing.T, p *peer) string {
	t.Helper()
	var out string
	var err error
	called := false
	p.CreateOffer(pc.OfferOptions{}, func(s string, e error) { out, err, called = s, e, true })
	if !called {
		t.Fatal("CreateOffer did not complete inline")
	}
	if err != nil {
		t.Fatalf("CreateOffer: %v", err)
	}
	return out
}

func answer(t *testing.T, p *peer) string {
	t.Helper()
	var out string
	var err error
	p.CreateAnswer(func(s string, e error) { out, err = s, e })
	if err != nil {
		t.Fatalf("CreateAnswer: %v", err)
	}
	return out
}

func setLocal(p *peer, typ, s string) error {
	var err error = errors.New("not completed")
	p.SetLocalDescription(typ, s, func(e error) { err = e })
	return err
}

func setRemote(p *peer, typ, s string) error {
	var err error = errors.New("not completed")
	p.SetRemoteDescription(typ, s, func(e error) { err = e })
	return err
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// negotiate runs a full exchange a -> b and returns offer and answer.
func negotiate(t *testing.T, a, b *peer) (string, string) {
	t.Helper()
	o := offer(t, a)
	must(t, setLocal(a, "offer", o))
	must(t, setRemote(b, "offer", o))
	ans := answer(t, b)
	must(t, setLocal(b, "answer", ans))
	must(t, setRemote(a, "answer", ans))
	return o, ans
}

func parse(t *testing.T, s string) *sdp.Session {
	t.Helper()
	ss, err := sdp.Parse(s, rtc.Limits{})
	if err != nil {
		t.Fatalf("parse: %v\n%s", err, s)
	}
	if got := ss.Marshal(); got != s {
		t.Fatalf("generated SDP does not round-trip:\n%s\n---\n%s", s, got)
	}
	return ss
}

func TestOfferAnswerAudioVideo(t *testing.T) {
	a, b, _ := newPeers(t, probeAll)
	if _, err := a.AddTransceiver(mstream.Audio, nil, pc.TransceiverInit{Direction: "sendrecv", Streams: []string{"s1"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.AddTransceiver(mstream.Video, nil, pc.TransceiverInit{Direction: "sendrecv", Streams: []string{"s1"}}); err != nil {
		t.Fatal(err)
	}
	if a.o.nn != 1 {
		t.Fatalf("negotiationneeded fired %d times, want 1 (coalesced)", a.o.nn)
	}
	o := offer(t, a)
	must(t, setLocal(a, "offer", o))
	must(t, setRemote(b, "offer", o))
	for _, tr := range b.Transceivers() {
		if tr.Direction() != "recvonly" {
			t.Fatalf("SRD-created transceiver direction %q", tr.Direction())
		}
		must(t, tr.SetDirection("sendrecv"))
	}
	ans := answer(t, b)
	must(t, setLocal(b, "answer", ans))
	must(t, setRemote(a, "answer", ans))
	os := parse(t, o)
	as := parse(t, ans)
	if len(os.Media) != 2 || len(as.Media) != 2 {
		t.Fatalf("m-sections: offer %d answer %d", len(os.Media), len(as.Media))
	}
	if g := os.Groups("BUNDLE"); len(g) != 1 || strings.Join(g[0], " ") != "0 1" {
		t.Fatalf("offer BUNDLE %v", g)
	}
	if g := as.Groups("BUNDLE"); len(g) != 1 || strings.Join(g[0], " ") != "0 1" {
		t.Fatalf("answer BUNDLE %v", g)
	}
	for i, m := range os.Media {
		tr := os.TransportOf(m)
		if tr.Setup != "actpass" || len(tr.Ufrag) < 4 || len(tr.Pwd) < 22 || tr.FingerprintHash != "sha-256" {
			t.Fatalf("offer m%d transport %+v", i, tr)
		}
		if !m.Has("rtcp-mux") || m.Direction() != "sendrecv" {
			t.Fatalf("offer m%d attributes", i)
		}
	}
	for i, m := range as.Media {
		if as.TransportOf(m).Setup != "active" {
			t.Fatalf("answer m%d setup %q", i, as.TransportOf(m).Setup)
		}
		if m.Direction() != "sendrecv" {
			t.Fatalf("answer m%d direction %q", i, m.Direction())
		}
	}
	// Codec order and PTs follow the offer.
	if c := as.Media[1].Codecs(); len(c) == 0 || c[0].Name != "VP8" || c[0].PT != 96 {
		t.Fatalf("answer video codecs %+v", c)
	}
	for _, p := range []*peer{a, b} {
		st := p.Snapshot()
		if st.Signaling != "stable" || st.CurrentLocal == nil || st.CurrentRemote == nil || st.PendingLocal != nil {
			t.Fatalf("state %+v", st)
		}
		for _, tr := range p.Transceivers() {
			if tr.CurrentDirection() != "sendrecv" || tr.Mid() == "" {
				t.Fatalf("transceiver %s current %q", tr.Mid(), tr.CurrentDirection())
			}
		}
	}
	if len(b.o.tracks) != 2 || len(a.o.tracks) != 2 {
		t.Fatalf("ontrack: a %d b %d", len(a.o.tracks), len(b.o.tracks))
	}
	if len(b.o.streams[0]) != 1 || b.o.streams[0][0].ID() != "s1" || b.o.streams[0][0] != b.o.streams[1][0] {
		t.Fatalf("remote streams %v", b.o.streams)
	}
	if got := strings.Join(a.o.signaling, ","); got != "have-local-offer,stable" {
		t.Fatalf("a signaling %s", got)
	}
	if got := strings.Join(b.o.signaling, ","); got != "have-remote-offer,stable" {
		t.Fatalf("b signaling %s", got)
	}
	sp := a.Transceivers()[1].Sender().Parameters()
	if len(sp.Codecs) == 0 || sp.Codecs[0].MimeType != "video/VP8" {
		t.Fatalf("sender codecs %+v", sp.Codecs)
	}
	// Transport came up over pctest.
	if st := a.Snapshot(); st.Connection != "connected" {
		t.Fatalf("connection state %q (%v)", st.Connection, a.o.conn)
	}
	// Stable after the exchange: no further negotiation needed.
	n := a.o.nn
	a.Transceivers()[0].SetDirection("sendrecv")
	if a.o.nn != n {
		t.Fatal("negotiationneeded without a change")
	}
}

func TestNoVideoEncoderStillReceives(t *testing.T) {
	a, b, _ := newPeers(t, probeNoVideoEncoders)
	_, err := a.AddTransceiver(mstream.Video, nil, pc.TransceiverInit{Direction: "sendrecv"})
	must(t, err)
	snd, err := a.AddTransceiver(mstream.Video, nil, pc.TransceiverInit{Direction: "sendonly"})
	must(t, err)
	_ = snd
	o, _ := negotiate(t, a, b)
	os := parse(t, o)
	if os.Media[0].Rejected() || len(os.Media[0].Codecs()) == 0 {
		t.Fatal("sendrecv video without encoders must still offer decodable codecs")
	}
	if !os.Media[1].Rejected() {
		t.Fatal("sendonly video without encoders must be rejected")
	}
	if c := a.Transceivers()[0].Sender().Parameters().Codecs; len(c) != 0 {
		t.Fatalf("send codecs without encoders: %+v", c)
	}
}

func TestRenegotiationAddVideo(t *testing.T) {
	a, b, _ := newPeers(t, probeAll)
	_, err := a.AddTransceiver(mstream.Audio, nil, pc.TransceiverInit{})
	must(t, err)
	negotiate(t, a, b)
	nn := a.o.nn
	_, err = a.AddTransceiver(mstream.Video, nil, pc.TransceiverInit{})
	must(t, err)
	if a.o.nn != nn+1 {
		t.Fatal("no negotiationneeded after adding a transceiver")
	}
	o, ans := negotiate(t, a, b)
	os, as := parse(t, o), parse(t, ans)
	if len(os.Media) != 2 || os.Media[0].Mid() != "0" || os.Media[1].Mid() != "1" || len(as.Media) != 2 {
		t.Fatalf("renegotiation layout: %v", o)
	}
	if os.Origin.SessionVersion < 2 {
		t.Fatal("session version not incremented")
	}
	if len(b.Transceivers()) != 2 {
		t.Fatalf("b transceivers %d", len(b.Transceivers()))
	}
	// Answerer-initiated renegotiation: b turns its audio sendrecv.
	must(t, b.Transceivers()[0].SetDirection("sendrecv"))
	negotiate(t, b, a)
	if d := a.Transceivers()[0].CurrentDirection(); d != "sendrecv" {
		t.Fatalf("a audio current direction %q", d)
	}
}

func TestRollback(t *testing.T) {
	a, b, _ := newPeers(t, probeAll)
	_, err := a.AddTransceiver(mstream.Audio, nil, pc.TransceiverInit{})
	must(t, err)
	o := offer(t, a)
	must(t, setLocal(a, "offer", o))
	if a.Transceivers()[0].Mid() != "0" {
		t.Fatal("mid not set by SLD(offer)")
	}
	must(t, setLocal(a, "rollback", ""))
	if st := a.Snapshot(); st.Signaling != "stable" || st.PendingLocal != nil {
		t.Fatalf("after local rollback %+v", st)
	}
	if a.Transceivers()[0].Mid() != "" {
		t.Fatal("mid kept after rollback")
	}
	must(t, setRemote(b, "offer", o))
	if len(b.Transceivers()) != 1 {
		t.Fatal("SRD(offer) created no transceiver")
	}
	must(t, setRemote(b, "rollback", ""))
	if len(b.Transceivers()) != 0 || b.Snapshot().Signaling != "stable" {
		t.Fatalf("after remote rollback: %d transceivers", len(b.Transceivers()))
	}
	// Glare resolution: both offer, one rolls back and accepts.
	_, err = b.AddTransceiver(mstream.Video, nil, pc.TransceiverInit{})
	must(t, err)
	oa, ob := offer(t, a), offer(t, b)
	must(t, setLocal(a, "offer", oa))
	must(t, setLocal(b, "offer", ob))
	must(t, setLocal(b, "rollback", ""))
	must(t, setRemote(b, "offer", oa))
	ans := answer(t, b)
	must(t, setLocal(b, "answer", ans))
	must(t, setRemote(a, "answer", ans))
	if a.Snapshot().Signaling != "stable" || b.Snapshot().Signaling != "stable" {
		t.Fatal("glare not resolved")
	}
}

func TestICERestart(t *testing.T) {
	a, b, _ := newPeers(t, probeAll)
	_, err := a.AddTransceiver(mstream.Audio, nil, pc.TransceiverInit{})
	must(t, err)
	o1, a1 := negotiate(t, a, b)
	nn := a.o.nn
	a.RestartICE()
	if a.o.nn != nn+1 {
		t.Fatal("restartIce did not fire negotiationneeded")
	}
	o2, a2 := negotiate(t, a, b)
	u := func(s string) string { ss := parse(t, s); return ss.TransportOf(ss.Media[0]).Ufrag }
	if u(o1) == u(o2) {
		t.Fatal("offer ufrag unchanged after restartIce")
	}
	if u(a1) == u(a2) {
		t.Fatal("answer ufrag unchanged after a remote ICE restart")
	}
	o3, _ := negotiate(t, a, b)
	if u(o3) != u(o2) {
		t.Fatal("ufrag changed without restart")
	}
}

func TestStateErrors(t *testing.T) {
	a, _, _ := newPeers(t, probeAll)
	var pe *pc.Error
	err := setRemote(a, "answer", "v=0\r\n")
	if !errors.As(err, &pe) || pe.Name != "InvalidStateError" {
		t.Fatalf("SRD(answer) in stable: %v", err)
	}
	a.CreateAnswer(func(_ string, e error) { err = e })
	if !errors.As(err, &pe) || pe.Name != "InvalidStateError" {
		t.Fatalf("createAnswer in stable: %v", err)
	}
	err = setRemote(a, "offer", "garbage")
	if !errors.As(err, &pe) || pe.Name != "OperationError" {
		t.Fatalf("garbage offer: %v", err)
	}
	err = setRemote(a, "bogus", "v=0\r\n")
	if !errors.As(err, &pe) || pe.Name != "TypeError" {
		t.Fatalf("bad type: %v", err)
	}
	a.Close()
	err = setRemote(a, "offer", "v=0\r\n")
	if !errors.As(err, &pe) || pe.Name != "InvalidStateError" {
		t.Fatalf("after close: %v", err)
	}
}

func TestImplicitSetLocalDescription(t *testing.T) {
	a, b, _ := newPeers(t, probeAll)
	_, err := a.AddTransceiver(mstream.Audio, nil, pc.TransceiverInit{})
	must(t, err)
	must(t, setLocal(a, "", ""))
	o := a.Snapshot().PendingLocal
	if o == nil || o.Type != "offer" {
		t.Fatal("implicit SLD did not create an offer")
	}
	must(t, setRemote(b, "offer", o.SDP))
	must(t, setLocal(b, "", ""))
	ans := b.Snapshot().CurrentLocal
	if ans == nil || ans.Type != "answer" {
		t.Fatal("implicit SLD did not create an answer")
	}
	must(t, setRemote(a, "answer", ans.SDP))
}

func TestDataChannelSection(t *testing.T) {
	a, b, _ := newPeers(t, probeAll)
	if _, err := a.CreateDataChannel(datachannel.Init{Label: "chat", Ordered: true}); err != nil {
		t.Fatal(err)
	}
	if a.o.nn != 1 {
		t.Fatal("no negotiationneeded for the first data channel")
	}
	o, ans := negotiate(t, a, b)
	os, as := parse(t, o), parse(t, ans)
	if len(os.Media) != 1 || !os.Media[0].IsSCTP() || os.Media[0].SCTPPort() != 5000 {
		t.Fatalf("data offer: %s", o)
	}
	if as.Media[0].Rejected() {
		t.Fatal("data section rejected")
	}
	if b.Snapshot().SCTPMaxMessage == 0 {
		t.Fatal("no sctp transport after negotiation")
	}
	if _, err := a.CreateDataChannel(datachannel.Init{Label: "second"}); err != nil {
		t.Fatal(err)
	}
	if a.o.nn != 1 {
		t.Fatal("second data channel must not need negotiation")
	}
}

func TestAddTrackReusesRemoteTransceiver(t *testing.T) {
	a, b, w := newPeers(t, probeAll)
	_, err := a.AddTransceiver(mstream.Audio, nil, pc.TransceiverInit{Direction: "sendrecv"})
	must(t, err)
	o := offer(t, a)
	must(t, setLocal(a, "offer", o))
	// b adds a track before applying the offer: the offer's section takes
	// it (JSEP 5.10).
	tr := mstream.NewTrack(fake.NewAudioSource(w.clk, 48000))
	_, err = b.AddTrack(tr, "x")
	must(t, err)
	must(t, setRemote(b, "offer", o))
	if n := len(b.Transceivers()); n != 1 {
		t.Fatalf("b transceivers %d, want 1", n)
	}
	ans := answer(t, b)
	as := parse(t, ans)
	if as.Media[0].Direction() != "sendrecv" || len(as.Media[0].Msids()) != 1 || as.Media[0].Msids()[0].Stream != "x" {
		t.Fatalf("answer: %s", ans)
	}
}

func TestAnswerCorpusOffers(t *testing.T) {
	files, _ := filepath.Glob("../../testdata/rtc/sdp/*-offer.sdp")
	if len(files) == 0 {
		t.Skip("no corpus")
	}
	for _, f := range files {
		t.Run(filepath.Base(f), func(t *testing.T) {
			raw, err := os.ReadFile(f)
			must(t, err)
			w := newWorld()
			b := w.peer(t, w.tb, probeAll)
			must(t, setRemote(b, "offer", string(raw)))
			ans := answer(t, b)
			as := parse(t, ans)
			rs := parse(t, string(raw))
			if len(as.Media) != len(rs.Media) {
				t.Fatalf("answer has %d m-sections, offer %d", len(as.Media), len(rs.Media))
			}
			accepted := 0
			for i, m := range as.Media {
				if m.Mid() != rs.Media[i].Mid() {
					t.Fatalf("m%d mid %q vs %q", i, m.Mid(), rs.Media[i].Mid())
				}
				if m.Rejected() {
					continue
				}
				accepted++
				if s := as.TransportOf(m).Setup; s != "active" {
					t.Fatalf("m%d setup %q", i, s)
				}
				if m.IsRTP() {
					for _, c := range m.Codecs() {
						found := false
						for _, rc := range rs.Media[i].Codecs() {
							if rc.PT == c.PT && strings.EqualFold(rc.Name, c.Name) {
								found = true
							}
						}
						if !found {
							t.Fatalf("m%d answer PT %d %s not in the offer", i, c.PT, c.Name)
						}
					}
				}
			}
			if accepted == 0 {
				t.Fatal("everything rejected")
			}
			must(t, setLocal(b, "answer", ans))
			if b.Snapshot().Signaling != "stable" {
				t.Fatal("not stable")
			}
		})
	}
}

func TestGeneratedOfferAcceptedByCorpusShape(t *testing.T) {
	// Our offers must parse with the typed accessors the way Chromium's do.
	w := newWorld()
	a := w.peer(t, w.ta, probeAll)
	_, err := a.AddTransceiver(mstream.Video, nil, pc.TransceiverInit{Direction: "sendonly", Streams: []string{"st"},
		SendEncodings: []pc.Encoding{{RID: "q", Active: true}, {RID: "h", Active: true}, {RID: "f", Active: true}}})
	must(t, err)
	o := parse(t, offer(t, a))
	m := o.Media[0]
	if sc, ok := m.Simulcast(); !ok || len(sc.Send) != 3 {
		t.Fatalf("simulcast %+v %v", sc, ok)
	}
	if len(m.RIDs()) != 3 {
		t.Fatal("rids")
	}
	if ex := m.Extmaps(); len(ex) == 0 {
		t.Fatal("no extmaps")
	}
}

func TestCloseStopsEvents(t *testing.T) {
	a, b, _ := newPeers(t, probeAll)
	_, err := a.AddTransceiver(mstream.Audio, nil, pc.TransceiverInit{})
	must(t, err)
	negotiate(t, a, b)
	n := len(a.o.signaling)
	a.Close()
	a.Close()
	if st := a.Snapshot(); st.Signaling != "closed" || st.Connection != "closed" {
		t.Fatalf("after close %+v", st)
	}
	if len(a.o.signaling) != n {
		t.Fatal("event after close")
	}
	if _, err := a.AddTransceiver(mstream.Audio, nil, pc.TransceiverInit{}); err == nil {
		t.Fatal("addTransceiver after close")
	}
	for _, tr := range a.Transceivers() {
		if tr.CurrentDirection() != "stopped" {
			t.Fatal("transceiver not stopped by close")
		}
	}
}

// TestAnswererCodecPreferences: the answerer's setCodecPreferences order
// wins over the offer's (Chromium; webrtc samples change-codecs): with
// H.264 preferred, the answer lists H.264 first and both sides send it.
func TestAnswererCodecPreferences(t *testing.T) {
	a, b, _ := newPeers(t, probeAll)
	_, err := a.AddTransceiver(mstream.Video, nil, pc.TransceiverInit{Direction: "sendonly"})
	must(t, err)
	o := offer(t, a)
	must(t, setLocal(a, "offer", o))
	must(t, setRemote(b, "offer", o))
	if first := parse(t, o).Media[0].Codecs()[0].Name; !strings.EqualFold(first, "VP8") {
		t.Fatalf("offer starts with %s, want VP8 (test premise)", first)
	}
	caps := b.ProbeCapabilities(mstream.Video, false).Codecs
	var prefs []pc.CodecCapability
	for _, c := range caps {
		if strings.EqualFold(c.MimeType, "video/H264") {
			prefs = append(prefs, c)
		}
	}
	for _, c := range caps {
		if !strings.EqualFold(c.MimeType, "video/H264") {
			prefs = append(prefs, c)
		}
	}
	if len(prefs) == 0 || !strings.EqualFold(prefs[0].MimeType, "video/H264") {
		t.Skip("no H.264 receive capability in this build")
	}
	must(t, b.Transceivers()[0].SetCodecPreferences(prefs))
	ans := answer(t, b)
	if first := parse(t, ans).Media[0].Codecs()[0].Name; !strings.EqualFold(first, "H264") {
		t.Fatalf("answer starts with %s, want H264:\n%s", first, ans)
	}
	must(t, setLocal(b, "answer", ans))
	must(t, setRemote(a, "answer", ans))
	if got := a.Transceivers()[0].Sender().Parameters().Codecs; len(got) == 0 || !strings.EqualFold(got[0].MimeType, "video/H264") {
		t.Fatalf("offerer sends %v, want H264 first", got)
	}
}

// TestTrackEventsAfterSignalingChange: track events fire after
// signalingstatechange (webrtc-pc 4.4.1.6), for a remote offer and a
// remote answer: the binding refreshes pc.remoteDescription on the state
// change, and lib-jitsi-meet's track handler looks the m-line up there.
func TestTrackEventsAfterSignalingChange(t *testing.T) {
	a, b, w := newPeers(t, probeAll)
	_, err := a.AddTrack(mstream.NewTrack(fake.NewAudioSource(w.clk, 48000)), "s")
	must(t, err)
	off := offer(t, a)
	must(t, setLocal(a, "offer", off))
	must(t, setRemote(b, "offer", off))
	if got := strings.Join(b.o.order, ","); got != "have-remote-offer,track" {
		t.Errorf("remote offer: events %s", got)
	}
	ans := answer(t, b)
	must(t, setLocal(b, "answer", ans))
	must(t, setRemote(a, "answer", ans))
	// b now sends too: a sees its track on the answer.
	_, err = b.AddTrack(mstream.NewTrack(fake.NewAudioSource(w.clk, 48000)), "s2")
	must(t, err)
	a.o.order = nil
	off2 := offer(t, b)
	must(t, setLocal(b, "offer", off2))
	must(t, setRemote(a, "offer", off2))
	ans2 := answer(t, a)
	must(t, setLocal(a, "answer", ans2))
	must(t, setRemote(b, "answer", ans2))
	if got := strings.Join(a.o.order, ","); !strings.HasPrefix(got, "have-remote-offer,track") {
		t.Errorf("renegotiated offer: events %s", got)
	}
}

// TestRemoteMuteCallbackMayCallBack: a remote description that stops the
// remote sending mutes the receiver track; its mute handlers run without
// the PeerConnection lock held, so they may query the connection.
func TestRemoteMuteCallbackMayCallBack(t *testing.T) {
	a, b, w := newPeers(t, probeAll)
	src := fake.NewAudioSource(w.clk, 48000)
	s, err := a.AddTrack(mstream.NewTrack(src), "s")
	must(t, err)
	negotiate := func() {
		t.Helper()
		off := offer(t, a)
		must(t, setLocal(a, "offer", off))
		must(t, setRemote(b, "offer", off))
		ans := answer(t, b)
		must(t, setLocal(b, "answer", ans))
		must(t, setRemote(a, "answer", ans))
	}
	negotiate()
	if len(b.o.tracks) != 1 {
		t.Fatalf("ontrack %d", len(b.o.tracks))
	}
	src.Start() // media unmutes the receiver track
	for i := 0; i < 100 && b.o.tracks[0].Receiver().Track().Muted(); i++ {
		w.clk.Advance(10 * time.Millisecond)
	}
	if b.o.tracks[0].Receiver().Track().Muted() {
		t.Fatal("receiver track still muted with media flowing")
	}
	muted := make(chan string, 4)
	b.o.tracks[0].Receiver().Track().OnMute(func(m bool) {
		if m {
			muted <- b.Snapshot().Signaling // takes b's lock
		}
	})
	must(t, a.RemoveTrack(s))
	done := make(chan struct{})
	go func() { negotiate(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("deadlock: setRemoteDescription stuck in the mute handler")
	}
	select {
	case st := <-muted:
		t.Logf("muted in state %s", st)
	default:
		t.Error("receiver track not muted")
	}
}
