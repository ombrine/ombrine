package pc

// Encoded transforms (WebRTC Encoded Transform: RTCRtpScriptTransform, and
// Chromium's createEncodedStreams). A transform takes the encoded frames of
// a sender between the encoder and the packetizer, and those of a receiver
// between the jitter buffer (video) or the depacketizer (audio) and the
// decoder. The page (usually in a Worker) reads them, changes their bytes
// (end-to-end encryption: Discord's DAVE, Jitsi, Webex) and writes them
// back; written frames continue down the original path.
//
// The core side is goroutine-safe and never blocks the media goroutines:
// the sink must queue the frame and return. Frames the page never writes
// back are simply lost (a receiver then asks for a key frame when it
// needs one); written frames are bounded per frame and queued on the
// transport loop or the decode worker, whose queues are bounded too.

import (
	"sync"
	"sync/atomic"
	"time"

	"browser/media"
	"browser/media/mstream"
	"browser/rtc"
	"browser/rtc/rtp"
)

// Frame size bounds for frames written back by a transform: an audio
// frame must fit one RTP packet; a video frame is bounded like a decoder
// input.
const (
	maxTransformVideoFrame = 8 << 20
	maxDecodeInjected      = 64 // frames queued for the decode worker
)

// EncodedFrame is one encoded frame crossing a transform. Data belongs to
// the frame (a copy of the encoder or jitter buffer output); the other
// fields are RTCEncodedVideoFrameMetadata / RTCEncodedAudioFrameMetadata.
type EncodedFrame struct {
	Video bool
	Data  []byte
	// Key is true for video key frames ("key"), false for delta frames.
	Key            bool
	Timestamp      uint32 // RTP timestamp
	SSRC           uint32
	PayloadType    uint8
	CSRCs          []uint32
	SequenceNumber int // received audio only; -1 otherwise
	MimeType       string
	RID            string // sender simulcast layer, "" without simulcast

	// Video.
	Width, Height int
	FrameID       int64
	Dependencies  []int64
	TemporalIndex int
	SpatialIndex  int

	// AudioLevel is the RFC 6464 level of a sent audio frame (-dBov,
	// 0..127), -1 when unknown.
	AudioLevel  int
	CaptureTime time.Time // sender: capture time; zero when unknown
	ReceiveTime time.Time // receiver: arrival of the last packet

	origin *frameOrigin
}

// Owner reports the sender or receiver the frame came from (nil for a
// frame built by the page): the binding uses it to refuse frames written
// to another transform.
func (f *EncodedFrame) Owner() any {
	if f == nil || f.origin == nil {
		return nil
	}
	if f.origin.snd != nil {
		return f.origin.snd
	}
	return f.origin.rcv
}

// Clone returns a copy of f with its own Data (RTCEncodedVideoFrame
// constructor, structured clone). The copy keeps the origin, so it can be
// written back to the same transform.
func (f *EncodedFrame) Clone() *EncodedFrame {
	c := *f
	c.Data = append([]byte(nil), f.Data...)
	c.CSRCs = append([]uint32(nil), f.CSRCs...)
	c.Dependencies = append([]int64(nil), f.Dependencies...)
	return &c
}

// frameOrigin is where a frame came from and what is needed to continue
// its path once it is written back.
type frameOrigin struct {
	tc  *transportController
	snd *Sender
	rcv *Receiver

	ss    *sendStream // sender: the stream (simulcast layer) it was encoded for
	unit  rtp.Unit    // sender video (Data replaced on write)
	level int         // sender audio

	rx     *rxState
	hdr    rtp.Header    // receiver audio: a copy without extensions
	dec    *decodeWorker // receiver video
	sample media.Sample  // receiver video (Data replaced on write)
	render time.Time
	w, h   int
}

// FrameSink receives the frames of a transform. It runs on media
// goroutines (the transport loop, the decode worker) and must not block:
// queue the frame and return.
type FrameSink func(f *EncodedFrame)

// TransformPort is an installed transform: frames go to its sink, and
// Write sends them on.
type TransformPort struct {
	sink   FrameSink
	snd    *Sender
	rcv    *Receiver
	closed atomic.Bool

	frameID atomic.Int64 // receiver video: frame ids

	// Statistics.
	Delivered, Written, Dropped atomic.Uint64
}

// SetTransform installs a transform on the sender (nil sink removes it:
// frames go straight to the packetizer again). The previous port, if
// any, is closed. A key frame is requested so the new transform starts
// from one.
func (s *Sender) SetTransform(sink FrameSink) *TransformPort {
	var tp *TransformPort
	if sink != nil {
		tp = &TransformPort{sink: sink, snd: s}
	}
	if old := s.xform.Swap(tp); old != nil {
		old.closed.Store(true)
	}
	if tp != nil {
		_ = tp.RequestKeyFrame("")
	}
	return tp
}

// SetTransform installs a transform on the receiver (nil sink removes
// it). A key frame is requested from the remote sender.
func (r *Receiver) SetTransform(sink FrameSink) *TransformPort {
	var tp *TransformPort
	if sink != nil {
		tp = &TransformPort{sink: sink, rcv: r}
	}
	if old := r.xform.Swap(tp); old != nil {
		old.closed.Store(true)
	}
	if tp != nil {
		_ = tp.RequestKeyFrame("")
	}
	return tp
}

// Close uninstalls the transform if it is still the installed one.
func (tp *TransformPort) Close() {
	if tp == nil || !tp.closed.CompareAndSwap(false, true) {
		return
	}
	if tp.snd != nil {
		tp.snd.xform.CompareAndSwap(tp, nil)
	} else if tp.rcv != nil {
		tp.rcv.xform.CompareAndSwap(tp, nil)
	}
}

// Closed reports whether the port was replaced or closed.
func (tp *TransformPort) Closed() bool { return tp == nil || tp.closed.Load() }

func (tp *TransformPort) pc() *PeerConnection {
	if tp.snd != nil {
		return tp.snd.t.pc
	}
	return tp.rcv.t.pc
}

func (tp *TransformPort) deliver(f *EncodedFrame) {
	if tp.closed.Load() {
		tp.Dropped.Add(1)
		return
	}
	tp.Delivered.Add(1)
	func() {
		defer func() { _ = recover() }() // a sink must never take the media path down
		tp.sink(f)
	}()
}

// RequestKeyFrame asks for a key frame: a sender's encoder makes one for
// the layer rid (every layer when ""); a receiver sends a PLI
// (RTCRtpScriptTransformer.generateKeyFrame / sendKeyFrameRequest).
func (tp *TransformPort) RequestKeyFrame(rid string) error {
	if tp == nil || tp.closed.Load() {
		return rtc.ErrClosed
	}
	p := tp.pc()
	p.mu.Lock()
	tc, closed := p.tc, p.closed
	p.mu.Unlock()
	if closed {
		return rtc.ErrClosed
	}
	if tc == nil {
		return nil // nothing flows yet: the first frame is a key frame
	}
	if tp.snd != nil {
		s := tp.snd
		p.loop.do(func() {
			ss := tc.sends[s]
			if tc.closed || ss == nil {
				return
			}
			for _, l := range ss.all() {
				if (rid == "" || l.rid == rid) && l.pipe != nil {
					l.pipe.requestKeyFrame()
				}
			}
		})
		return nil
	}
	r := tp.rcv
	p.loop.do(func() {
		rx := tc.rx[r.t]
		if tc.closed || rx == nil || rx.vjb == nil {
			return
		}
		rx.vjb.RequestKeyFrame()
		tc.pollRx(rx)
	})
	return nil
}

// Write sends a frame on: to the packetizer (sender) or the decoder
// (receiver). Frames of another sender or receiver are ignored, as are
// frames whose stream went away meanwhile. Goroutine-safe.
func (tp *TransformPort) Write(f *EncodedFrame) error {
	if tp == nil || tp.closed.Load() {
		return rtc.ErrClosed
	}
	if f == nil {
		return nil
	}
	o := f.origin
	if o == nil || (tp.snd != nil && o.snd != tp.snd) || (tp.rcv != nil && o.rcv != tp.rcv) {
		tp.Dropped.Add(1)
		return nil
	}
	data := f.Data
	if f.Video && len(data) > maxTransformVideoFrame || !f.Video && len(data) > rtpPayloadMax {
		tp.Dropped.Add(1)
		return rtc.ErrTooLarge
	}
	tp.Written.Add(1)
	tc := o.tc
	switch {
	case o.ss != nil:
		ss, video, unit, level, ts := o.ss, f.Video, o.unit, o.level, f.Timestamp
		tc.p.loop.do(func() {
			if tc.closed || ss.dead {
				return
			}
			if video {
				u := unit
				u.Data = data
				u.Timestamp = ts
				tc.packetize(ss, &u)
				return
			}
			tc.writeRTP(ss, data, false, ts, level, nil)
		})
	case o.dec != nil:
		s := o.sample
		s.Data = data
		o.dec.inject(injected{s: s, render: o.render, w: o.w, h: o.h})
	case o.rx != nil:
		rx, h := o.rx, o.hdr
		tc.p.loop.do(func() {
			if tc.closed || tc.rx[rx.t] != rx || rx.ssrc != h.SSRC {
				return
			}
			if rx.neteq == nil {
				rx.neteq = tc.newNetEq(rx)
				rx.t.receiver.source.setAudio(rx.neteq)
			}
			rx.neteq.Insert(tc.p.env.now(), &h, data)
		})
	}
	return nil
}

// mimeOf is the frame's MIME type ("video/VP8", "audio/opus").
func mimeOf(kind mstream.Kind, c negCodec) string {
	t := "audio/"
	if kind == mstream.Video {
		t = "video/"
	}
	return t + c.desc.SDPName
}

// transformSentAudio hands a sent audio frame to the sender's transform;
// false when there is none (loop).
func (tc *transportController) transformSentAudio(ss *sendStream, payload []byte, ts uint32, level int) bool {
	tp := ss.s.xform.Load()
	if tp == nil {
		return false
	}
	tp.deliver(&EncodedFrame{Data: payload, Timestamp: ts, SSRC: ss.ssrc, PayloadType: ss.codec.PT,
		SequenceNumber: -1, MimeType: mimeOf(mstream.Audio, ss.codec), RID: ss.rid, AudioLevel: level,
		origin: &frameOrigin{tc: tc, snd: ss.s, ss: ss, level: level}})
	return true
}

// transformSentVideo hands a sent video frame to the sender's transform;
// false when there is none (loop).
func (tc *transportController) transformSentVideo(ss *sendStream, u *rtp.Unit) bool {
	tp := ss.s.xform.Load()
	if tp == nil {
		return false
	}
	id := tp.frameID.Add(1)
	var deps []int64
	if !u.Key && id > 1 {
		deps = []int64{id - 1}
	}
	w, h := u.Width, u.Height
	if vp, ok := ss.pipe.(*videoPipeline); ok && (w == 0 || h == 0) {
		w, h = vp.frameSize()
	}
	unit := *u
	unit.Data = nil
	tp.deliver(&EncodedFrame{Video: true, Data: u.Data, Key: u.Key, Timestamp: u.Timestamp, SSRC: ss.ssrc,
		PayloadType: ss.codec.PT, SequenceNumber: -1, MimeType: mimeOf(mstream.Video, ss.codec), RID: ss.rid,
		Width: w, Height: h, FrameID: id, Dependencies: deps, TemporalIndex: u.TemporalID, SpatialIndex: u.SpatialID,
		AudioLevel: -1, origin: &frameOrigin{tc: tc, snd: ss.s, ss: ss, unit: unit}})
	return true
}

// transformRecvAudio hands a received audio packet's payload to the
// receiver's transform; false when there is none (loop).
func (tc *transportController) transformRecvAudio(rx *rxState, h *rtp.Header, payload []byte, now time.Time) bool {
	tp := rx.t.receiver.xform.Load()
	if tp == nil {
		return false
	}
	hc := rtp.Header{Marker: h.Marker, PayloadType: h.PayloadType, SequenceNumber: h.SequenceNumber,
		Timestamp: h.Timestamp, SSRC: h.SSRC}
	var csrcs []uint32
	if len(h.CSRC) > 0 {
		csrcs = append(csrcs, h.CSRC...)
	}
	c := rx.codecs[h.PayloadType]
	tp.deliver(&EncodedFrame{Data: append([]byte(nil), payload...), Timestamp: h.Timestamp, SSRC: h.SSRC,
		PayloadType: h.PayloadType, CSRCs: csrcs, SequenceNumber: int(h.SequenceNumber),
		MimeType: mimeOf(mstream.Audio, c), AudioLevel: -1, ReceiveTime: now,
		origin: &frameOrigin{tc: tc, rcv: rx.t.receiver, rx: rx, hdr: hc}})
	return true
}

// transformRecvVideo hands an assembled video frame to the receiver's
// transform (decode worker); false when there is none. The caller still
// releases f.
func (d *decodeWorker) transformRecvVideo(f *frameForTransform) bool {
	tp := d.rx.t.receiver.xform.Load()
	if tp == nil {
		return false
	}
	id := tp.frameID.Add(1)
	var deps []int64
	if !f.sample.Key && id > 1 {
		deps = []int64{id - 1}
	}
	s := f.sample
	data := append([]byte(nil), s.Data...)
	s.Data = nil
	tp.deliver(&EncodedFrame{Video: true, Data: data, Key: f.sample.Key, Timestamp: f.rtpTS, SSRC: f.ssrc,
		PayloadType: d.codec.PT, SequenceNumber: -1, MimeType: mimeOf(mstream.Video, d.codec),
		Width: f.w, Height: f.h, FrameID: id, Dependencies: deps, TemporalIndex: f.tid, SpatialIndex: f.sid,
		AudioLevel: -1, ReceiveTime: f.now,
		origin: &frameOrigin{tc: d.tc, rcv: d.rx.t.receiver, rx: d.rx, dec: d, sample: s, render: f.render, w: f.w, h: f.h}})
	return true
}

// frameForTransform is what transformRecvVideo needs of a vjb frame.
type frameForTransform struct {
	sample         media.Sample
	render, now    time.Time
	rtpTS, ssrc    uint32
	w, h, tid, sid int
}

// decodeInjector holds frames written back by a receiver transform until
// the decode worker decodes them.
type decodeInjector struct {
	mu   sync.Mutex
	q    []injected
	wake chan struct{}
}

type injected struct {
	s      media.Sample
	render time.Time
	w, h   int
}

// inject queues a transformed frame for decoding (any goroutine). A full
// queue drops the frame; the decoder then waits for a key frame.
func (d *decodeWorker) inject(in1 injected) {
	select {
	case <-d.stopc:
		return
	default:
	}
	in := &d.injector
	in.mu.Lock()
	if len(in.q) >= maxDecodeInjected {
		in.q = in.q[:0]
		in.mu.Unlock()
		d.dropInjected.Store(true)
		return
	}
	in.q = append(in.q, in1)
	in.mu.Unlock()
	if d.inline {
		d.tc.p.loop.do(func() { d.step() })
		return
	}
	select {
	case in.wake <- struct{}{}:
	default:
	}
}

// takeInjected returns the queued transformed frames.
func (d *decodeWorker) takeInjected() []injected {
	in := &d.injector
	in.mu.Lock()
	q := in.q
	in.q = nil
	in.mu.Unlock()
	return q
}
