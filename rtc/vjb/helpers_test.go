package vjb

import (
	"encoding/binary"
	"time"

	"browser/internal/rtctest/vnet"
	"browser/rtc"
	"browser/rtc/rtp"
)

// testDepacketizer reads the test payload format:
//
//	0 flags: 1 start, 2 end, 4 key, 8 has picture id, 16 has TL0PICIDX
//	1 temporal id
//	2 picture id (uint16, 15 bits)
//	4 TL0PICIDX
//	5 data
type testDepacketizer struct{}

const testHdr = 5

func (testDepacketizer) Push(h *rtp.Header, p []byte) (rtp.PacketInfo, error) {
	if len(p) < testHdr {
		return rtp.PacketInfo{}, rtc.ErrCorrupt
	}
	info := rtp.PacketInfo{
		StartOfFrame: p[0]&1 != 0,
		EndOfFrame:   p[0]&2 != 0,
		Key:          p[0]&4 != 0,
		TemporalID:   int(p[1]),
		PictureID:    -1,
		TL0PicIdx:    -1,
		Payload:      p[testHdr:],
	}
	if p[0]&8 != 0 {
		info.PictureID = int(binary.BigEndian.Uint16(p[2:]) & 0x7fff)
	}
	if p[0]&16 != 0 {
		info.TL0PicIdx = int(p[4])
	}
	return info, nil
}

// sentPacket is one packet of the test sender's history.
type sentPacket struct {
	h       rtp.Header
	payload []byte
	frame   int
}

// sender produces frames in the test payload format at fps, packets of
// at most mtu data bytes.
type sender struct {
	fps        float64
	keyEvery   int // 0: only the first frame and on request
	layers     int // temporal layers (1..3), VP8-style pattern 0,2,1,2
	usePID     bool
	frameBytes int
	keyBytes   int
	mtu        int

	seq     uint16
	ts      uint32
	frame   int
	pid     int
	tl0     int
	keyReq  bool
	history map[uint16]sentPacket
}

func newSender() *sender {
	return &sender{fps: 30, layers: 1, usePID: true, frameBytes: 3000, keyBytes: 12000, mtu: 1000, ts: 1000, history: map[uint16]sentPacket{}}
}

// tidOf returns the temporal layer of frame n.
func (s *sender) tidOf(n int) int {
	switch s.layers {
	case 2:
		return n % 2
	case 3:
		return [4]int{0, 2, 1, 2}[n%4]
	}
	return 0
}

// nextFrame returns the packets of the next frame.
func (s *sender) nextFrame() []sentPacket {
	key := s.frame == 0 || s.keyReq || (s.keyEvery > 0 && s.frame%s.keyEvery == 0)
	s.keyReq = false
	tid := s.tidOf(s.frame)
	if key {
		tid = 0
	}
	if tid == 0 && s.frame > 0 {
		s.tl0++
	}
	size := s.frameBytes
	if key {
		size = s.keyBytes
	}
	data := make([]byte, size)
	for i := range data {
		data[i] = byte(s.frame + i)
	}
	binary.BigEndian.PutUint32(data, uint32(s.frame))
	var out []sentPacket
	for off := 0; off < len(data); off += s.mtu {
		end := min(off+s.mtu, len(data))
		p := make([]byte, testHdr+end-off)
		if off == 0 {
			p[0] |= 1
		}
		if end == len(data) {
			p[0] |= 2
		}
		if key {
			p[0] |= 4
		}
		if s.usePID {
			p[0] |= 8
			binary.BigEndian.PutUint16(p[2:], uint16(s.pid&0x7fff))
			if s.layers > 1 {
				p[0] |= 16
				p[4] = byte(s.tl0)
			}
		}
		p[1] = byte(tid)
		copy(p[testHdr:], data[off:end])
		sp := sentPacket{h: rtp.Header{PayloadType: 96, SequenceNumber: s.seq, Timestamp: s.ts, SSRC: 7, Marker: end == len(data)}, payload: p, frame: s.frame}
		s.history[s.seq] = sp
		s.seq++
		out = append(out, sp)
	}
	s.frame++
	s.pid++
	s.ts += uint32(90000 / s.fps)
	return out
}

// frameNumber reads the frame counter at the start of an assembled frame.
func frameNumber(b []byte) int {
	if len(b) < 4 {
		return -1
	}
	return int(binary.BigEndian.Uint32(b))
}

// callSim runs a sender -> hop -> Stream -> decoder loop on a virtual
// clock, with NACK/RTX and key frame requests answered over a return hop.
type callSim struct {
	clk       *vnet.Clock
	fwd, back *vnet.Hop
	snd       *sender
	rx        *Stream
	start     time.Time

	dropFrame    func(frame int, rtx bool) bool // extra drops by frame
	ignorePLIFor time.Duration
	delivered    []int
	renderTimes  []time.Time
	deliverTimes []time.Time
	plis         []time.Time
	nacks        int
	captureOf    map[int]time.Time
	glassDelay   []time.Duration
}

func newCallSim(link vnet.LinkConfig, seed uint64, cfg Config) *callSim {
	clk := vnet.NewClock(time.Unix(2000, 0))
	cfg.Depacketizer = testDepacketizer{}
	back := link
	back.Loss = 0
	back.Jitter = 0
	return &callSim{clk: clk, fwd: vnet.NewHop(clk, link, seed), back: vnet.NewHop(clk, back, seed+100),
		snd: newSender(), rx: New(cfg), start: clk.Now(), captureOf: map[int]time.Time{}}
}

func (c *callSim) send(p sentPacket, rtx bool) {
	if c.dropFrame != nil && c.dropFrame(p.frame, rtx) {
		return
	}
	h := p.h
	pl := p.payload
	c.fwd.Send(len(pl)+40, func() { c.rx.Insert(c.clk.Now(), &h, pl, rtx) })
}

func (c *callSim) run(d time.Duration) {
	end := c.clk.Now().Add(d)
	interval := time.Duration(float64(time.Second) / c.snd.fps)
	var sendFrame func()
	sendFrame = func() {
		if c.clk.Now().After(end) {
			return
		}
		c.captureOf[c.snd.frame] = c.clk.Now()
		for _, p := range c.snd.nextFrame() {
			c.send(p, false)
		}
		c.clk.AfterFunc(interval, sendFrame)
	}
	var poll func()
	poll = func() {
		if c.clk.Now().After(end) {
			return
		}
		fb, _ := c.rx.Poll(c.clk.Now())
		if len(fb.Nack) > 0 {
			c.nacks++
			seqs := append([]uint16(nil), fb.Nack...)
			c.back.Send(60, func() {
				for _, q := range seqs {
					if p, ok := c.snd.history[q]; ok {
						c.send(p, true)
					}
				}
			})
		}
		if fb.KeyFrameRequest {
			c.plis = append(c.plis, c.clk.Now())
			c.back.Send(60, func() {
				if c.clk.Now().Sub(c.start) >= c.ignorePLIFor {
					c.snd.keyReq = true
				}
			})
		}
		c.clk.AfterFunc(5*time.Millisecond, poll)
	}
	var decode func()
	decode = func() {
		if c.clk.Now().After(end) {
			return
		}
		for {
			f, wait := c.rx.NextFrame(c.clk.Now())
			if f == nil {
				c.clk.AfterFunc(min(wait, time.Millisecond), decode)
				return
			}
			n := frameNumber(f.Sample.Data)
			c.delivered = append(c.delivered, n)
			c.renderTimes = append(c.renderTimes, f.RenderTime)
			c.deliverTimes = append(c.deliverTimes, c.clk.Now())
			if ct, ok := c.captureOf[n]; ok {
				c.glassDelay = append(c.glassDelay, f.RenderTime.Sub(ct))
			}
			c.rx.ReportDecodeTime(3 * time.Millisecond)
			c.rx.Release(f)
		}
	}
	c.clk.AfterFunc(0, sendFrame)
	c.clk.AfterFunc(time.Millisecond, poll)
	c.clk.AfterFunc(2*time.Millisecond, decode)
	c.clk.RunFor(d+time.Second, 0)
}
