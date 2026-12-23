package silk

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"

	"browser/media/codec/audio/opus/internal/ec"
)

type encSched struct {
	api, ich, des, maxr, minr, ms, br, cx, loss int
	fec, dtx, cbr                               bool
	maxbytes, prefill, act                      int
	toMono, reduced, canSwitch                  bool
}

// schedFor must match sched_for in the reference harness (encsched.c).
func schedFor(i, ch int) encSched {
	apis := [5]int{48000, 24000, 16000, 12000, 8000}
	des := [4]int{16000, 12000, 8000, 16000}
	mss := [5]int{20, 10, 40, 60, 20}
	var s encSched
	s.api = apis[(i/150)%5]
	s.ich = 1
	if ch == 2 && (i/80)%2 == 0 {
		s.ich = 2
	}
	s.des = des[(i/120)%4]
	s.maxr = 16000
	s.minr = 8000
	if (i/300)%2 != 0 {
		s.minr = s.des
	}
	s.ms = mss[(i/50)%5]
	s.br = 6000 + (i*7919)%34000
	s.cx = (i / 7) % 11
	s.loss = ((i / 30) % 4) * 5
	s.fec = (i/45)%2 != 0
	s.dtx = (i/200)%2 != 0
	s.cbr = (i/90)%2 != 0
	switch {
	case i%13 == 0:
		s.maxbytes = 30
	case i%11 == 0:
		s.maxbytes = 60
	default:
		s.maxbytes = 1275
	}
	if i%97 == 0 {
		s.prefill = 1 + (i/97)%2
	}
	switch {
	case i%17 == 0:
		s.act = 0
	case i%5 == 0:
		s.act = -1
	default:
		s.act = 1
	}
	s.toMono = ch == 2 && i%80 == 79
	s.reduced = i%33 == 0
	s.canSwitch = i%61 == 0
	return s
}

func b2u(b bool) uint32 {
	if b {
		return 1
	}
	return 0
}

// encodeSched mirrors encsched.c.
func encodeSched(tb testing.TB, pcm []int16, ch, np int) []byte {
	var e Encoder
	var c EncControl
	if err := e.Init(&c); err != nil {
		tb.Fatal(err)
	}
	var out bytes.Buffer
	buf := make([]byte, 1275)
	var w [4]byte
	put := func(v uint32) {
		binary.LittleEndian.PutUint32(w[:], v)
		out.Write(w[:])
	}
	pre := make([]int16, 2*480)
	off := 0
	for i := 0; i < np; i++ {
		s := schedFor(i, ch)
		c.NChannelsAPI = ch
		c.NChannelsInternal = s.ich
		c.APISampleRate = s.api
		c.MaxInternalSampleRate = s.maxr
		c.MinInternalSampleRate = s.minr
		c.DesiredInternalSampleRate = s.des
		c.PayloadSizeMs = s.ms
		c.BitRate = s.br
		c.PacketLossPercentage = s.loss
		c.Complexity = s.cx
		c.UseInBandFEC = s.fec
		c.LBRRCoded = s.fec
		c.UseDTX = s.dtx
		c.UseCBR = s.cbr
		c.MaxBits = s.maxbytes * 8
		c.ToMono = s.toMono
		c.ReducedDependency = s.reduced
		c.OpusCanSwitch = s.canSwitch
		if s.prefill != 0 {
			n10 := s.api / 100
			for k := 0; k < n10*ch; k++ {
				pre[k] = int16((k*37)%2001 - 1000)
			}
			nb := 0
			if err := e.Encode(&c, pre[:n10*ch], n10, nil, &nb, s.prefill, s.act); err != nil {
				tb.Fatalf("prefill %d: %v", i, err)
			}
		}
		n := s.ms * s.api / 1000
		if off+n*ch > len(pcm) {
			break
		}
		var enc ec.Encoder
		enc.Init(buf[:s.maxbytes])
		nb := s.maxbytes
		if err := e.Encode(&c, pcm[off:off+n*ch], n, &enc, &nb, 0, s.act); err != nil {
			tb.Fatalf("packet %d: %v", i, err)
		}
		off += n * ch
		outs := uint32(c.InternalSampleRate/1000) | b2u(c.SwitchReady)<<8 | b2u(c.AllowBandwidthSwitch)<<9 |
			b2u(c.InWBModeWithoutVariableLP)<<10 | uint32(c.SignalType&3)<<11 | uint32(c.StereoWidthQ14)<<16
		if nb == 0 {
			put(0)
			put(outs)
			continue
		}
		enc.Done()
		put(uint32(nb + 4))
		put(enc.Rng())
		out.Write(buf[:nb])
		put(outs)
	}
	return out.Bytes()
}

// TestSilkEncodeSchedRef compares control-change schedules against the
// reference (SILKENC_REF dir with sched_*.bin from encsched).
func TestSilkEncodeSchedRef(t *testing.T) {
	dir := os.Getenv("SILKENC_REF")
	if dir == "" {
		t.Skip("SILKENC_REF not set")
	}
	cases := []struct {
		bin, pcm string
		ch       int
	}{
		{"sched_m01.bin", "tv01_48000_1.pcm", 1},
		{"sched_m03.bin", "tv03_48000_1.pcm", 1},
		{"sched_m05.bin", "tv05_48000_1.pcm", 1},
		{"sched_m08.bin", "tv08_48000_1.pcm", 1},
		{"sched_m11.bin", "tv11_48000_1.pcm", 1},
		{"sched_s.bin", "st_48000.pcm", 2},
		{"sched_s16.bin", "st_16000.pcm", 2},
	}
	for _, tc := range cases {
		want, err := os.ReadFile(filepath.Join(dir, tc.bin))
		if err != nil {
			t.Errorf("%s: %v", tc.bin, err)
			continue
		}
		got := encodeSched(t, readPCM(t, filepath.Join(dir, tc.pcm)), tc.ch, 3000)
		frames, mis, first, err := comparePackets(got, want)
		if err != nil || mis > 0 {
			t.Errorf("%s: %d/%d packets differ (first %d) %v", tc.bin, mis, frames, first, err)
		} else {
			t.Logf("%s: %d packets bit-exact", tc.bin, frames)
		}
	}
}
