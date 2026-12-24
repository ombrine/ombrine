package remote

import (
	"testing"
	"time"

	"browser/media"
	"browser/media/codec/video"
	"browser/media/codec/video/hw"
)

// FuzzReplies feeds arbitrary bytes to every reply parser the browser
// uses: they must never panic, and whatever they accept must be in range.
func FuzzReplies(f *testing.F) {
	w := newReply(Header{Token: 1}, StatusOK, "")
	writeFrames(w, framesReply{Frames: []frameDesc{{Width: 16, Height: 16, Depth: 8}, {Width: 8, Height: 8, Depth: 10, Offset: 512}}, More: true})
	f.Add(w.b)
	w = newReply(Header{Token: 2}, StatusOK, "")
	writeProbe(w, []BackendCaps{{Name: "vaapi", Caps: hwCapsSeed()}})
	f.Add(w.b)
	w = newReply(Header{Token: 3}, StatusCorrupt, "bad")
	writeEncodeReply(w, encodeReply{Has: true, Len: 10, Key: true, Width: 16, Height: 16})
	f.Add(w.b)
	const chanSize = 1 << 20
	const arenaSize = 1 << 20
	f.Fuzz(func(t *testing.T, msg []byte) {
		for kind := 0; kind < 3; kind++ {
			h, r, err := parseHeader(msg)
			if err != nil {
				return
			}
			_ = h
			readReplyHead(r)
			switch kind {
			case 0:
				fr := readFrames(r, chanSize, arenaSize)
				if r.done() == nil {
					for _, d := range fr.Frames {
						n, ok := frameBytes(d.Width, d.Height, d.Depth)
						lim := chanSize
						if d.Shared {
							lim = arenaSize
						}
						if !ok || d.Offset < 0 || d.Offset+n > lim {
							t.Fatalf("accepted frame out of range: %+v", d)
						}
						if !d.Shared {
							ch := make([]byte, chanSize)
							if vf, err := copyFrame(ch, d); err == nil {
								vf.Release()
							}
						}
					}
				}
			case 1:
				readProbe(r)
			case 2:
				e := readEncodeReply(r, chanSize)
				if r.done() == nil && (e.Len < 0 || e.Len > chanSize) {
					t.Fatalf("encode length %d", e.Len)
				}
			}
		}
	})
}

func hwCapsSeed() []hw.Capability {
	return []hw.Capability{{Codec: media.CodecH264, Accel: hw.AccelHardware, Profiles: []int{66, 77, 100}, MaxWidth: 4096, MaxHeight: 4096},
		{Codec: media.CodecH264, Encode: true, Accel: hw.AccelHardware, MaxTemporalLayers: 2}}
}

// FuzzServer sends arbitrary requests to a helper-side server (fake
// probe, real hw wrappers): it must neither panic nor stop answering.
func FuzzServer(f *testing.F) {
	h := Header{Op: OpOpenDecoder, Token: 5, Session: 1, Channel: noChannel}
	w := newMessage(h)
	writeOpenDecoder(w, openDecoder{Backend: "fake", Codec: media.CodecH264, Width: 64, Height: 64, Depth: 8})
	f.Add(w.b, uint32(0))
	h = Header{Op: OpDecode, Token: 6, Session: 1, Channel: 0}
	w = newMessage(h)
	writeSample(w, sampleMsg{Key: true, Len: 64})
	f.Add(w.b, uint32(0x01000000))
	h = Header{Op: OpEncConfigure, Token: 7, Session: 2, Channel: noChannel}
	w = newMessage(h)
	writeEncoderConfig(w, defaultEncCfgSeed())
	f.Add(w.b, uint32(3))
	f.Fuzz(func(t *testing.T, msg []byte, fill uint32) {
		fakeOnce.Do(func() { hw.Register(fake) })
		a, b := Pipe()
		shm := make([]byte, 2<<20+64<<10)
		for i := 0; i+4 <= 256; i += 4 {
			shm[i], shm[i+1], shm[i+2], shm[i+3] = byte(fill), byte(fill>>8), byte(fill>>16), byte(fill>>24)
		}
		done := make(chan struct{})
		go func() {
			Serve(b, shm, ServeOptions{Probe: fakeCaps})
			close(done)
		}()
		hello := newMessage(Header{Op: OpHello, Token: 1, Channel: noChannel})
		hello.u32(Version)
		hello.u32(2)
		hello.u64(1 << 20)
		hello.u64(64 << 10)
		a.Send(hello.b)
		buf := make([]byte, MaxMessage)
		if _, err := a.Recv(buf); err != nil {
			t.Fatal(err)
		}
		if len(msg) > MaxMessage {
			msg = msg[:MaxMessage]
		}
		a.Send(msg)
		// The server must still answer a ping (replies to msg, if any,
		// may come first).
		a.Send(newMessage(Header{Op: OpPing, Token: 0xffffffff, Channel: noChannel}).b)
		deadline := time.After(5 * time.Second)
		got := make(chan uint32, 16)
		go func() {
			for {
				n, err := a.Recv(buf)
				if err != nil {
					close(got)
					return
				}
				if h, _, err := parseHeader(buf[:n]); err == nil {
					got <- h.Token
				}
			}
		}()
	wait:
		for {
			select {
			case tok, ok := <-got:
				if !ok || tok == 0xffffffff {
					break wait
				}
			case <-deadline:
				t.Fatal("server stopped answering")
			}
		}
		a.Close()
		<-done
	})
}

func defaultEncCfgSeed() video.EncoderConfig {
	return video.EncoderConfig{Width: 32, Height: 32, FPS: 30, TemporalLayers: 1, Fmtp: map[string]string{"packetization-mode": "1"}}
}
