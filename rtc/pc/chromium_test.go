package pc_test

// A call between our PeerConnection (Go side, real sockets, real Opus
// and VP8 codecs) and headless Chromium running the signal test page
// call.html (design d.2 item 3). Lab hosts only:
//
//	BROWSER_RTC_CHROMIUM=1 go test ./rtc/pc -run Chromium -v
//
// Chromium (the polite peer) offers audio, video and a negotiated data
// channel; we answer, sending a 440 Hz tone through our Opus encoder and
// receiving Chromium's audio and VP8 video (we have no video encoder
// without the hardware layer, so video is receive-only: the normal case
// of "offer only what the capability probe reports").

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/websocket"

	"browser/internal/rtctest/chromium"
	"browser/internal/rtctest/fake"
	"browser/internal/rtctest/signal"
	"browser/internal/rtctest/vnet"
	"browser/media/mstream"
	"browser/rtc"
	"browser/rtc/datachannel"
	"browser/rtc/pc"

	_ "browser/media/codec/audio/opus"
	_ "browser/media/codec/video/vp8"
)

type sigMessage struct {
	To   string          `json:"to,omitempty"`
	From string          `json:"from,omitempty"`
	Type string          `json:"type"`
	Data json.RawMessage `json:"data,omitempty"`
}

type candJSON struct {
	Candidate        string  `json:"candidate"`
	SDPMid           *string `json:"sdpMid"`
	SDPMLineIndex    *uint16 `json:"sdpMLineIndex"`
	UsernameFragment *string `json:"usernameFragment"`
}

// chromeObs is our observer: candidates go to Chromium over signaling.
type chromeObs struct {
	send   func(typ string, data any)
	tracks []*pc.Transceiver
	conn   string
}

func (o *chromeObs) OnICECandidate(c *pc.ICECandidateInit, _ string) {
	if c == nil {
		o.send("candidate", nil)
		return
	}
	o.send("candidate", candJSON{Candidate: c.Candidate, SDPMid: c.SDPMid, SDPMLineIndex: c.SDPMLineIndex, UsernameFragment: c.UsernameFragment})
}
func (o *chromeObs) OnICECandidateError(string, int, string, int, string) {}
func (o *chromeObs) OnTrack(_ *pc.Receiver, t *pc.Transceiver, _ []*mstream.Stream) {
	o.tracks = append(o.tracks, t)
}
func (o *chromeObs) OnDataChannel(*pc.DataChannel)     {}
func (o *chromeObs) OnSignalingStateChange(string)     {}
func (o *chromeObs) OnICEConnectionStateChange(string) {}
func (o *chromeObs) OnICEGatheringStateChange(string)  {}
func (o *chromeObs) OnConnectionStateChange(s string)  { o.conn = s }
func (o *chromeObs) OnNegotiationNeeded()              {}

// pongObs answers the page's pings.
type pongObs struct {
	dc    *pc.DataChannel
	open  bool
	pings int
}

func (o *pongObs) OnOpen() { o.open = true }
func (o *pongObs) OnMessage(_ bool, data []byte) {
	s := string(data)
	if strings.Contains(s, `"t":"ping"`) {
		o.pings++
		_ = o.dc.Send(false, []byte(strings.Replace(s, `"t":"ping"`, `"t":"pong"`, 1)))
	}
}
func (o *pongObs) OnBufferedAmountLow() {}
func (o *pongObs) OnClosing()           {}
func (o *pongObs) OnClose()             {}
func (o *pongObs) OnError(error)        {}

func TestChromiumCall(t *testing.T) {
	if os.Getenv("BROWSER_RTC_CHROMIUM") != "1" {
		t.Skip("set BROWSER_RTC_CHROMIUM=1 to run against Chromium")
	}
	if chromium.FindChromium() == "" {
		t.Skip("chromium not found")
	}
	b, err := chromium.Launch(chromium.Options{DisableMDNS: true})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	t.Logf("chromium %s", b.Version())
	t.Run("ChromiumOffers", func(t *testing.T) { chromiumCall(t, b, false) })
	t.Run("WeOffer", func(t *testing.T) { chromiumCall(t, b, true) })
}

// chromiumCall runs one call. call.html uses perfect negotiation with
// the larger peer id polite, so we (the smaller id) are impolite: with
// weOffer we offer as soon as Chromium joins and ignore its colliding
// offer, and Chromium rolls back and answers ours; otherwise we only
// answer.
func chromiumCall(t *testing.T, b *chromium.Browser, weOffer bool) {
	srv := httptest.NewServer(signal.New(signal.Config{}).Handler())
	defer srv.Close()
	room := fmt.Sprintf("pc%d", time.Now().UnixNano()%1e9)
	me, chrome := "aaago", "mmmchrome"

	ws, err := websocket.Dial(strings.Replace(srv.URL, "http", "ws", 1)+"/ws?room="+room+"&peer="+me, "", srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()
	in := make(chan sigMessage, 256)
	go func() {
		defer close(in)
		for {
			var m sigMessage
			if websocket.JSON.Receive(ws, &m) != nil {
				return
			}
			in <- m
		}
	}()
	send := func(typ string, data any) {
		raw, _ := json.Marshal(data)
		_ = websocket.JSON.Send(ws, sigMessage{To: chrome, Type: typ, Data: raw})
	}

	loop := make(pageLoop, 4096)
	env := &pc.Env{Net: pc.SystemNet(), Clock: rtc.SystemClock, Post: loop.post,
		Policy: func() rtc.Policy { return rtc.Policy{IPHandling: rtc.AllInterfaces, AllowLoopback: true} }}
	p, err := pc.New(env, pc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	obs := &chromeObs{send: send}
	p.SetObserver(obs)

	// A 440 Hz tone on a virtual clock driven in real time.
	clk := vnet.NewClock(time.Now())
	tone := fake.NewAudioSource(clk, 48000)
	if _, err := p.AddTrack(mstream.NewTrack(tone), "gostream"); err != nil {
		t.Fatal(err)
	}
	tone.Start()
	if weOffer {
		if _, err := p.AddTransceiver(mstream.Video, nil, pc.TransceiverInit{Direction: "recvonly"}); err != nil {
			t.Fatal(err)
		}
	}
	id := uint16(0)
	dc, err := p.CreateDataChannel(datachannel.Init{Label: "ping", Ordered: true, Negotiated: true, ID: &id})
	if err != nil {
		t.Fatal(err)
	}
	po := &pongObs{dc: dc}
	dc.SetObserver(po)

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	peer, err := b.OpenPeer(ctx, srv.URL+"/call.html?room="+room+"&peer="+chrome+"&fake=1&dc=1&report=1")
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()

	makingOffer := false
	offer := func() {
		makingOffer = true
		p.CreateOffer(pc.OfferOptions{}, func(o string, err error) {
			if err != nil {
				makingOffer = false
				t.Errorf("createOffer: %v", err)
				return
			}
			p.SetLocalDescription("offer", o, func(err error) {
				makingOffer = false
				if err != nil {
					t.Errorf("SLD(offer): %v", err)
					return
				}
				send("description", map[string]string{"type": "offer", "sdp": o})
			})
		})
	}
	ignoreOffer := false

	sink := &fake.FrameSink{}
	var audioRx *pc.Receiver
	attached := false
	pcm := make([]float32, 960)
	audible := 0
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	deadline := time.Now().Add(60 * time.Second)
	var rep chromium.ConnReport
	lastRep := time.Now()
	fail := func(msg string) {
		t.Helper()
		r, _ := peer.Report(context.Background())
		t.Fatalf("%s: ours %+v, chromium %s", msg, p.Snapshot(), r.Raw)
	}
	var stats *pc.Report
	statsAsked := false
	for {
		if time.Now().After(deadline) {
			fail("timed out")
		}
		select {
		case fn := <-loop:
			fn()
		case <-tick.C:
			clk.Advance(10 * time.Millisecond)
			if audioRx != nil && audioRx.ReadAudio(time.Now(), pcm) {
				for _, v := range pcm {
					if v > 0.01 || v < -0.01 {
						audible++
						break
					}
				}
			}
		case m, ok := <-in:
			if !ok {
				fail("signaling closed")
			}
			switch m.Type {
			case "join":
				if weOffer && m.From == chrome {
					offer()
				}
			case "description":
				var d struct{ Type, SDP string }
				if json.Unmarshal(m.Data, &d) != nil {
					continue
				}
				collision := d.Type == "offer" && (makingOffer || p.Snapshot().Signaling != "stable")
				if ignoreOffer = collision; collision {
					t.Logf("ignoring Chromium's colliding offer (we are impolite)")
					continue
				}
				p.SetRemoteDescription(d.Type, d.SDP, func(err error) {
					if err != nil {
						t.Errorf("SRD(%s): %v\n%s", d.Type, err, d.SDP)
						return
					}
					if d.Type != "offer" {
						return
					}
					p.CreateAnswer(func(ans string, err error) {
						if err != nil {
							t.Errorf("createAnswer: %v", err)
							return
						}
						p.SetLocalDescription("answer", ans, func(err error) {
							if err != nil {
								t.Errorf("SLD(answer): %v", err)
								return
							}
							send("description", map[string]string{"type": "answer", "sdp": ans})
						})
					})
				})
			case "candidate":
				var c candJSON
				if len(m.Data) == 0 || string(m.Data) == "null" || json.Unmarshal(m.Data, &c) != nil {
					p.AddICECandidate(pc.ICECandidateInit{}, nil)
					continue
				}
				p.AddICECandidate(pc.ICECandidateInit{Candidate: c.Candidate, SDPMid: c.SDPMid, SDPMLineIndex: c.SDPMLineIndex,
					UsernameFragment: c.UsernameFragment}, func(err error) {
					if err != nil && !ignoreOffer {
						t.Logf("addIceCandidate(%s): %v", c.Candidate, err)
					}
				})
			}
		}
		if t.Failed() {
			fail("negotiation failed")
		}
		if !attached {
			for _, tr := range obs.tracks {
				if tr.Kind() == mstream.Video {
					tr.Receiver().Track().AddVideoSink(sink)
					attached = true
				} else if audioRx == nil {
					audioRx = tr.Receiver()
				}
			}
		}
		if stats != nil {
			checkChromiumStats(t, *stats)
			cur := p.Snapshot().CurrentLocal
			if cur == nil || (cur.Type == "offer") != weOffer {
				t.Errorf("current local description %+v, want offer=%v", cur, weOffer)
			}
			return
		}
		if time.Since(lastRep) > time.Second && !statsAsked {
			lastRep = time.Now()
			r, err := peer.Report(ctx)
			if err == nil {
				rep = r.Conns[me]
			}
			inAudio := 0.0
			for _, s := range rep.Totals.Inbound {
				if s.Kind == "audio" {
					inAudio += s.Packets
				}
			}
			t.Logf("ours: conn %s, video frames %d, audible %d, pings %d; chromium: %s, inbound audio packets %.0f, audio %+v",
				obs.conn, sink.Count(), audible, po.pings, rep.ConnectionState, inAudio, rep.Audio)
			heard := 0.0
			if rep.Audio != nil {
				heard = rep.Audio.DominantHz
			}
			if obs.conn == "connected" && sink.Count() > 60 && audible > 100 && po.pings > 3 && inAudio > 200 &&
				rep.DC != nil && rep.DC.Received > 3 && heard > 420 && heard < 460 {
				statsAsked = true
				p.GetStats(nil, func(r pc.Report) { stats = &r })
			}
		}
	}
}

// checkChromiumStats checks our report after a call with Chromium.
func checkChromiumStats(t *testing.T, r pc.Report) {
	t.Helper()
	var video, audioIn, audioOut, pair bool
	for _, s := range r.Stats {
		f := s.Fields
		switch s.Type {
		case "inbound-rtp":
			if f["kind"] == "video" {
				n, _ := f["framesDecoded"].(uint64)
				video = n > 30
			} else {
				n, _ := f["packetsReceived"].(uint32)
				audioIn = n > 100
			}
		case "outbound-rtp":
			n, _ := f["packetsSent"].(uint64)
			audioOut = n > 100
		case "candidate-pair":
			if f["selected"] == true && f["state"] == "succeeded" {
				pair = true
			}
		}
	}
	if !video || !audioIn || !audioOut || !pair {
		for _, s := range r.Stats {
			t.Logf("%s %s %v", s.Type, s.ID, s.Fields)
		}
		t.Errorf("stats: video decoded %v, audio in %v, audio out %v, selected pair %v", video, audioIn, audioOut, pair)
	}
}
